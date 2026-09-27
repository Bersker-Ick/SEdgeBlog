package publishing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

// CandidateService prepares a frozen artifact without making it deployable.
// Deployment joins the existing release worker only after a matching approval.
type CandidateService struct {
	Publishing      *Service
	Builder         *build.Service
	DataDir         string
	Targets         func(context.Context) ([]providers.Target, error)
	CheckBundleScan func(context.Context, Object) error
	// CapacityFingerprint checks the actual artifact and returns a stable digest of
	// the applicable policy/reports. It must reject blocked reports, not persist
	// release rows or perform cloud writes.
	CapacityFingerprint func(context.Context, Object, *build.Artifact, []providers.Target) (string, error)
	// Build is an isolated test seam; production must supply Builder.
	Build func(context.Context, Object, string) (*build.Artifact, error)
}
type CandidateInput struct {
	OperationID string      `json:"operationId"`
	Selections  []Selection `json:"selections"`
	Targets     []string    `json:"targets"`
	Reason      string      `json:"reason"`
}
type candidateRequest struct {
	Input               CandidateInput     `json:"input"`
	Baseline            string             `json:"baseline"`
	Targets             []providers.Target `json:"targets"`
	PublicationGrantID  string             `json:"publicationGrantId"`
	CapacityFingerprint string             `json:"capacityFingerprint,omitempty"`
}
type CandidateContent struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Title    string `json:"title"`
	Path     string `json:"path"`
}
type CandidateTarget struct {
	ID          string `json:"id"`
	Provider    string `json:"provider"`
	ProjectName string `json:"projectName"`
	Environment string `json:"environment"`
	AccountID   string `json:"accountId,omitempty"`
	ProjectID   string `json:"projectId,omitempty"`
	Branch      string `json:"branch,omitempty"`
	ProjectURL  string `json:"projectUrl,omitempty"`
	Region      string `json:"region,omitempty"`
}
type CandidateView struct {
	ID                  string             `json:"id"`
	ReleaseID           string             `json:"releaseId"`
	State               string             `json:"state"`
	Fingerprint         string             `json:"fingerprint"`
	Generation          int64              `json:"generation"`
	Selections          []Selection        `json:"selections"`
	Contents            []CandidateContent `json:"contents"`
	TargetDetails       []CandidateTarget  `json:"targetDetails"`
	Targets             []string           `json:"targets"`
	BundleSHA256        string             `json:"bundleSha256"`
	ArtifactSHA256      string             `json:"artifactSha256,omitempty"`
	CapacityFingerprint string             `json:"capacityFingerprint,omitempty"`
	CreatedAt           string             `json:"createdAt"`
	ExpiresAt           string             `json:"expiresAt"`
	ErrorCode           string             `json:"errorCode,omitempty"`
}

var candidateIDPattern = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)
var candidateDigestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func candidateHash(v any) (string, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}
func candidateConflict() error {
	return apierr.New(409, "CANDIDATE_CHANGED", "候选的内容、目标或检查结果已改变，请重新生成并确认")
}
func (c *CandidateService) available() error {
	if c.Publishing == nil || c.Publishing.DB == nil || c.Publishing.Security == nil || c.Targets == nil || c.CapacityFingerprint == nil || c.CheckBundleScan == nil || c.Builder == nil && c.Build == nil || c.DataDir == "" {
		return apierr.New(503, "CANDIDATE_UNAVAILABLE", "发布候选服务尚未配置完整")
	}
	return nil
}
func (c *CandidateService) targets(ctx context.Context, ids []string) ([]providers.Target, error) {
	all, e := c.Targets(ctx)
	if e != nil {
		return nil, e
	}
	out := []providers.Target{}
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			return nil, apierr.New(400, "INVALID_TARGET", "发布目标无效或重复")
		}
		seen[id] = true
		found := false
		for _, t := range all {
			if t.ID == id {
				out = append(out, t)
				found = true
				break
			}
		}
		if !found {
			return nil, apierr.New(409, "TARGET_NOT_CONFIGURED", "所选发布目标配置缺失")
		}
	}
	if len(out) == 0 {
		return nil, apierr.New(400, "INVALID_TARGET", "请选择发布目标")
	}
	return out, nil
}

// baseline captures mutable input facts using only local DB reads. Excluding the
// candidate's own release keeps this check usable at the worker's submit boundary.
func (c *CandidateService) baseline(ctx context.Context, bundle Object) (string, error) {
	db := c.Publishing.DB
	generation, e := db.One(ctx, "SELECT coalesce(max(generation),0) generation FROM releases WHERE id!=?", str(bundle, "releaseId"))
	if e != nil {
		return "", e
	}
	contents := []database.Row{}
	for _, item := range objects(get(bundle, "contents")) {
		row, e := db.One(ctx, "SELECT id,revision,withdrawn FROM contents WHERE id=?", str(item, "id"))
		if e != nil {
			return "", e
		}
		if row == nil {
			return "", candidateConflict()
		}
		contents = append(contents, row)
	}
	sort.Slice(contents, func(i, j int) bool { return contents[i].String("id") < contents[j].String("id") })
	settings, e := db.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return "", e
	}
	themes, e := db.Query(ctx, "SELECT * FROM theme_state ORDER BY id")
	if e != nil {
		return "", e
	}
	plugins, e := db.Query(ctx, "SELECT id,version,enabled,revision,settings FROM plugins ORDER BY id")
	if e != nil {
		return "", e
	}
	redirects, e := db.Query(ctx, "SELECT path,destination FROM redirects ORDER BY path")
	if e != nil {
		return "", e
	}
	return candidateHash(map[string]any{"generation": generation, "contents": contents, "settings": settings, "theme": themes, "plugins": plugins, "redirects": redirects})
}
func (c *CandidateService) row(ctx context.Context, actor *security.Principal, id string) (database.Row, error) {
	if actor == nil {
		return nil, apierr.New(401, "AUTH_REQUIRED", "请先连接账号")
	}
	if _, e := c.Publishing.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return nil, e
	}
	row, e := c.Publishing.DB.One(ctx, "SELECT * FROM agent_candidates WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil || row.String("account_id") != actor.AccountID || actor.AgentGrantID != "" && row.String("grant_id") != actor.AgentGrantID {
		return nil, apierr.New(404, "CANDIDATE_MISSING", "发布候选不存在")
	}
	return row, nil
}
func decodeCandidate(row database.Row) (candidateRequest, Object, *build.Artifact, error) {
	var req candidateRequest
	if e := json.Unmarshal([]byte(row.String("request_json")), &req); e != nil {
		return req, nil, nil, e
	}
	bundle, e := decode([]byte(row.String("bundle_json")))
	if e != nil {
		return req, nil, nil, e
	}
	var artifact *build.Artifact
	if row.String("artifact_json") != "" {
		if e = json.Unmarshal([]byte(row.String("artifact_json")), &artifact); e != nil {
			return req, nil, nil, e
		}
	}
	return req, bundle, artifact, nil
}
func candidateView(row database.Row) (*CandidateView, error) {
	req, bundle, artifact, e := decodeCandidate(row)
	if e != nil {
		return nil, e
	}
	digest, e := cryptox.LegacyJSONHash(bundle)
	if e != nil {
		return nil, e
	}
	view := &CandidateView{ID: row.String("id"), ReleaseID: str(bundle, "releaseId"), State: row.String("state"), Fingerprint: row.String("fingerprint"), Generation: num(bundle, "generation"), Selections: req.Input.Selections, Targets: req.Input.Targets, BundleSHA256: digest, CapacityFingerprint: req.CapacityFingerprint, CreatedAt: row.String("created_at"), ExpiresAt: row.String("expires_at"), ErrorCode: row.String("error_code")}
	for _, item := range objects(get(bundle, "contents")) {
		view.Contents = append(view.Contents, CandidateContent{ID: str(item, "id"), Revision: num(item, "revision"), Title: str(item, "title"), Path: str(item, "path")})
	}
	for _, target := range req.Targets {
		view.TargetDetails = append(view.TargetDetails, CandidateTarget{ID: target.ID, Provider: target.Provider, ProjectName: target.ProjectName, Environment: target.Environment, AccountID: target.AccountID, ProjectID: target.ProjectID, Branch: target.Branch, ProjectURL: target.ProjectURL, Region: target.Region})
	}
	if artifact != nil {
		view.ArtifactSHA256 = artifact.Manifest.SHA256
	}
	return view, nil
}
func (c *CandidateService) Get(ctx context.Context, actor *security.Principal, id string) (*CandidateView, error) {
	row, e := c.row(ctx, actor, id)
	if e != nil {
		return nil, e
	}
	return candidateView(row)
}
func (c *CandidateService) Prepare(ctx context.Context, actor *security.Principal, input CandidateInput) (*CandidateView, error) {
	if e := c.available(); e != nil {
		return nil, e
	}
	if !candidateIDPattern.MatchString(input.OperationID) || len(input.Selections) == 0 || len(input.Selections) > 100 || len(input.Targets) > 20 {
		return nil, apierr.New(400, "INVALID_CANDIDATE", "候选操作或内容选择无效")
	}
	if actor == nil {
		return nil, apierr.New(401, "AUTH_REQUIRED", "请先连接账号")
	}
	s := c.Publishing
	if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return nil, e
	}
	targets, e := c.targets(ctx, input.Targets)
	if e != nil {
		return nil, e
	}
	existing, e := s.DB.One(ctx, "SELECT id FROM agent_candidates WHERE id=?", input.OperationID)
	if e != nil {
		return nil, e
	}
	if existing == nil && s.Prepare != nil {
		ctx, e = s.Prepare(ctx, input.Selections)
		if e != nil {
			return nil, e
		}
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		old, e := s.DB.One(ctx, "SELECT * FROM agent_candidates WHERE id=?", input.OperationID)
		if e != nil {
			return e
		}
		if old != nil {
			if old.String("account_id") != actor.AccountID || old.String("grant_id") != actor.AgentGrantID {
				return apierr.New(404, "CANDIDATE_MISSING", "发布候选不存在")
			}
			req, _, _, e := decodeCandidate(old)
			if e != nil {
				return e
			}
			a, _ := candidateHash(req.Input)
			b, _ := candidateHash(input)
			if a != b {
				return apierr.New(409, "OPERATION_CONFLICT", "同一次候选操作的内容已改变")
			}
			return nil
		}
		if _, e = s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
			return e
		}
		theme, e := s.PublishingTheme(ctx)
		if e != nil {
			return e
		}
		identity, e := s.Identity(ctx)
		if e != nil {
			return e
		}
		// A candidate ID is also its immutable release/artifact identity.
		identity = set(identity, "releaseId", input.OperationID)
		bundle, e := s.MakeBundle(ctx, input.Selections, theme, identity, nil, false)
		if e != nil {
			return e
		}
		all := []Selection{}
		explicit := map[string]bool{}
		for _, item := range objects(get(bundle, "contents")) {
			all = append(all, Selection{ID: str(item, "id"), Revision: num(item, "revision")})
		}
		for _, selection := range input.Selections {
			explicit[selection.ID] = true
		}
		grant, e := s.CreatePublicationGrant(ctx, actor, all, input.Targets, input.Reason, explicit)
		if e != nil {
			return e
		}
		if _, e = s.ValidateGrant(ctx, grant); e != nil {
			return e
		}
		baseline, e := c.baseline(ctx, bundle)
		if e != nil {
			return e
		}
		req := candidateRequest{Input: input, Baseline: baseline, Targets: targets, PublicationGrantID: grant}
		requestJSON, e := json.Marshal(req)
		if e != nil {
			return e
		}
		bundleJSON, e := cryptox.EncodeLegacyJSON(bundle)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO agent_candidates(id,grant_id,account_id,request_json,fingerprint,bundle_json,state,created_at,expires_at) VALUES(?,?,?,?,?,?,'building',?,?)", input.OperationID, actor.AgentGrantID, actor.AccountID, string(requestJSON), "", string(bundleJSON), database.Now(), time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339Nano))
		return e
	})
	if e != nil {
		return nil, e
	}
	row, e := c.row(ctx, actor, input.OperationID)
	if e != nil {
		return nil, e
	}
	if row.String("state") != "building" {
		return candidateView(row)
	}
	req, bundle, _, e := decodeCandidate(row)
	if e != nil {
		return nil, e
	}
	if _, e = s.ValidateGrant(ctx, req.PublicationGrantID); e != nil {
		return nil, e
	}
	if e = c.CheckBundleScan(ctx, bundle); e != nil {
		return nil, e
	}
	output, e := filepath.Abs(filepath.Join(c.DataDir, "releases", input.OperationID))
	if e != nil {
		return nil, e
	}
	var artifact *build.Artifact
	if c.Build != nil {
		artifact, e = c.Build(ctx, bundle, output)
	} else {
		artifact, e = c.Builder.Build(ctx, bundle, output)
	}
	if e != nil {
		// Keep frozen intent for an interrupted/unknown executor result; a repeat
		// resumes the same build identity and output path.
		code := "CANDIDATE_BUILD_PENDING"
		var public interface{ ErrorCode() string }
		if errors.As(e, &public) {
			code = public.ErrorCode()
		}
		_, _ = s.DB.Exec(context.WithoutCancel(ctx), "UPDATE agent_candidates SET error_code=? WHERE id=? AND state='building'", code, input.OperationID)
		return nil, e
	}
	if artifact == nil || artifact.Directory != output {
		return nil, apierr.New(409, "ARTIFACT_CHANGED", "候选构建返回了不同的产物位置")
	}
	verified, e := build.VerifyArtifact(output, input.OperationID)
	if e != nil {
		return nil, e
	}
	bundleDigest, e := cryptox.LegacyJSONHash(bundle)
	if e != nil {
		return nil, e
	}
	if verified.Manifest.BundleSHA256 != bundleDigest || verified.Manifest.Generation != num(bundle, "generation") {
		return nil, candidateConflict()
	}
	if e = c.CheckBundleScan(ctx, bundle); e != nil {
		return nil, e
	}
	currentTargets, e := c.targets(ctx, input.Targets)
	if e != nil {
		return nil, e
	}
	targetHash, _ := candidateHash(currentTargets)
	frozenTargets, _ := candidateHash(req.Targets)
	if targetHash != frozenTargets {
		return nil, candidateConflict()
	}
	capacityFingerprint, e := c.CapacityFingerprint(ctx, bundle, verified, currentTargets)
	if e != nil {
		return nil, e
	}
	if !candidateDigestPattern.MatchString(capacityFingerprint) {
		return nil, apierr.New(503, "CAPACITY_UNAVAILABLE", "候选容量检查没有返回有效结果")
	}
	req.CapacityFingerprint = capacityFingerprint
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
			return e
		}
		if _, e := s.ValidateGrant(ctx, req.PublicationGrantID); e != nil {
			return e
		}
		baseline, e := c.baseline(ctx, bundle)
		if e != nil {
			return e
		}
		if baseline != req.Baseline {
			return candidateConflict()
		}
		fingerprint, e := c.fingerprint(req, bundle, verified, baseline, currentTargets, capacityFingerprint)
		if e != nil {
			return e
		}
		requestJSON, _ := json.Marshal(req)
		artifactJSON, _ := json.Marshal(verified)
		_, e = s.DB.Exec(ctx, "UPDATE agent_candidates SET state='ready',fingerprint=?,request_json=?,artifact_json=?,error_code=NULL WHERE id=? AND state='building'", fingerprint, string(requestJSON), string(artifactJSON), input.OperationID)
		return e
	})
	if e != nil {
		return nil, e
	}
	return c.Get(ctx, actor, input.OperationID)
}
func (c *CandidateService) fingerprint(req candidateRequest, bundle Object, artifact *build.Artifact, baseline string, targets []providers.Target, capacityFingerprint string) (string, error) {
	digest, e := cryptox.LegacyJSONHash(bundle)
	if e != nil {
		return "", e
	}
	return candidateHash(map[string]any{"input": req.Input, "publicationGrantId": req.PublicationGrantID, "baseline": baseline, "bundleSha256": digest, "manifest": artifact.Manifest, "targets": targets, "capacity": capacityFingerprint})
}

// currentFingerprint does all filesystem/capacity work outside a DB write lock.
func (c *CandidateService) currentFingerprint(ctx context.Context, row database.Row) (string, error) {
	req, bundle, stored, e := decodeCandidate(row)
	if e != nil {
		return "", e
	}
	if row.String("state") != "ready" && row.String("state") != "deployed" {
		return "", apierr.New(409, "CANDIDATE_NOT_READY", "候选尚未完成构建")
	}
	expiry, e := time.Parse(time.RFC3339Nano, row.String("expires_at"))
	if e != nil || time.Now().After(expiry) {
		return "", apierr.New(409, "CANDIDATE_EXPIRED", "候选已过期，请重新准备")
	}
	if _, e = c.Publishing.ValidateGrant(ctx, req.PublicationGrantID); e != nil {
		return "", e
	}
	if stored == nil {
		return "", candidateConflict()
	}
	expected, e := filepath.Abs(filepath.Join(c.DataDir, "releases", str(bundle, "releaseId")))
	if e != nil || stored.Directory != expected {
		return "", candidateConflict()
	}
	artifact, e := build.VerifyArtifact(stored.Directory, str(bundle, "releaseId"))
	if e != nil {
		return "", e
	}
	frozenHash, _ := candidateHash(stored.Manifest)
	actualHash, _ := candidateHash(artifact.Manifest)
	if frozenHash != actualHash {
		return "", candidateConflict()
	}
	if e = c.CheckBundleScan(ctx, bundle); e != nil {
		return "", e
	}
	targets, e := c.targets(ctx, req.Input.Targets)
	if e != nil {
		return "", e
	}
	capacityFingerprint, e := c.CapacityFingerprint(ctx, bundle, artifact, targets)
	if e != nil {
		return "", e
	}
	if !candidateDigestPattern.MatchString(capacityFingerprint) {
		return "", apierr.New(503, "CAPACITY_UNAVAILABLE", "候选容量检查没有返回有效结果")
	}
	baseline, e := c.baseline(ctx, bundle)
	if e != nil {
		return "", e
	}
	return c.fingerprint(req, bundle, artifact, baseline, targets, capacityFingerprint)
}
func (c *CandidateService) GetFingerprint(ctx context.Context, actor *security.Principal, id string) (string, error) {
	row, e := c.row(ctx, actor, id)
	if e != nil {
		return "", e
	}
	return c.currentFingerprint(ctx, row)
}

// Artifact returns a checked local artifact only after ownership authorization.
// HTTP hosts can serve it through an authenticated private preview route.
func (c *CandidateService) Artifact(ctx context.Context, actor *security.Principal, id string) (*build.Artifact, error) {
	row, e := c.row(ctx, actor, id)
	if e != nil {
		return nil, e
	}
	_, bundle, artifact, e := decodeCandidate(row)
	if e != nil {
		return nil, e
	}
	if artifact == nil {
		return nil, apierr.New(409, "CANDIDATE_NOT_READY", "候选尚未完成构建")
	}
	expected, e := filepath.Abs(filepath.Join(c.DataDir, "releases", str(bundle, "releaseId")))
	if e != nil || artifact.Directory != expected {
		return nil, candidateConflict()
	}
	return build.VerifyArtifact(artifact.Directory, str(bundle, "releaseId"))
}

// Deploy must be invoked inside the application's approval-consumption workflow.
// It queues only the original verified artifact; the worker never rebuilds it.
func (c *CandidateService) Deploy(ctx context.Context, actor *security.Principal, id, expectedFingerprint string) (*CandidateView, error) {
	row, e := c.row(ctx, actor, id)
	if e != nil {
		return nil, e
	}
	if !candidateDigestPattern.MatchString(expectedFingerprint) || row.String("fingerprint") != expectedFingerprint {
		return nil, candidateConflict()
	}
	if row.String("state") == "deployed" {
		return candidateView(row)
	}
	actual, e := c.currentFingerprint(ctx, row)
	if e != nil {
		return nil, e
	}
	if actual != expectedFingerprint {
		return nil, candidateConflict()
	}
	req, bundle, artifact, e := decodeCandidate(row)
	if e != nil {
		return nil, e
	}
	s := c.Publishing
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		current, e := c.row(ctx, actor, id)
		if e != nil {
			return e
		}
		if current.String("state") == "deployed" {
			return nil
		}
		if current.String("state") != "ready" || current.String("fingerprint") != expectedFingerprint {
			return candidateConflict()
		}
		if _, e = s.ValidateGrant(ctx, req.PublicationGrantID); e != nil {
			return e
		}
		baseline, e := c.baseline(ctx, bundle)
		if e != nil {
			return e
		}
		if baseline != req.Baseline {
			return candidateConflict()
		}
		for _, target := range req.Input.Targets {
			unknown, e := s.DB.One(ctx, "SELECT 1 FROM deployments WHERE target=? AND state IN ('unknown','uploading','verifying')", target)
			if e != nil {
				return e
			}
			if unknown != nil {
				return apierr.New(409, "DEPLOYMENT_UNKNOWN", "此目标仍有发布结果待核对，请先核对原发布")
			}
		}
		if e = c.CheckBundleScan(ctx, bundle); e != nil {
			return e
		}
		for _, item := range objects(get(bundle, "contents")) {
			if _, e = s.DB.Exec(ctx, "UPDATE contents SET selected_revision=? WHERE id=?", num(item, "revision"), str(item, "id")); e != nil {
				return e
			}
		}
		targetJSON, _ := json.Marshal(req.Input.Targets)
		if _, e = s.DB.Exec(ctx, "INSERT INTO releases(id,generation,bundle,created_at,targets,state,artifact_dir) VALUES(?,?,?,?,?,'built',?)", id, num(bundle, "generation"), row.String("bundle_json"), str(bundle, "generatedAt"), string(targetJSON), artifact.Directory); e != nil {
			return e
		}
		job, e := database.NewID()
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO jobs(id,release_id,state) VALUES(?,?,'succeeded')", job, id); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO release_review_links VALUES(?,?)", id, req.PublicationGrantID); e != nil {
			return e
		}
		for _, target := range req.Targets {
			deploymentID, e := database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO deployments(id,release_id,target,generation) VALUES(?,?,?,?)", deploymentID, id, target.ID, num(bundle, "generation")); e != nil {
				return e
			}
			snapshot, _ := json.Marshal(target)
			if _, e = s.DB.Exec(ctx, "INSERT INTO deployment_target_bindings VALUES(?,?)", deploymentID, string(snapshot)); e != nil {
				return e
			}
		}
		if _, e = s.DB.Exec(ctx, "DELETE FROM snapshot_dirty"); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE agent_candidates SET state='deployed' WHERE id=? AND state='ready'", id); e != nil {
			return e
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "release.candidate.deploy", id, database.Now())
		return e
	})
	if e != nil {
		return nil, e
	}
	return c.Get(ctx, actor, id)
}

// ValidateRelease is a worker guard; legacy releases are unaffected. Unknown
// submissions are reconciled by the worker without calling a new deployment.
func (c *CandidateService) ValidateRelease(ctx context.Context, id string) error {
	row, e := c.Publishing.DB.One(ctx, "SELECT * FROM agent_candidates WHERE id=?", id)
	if e != nil || row == nil {
		return e
	}
	if row.String("state") != "deployed" {
		return apierr.New(409, "CANDIDATE_NOT_APPROVED", "候选尚未批准部署")
	}
	actual, e := c.currentFingerprint(ctx, row)
	if e != nil {
		return e
	}
	if actual != row.String("fingerprint") {
		return candidateConflict()
	}
	return nil
}

// ValidatePreview is a DB-only guard for every private-preview request. Artifact
// bytes are checked once when the browser requests a fresh access ticket.
func (c *CandidateService) ValidatePreview(ctx context.Context, id string) error {
	row, e := c.Publishing.DB.One(ctx, "SELECT * FROM agent_candidates WHERE id=?", id)
	if e != nil {
		return e
	}
	if row == nil || row.String("state") != "ready" && row.String("state") != "deployed" || row.String("expires_at") <= database.Now() {
		return apierr.New(401, "PREVIEW_ACCESS_EXPIRED", "候选已过期或不可用")
	}
	req, bundle, _, e := decodeCandidate(row)
	if e != nil {
		return e
	}
	if _, e = c.Publishing.ValidateGrant(ctx, req.PublicationGrantID); e != nil {
		return e
	}
	if c.CheckBundleScan != nil {
		if e = c.CheckBundleScan(ctx, bundle); e != nil {
			return e
		}
	}
	baseline, e := c.baseline(ctx, bundle)
	if e != nil {
		return e
	}
	if baseline != req.Baseline {
		return candidateConflict()
	}
	return nil
}

package capacity

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"regexp"
	"sort"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"golang.org/x/sys/unix"
)

var hashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type Service struct {
	DB            *database.Store
	Security      *security.Service
	Targets       func(context.Context) ([]providers.Target, error)
	ValidateGrant func(context.Context, string) error
	AvailableDisk func() (int64, error)
}
type Page struct {
	Reports      []Report `json:"reports"`
	Acknowledged []string `json:"acknowledged"`
	Allowed      bool     `json:"-"`
}

func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if math.Trunc(n) == n && n <= 9007199254740991 && n >= -9007199254740991 {
			return int64(n), true
		}
	case json.Number:
		i, e := n.Int64()
		return i, e == nil
	}
	return 0, false
}
func encode(v any) string { b, _ := json.Marshal(v); return string(b) }
func (s *Service) release(ctx context.Context, id string) (database.Row, error) {
	r, e := s.DB.One(ctx, "SELECT id,revoked,artifact_dir,targets FROM releases WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(404, "NOT_FOUND", "发布记录不存在")
	}
	return r, nil
}
func (s *Service) Page(ctx context.Context, id string, actor *security.Principal) (Page, error) {
	empty := Page{Reports: []Report{}, Acknowledged: []string{}}
	if actor != nil {
		if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
			return empty, e
		}
	}
	if _, e := s.release(ctx, id); e != nil {
		return empty, e
	}
	rows, e := s.DB.Query(ctx, "SELECT report FROM deployment_preflights WHERE release_id=? ORDER BY target_id", id)
	if e != nil {
		return empty, e
	}
	valid := map[string]bool{}
	for _, r := range rows {
		var report Report
		if e = json.Unmarshal([]byte(r.String("report")), &report); e != nil {
			return empty, e
		}
		empty.Reports = append(empty.Reports, report)
		valid[report.Fingerprint] = true
	}
	rows, e = s.DB.Query(ctx, "SELECT a.fingerprint FROM release_capacity_acknowledgements a JOIN account_profiles p ON p.account_id=a.actor_id WHERE a.release_id=? AND p.status='active' AND p.role IN ('owner','admin','editor') AND p.security_version=a.security_version AND p.permissions_version=a.permissions_version ORDER BY a.fingerprint", id)
	if e != nil {
		return empty, e
	}
	for _, r := range rows {
		if valid[r.String("fingerprint")] {
			empty.Acknowledged = append(empty.Acknowledged, r.String("fingerprint"))
		}
	}
	return empty, nil
}
func capacityState(p Page) string {
	ack := map[string]bool{}
	for _, v := range p.Acknowledged {
		ack[v] = true
	}
	for _, r := range p.Reports {
		if r.Blocked {
			return "blocked"
		}
	}
	for _, r := range p.Reports {
		if r.NeedsAcknowledgement && !ack[r.Fingerprint] {
			return "awaiting_ack"
		}
	}
	return "ready"
}
func (s *Service) persist(ctx context.Context, id string, p Page) (bool, error) {
	state := capacityState(p)
	if _, e := s.DB.Exec(ctx, "INSERT INTO release_capacity_state VALUES(?,?,?) ON CONFLICT(release_id) DO UPDATE SET state=excluded.state,checked_at=excluded.checked_at", id, state, database.Now()); e != nil {
		return false, e
	}
	if state == "ready" {
		_, e := s.DB.Exec(ctx, "UPDATE deployments SET state='queued',error=NULL WHERE release_id=? AND state='blocked' AND error LIKE '容量检查：%'", id)
		return true, e
	}
	message := "发布前需要确认容量风险，请查看发布容量"
	if state == "blocked" {
		for _, r := range p.Reports {
			for _, i := range r.Issues {
				if i.Severity == "error" {
					message = i.Message
					break
				}
			}
			if message != "发布前需要确认容量风险，请查看发布容量" {
				break
			}
		}
	}
	_, e := s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error=? WHERE release_id=? AND (state='queued' OR (state='blocked' AND error LIKE '容量检查：%'))", "容量检查："+message, id)
	return false, e
}
func (s *Service) StoreReports(ctx context.Context, id string, targets []providers.Target, reports []Report) (page Page, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		byID := map[string]providers.Target{}
		for _, t := range targets {
			byID[t.ID] = t
		}
		if _, e := s.DB.Exec(ctx, "DELETE FROM deployment_preflights WHERE release_id=?", id); e != nil {
			return e
		}
		for _, r := range reports {
			var target, policy any
			if t, ok := byID[r.TargetID]; ok {
				target = t
				policy = policies[t.Provider]
			}
			if _, e := s.DB.Exec(ctx, "INSERT INTO deployment_preflights VALUES(?,?,?,?,?,?,?,?)", id, r.TargetID, r.ArtifactSHA256, r.Fingerprint, encode(r), encode(target), encode(policy), r.CheckedAt); e != nil {
				return e
			}
		}
		var e error
		page, e = s.Page(ctx, id, nil)
		if e != nil {
			return e
		}
		page.Allowed, e = s.persist(ctx, id, page)
		return e
	})
	return
}
func diskBytes() (int64, error) {
	var stat unix.Statfs_t
	e := unix.Statfs(os.TempDir(), &stat)
	return int64(stat.Bavail) * int64(stat.Bsize), e
}
func (s *Service) configured(ctx context.Context) ([]providers.Target, error) {
	if s.Targets == nil {
		return []providers.Target{}, nil
	}
	return s.Targets(ctx)
}
func (s *Service) PreflightBundle(ctx context.Context, bundle Object) ([]Report, error) {
	targets, e := s.configured(ctx)
	if e != nil {
		return nil, e
	}
	return PreflightBundle(bundle, targets)
}
func (s *Service) Ensure(ctx context.Context, id string, force bool, owns func() bool) (Page, error) {
	release, e := s.release(ctx, id)
	if e != nil {
		return Page{}, e
	}
	if release.Bool("revoked") {
		return Page{}, apierr.New(409, "REVOKED_RELEASE", "此发布包含已撤回内容")
	}
	if release.String("artifact_dir") == "" {
		return Page{}, apierr.New(409, "ARTIFACT_MISSING", "站点尚未构建完成，请等待构建后检查容量")
	}
	var selected []string
	if e = json.Unmarshal([]byte(release.String("targets")), &selected); e != nil {
		return Page{}, e
	}
	targets, e := s.configured(ctx)
	if e != nil {
		return Page{}, e
	}
	byID := map[string]providers.Target{}
	for _, t := range targets {
		byID[t.ID] = t
	}
	page, e := s.Page(ctx, id, nil)
	if e != nil {
		return page, e
	}
	stored, e := s.DB.Query(ctx, "SELECT * FROM deployment_preflights WHERE release_id=? ORDER BY target_id", id)
	if e != nil {
		return page, e
	}
	if !force && capacityState(page) != "ready" && len(stored) == len(selected) && len(stored) > 0 {
		raw, e := os.ReadFile(release.String("artifact_dir") + ".manifest.json")
		var manifest build.Manifest
		if e == nil && json.Unmarshal(raw, &manifest) == nil && manifest.ReleaseID == id {
			matches := true
			for _, targetID := range selected {
				var snapshot any
				if t, ok := byID[targetID]; ok {
					snapshot = t
				}
				matched := false
				for _, r := range stored {
					var report Report
					_ = json.Unmarshal([]byte(r.String("report")), &report)
					checked, e := time.Parse(time.RFC3339Nano, r.String("checked_at"))
					if r.String("target_id") == targetID && r.String("target_snapshot") == encode(snapshot) && r.String("artifact_sha256") == manifest.SHA256 && report.PolicyVersion == PolicyVersion && e == nil && time.Since(checked) < time.Minute {
						matched = true
					}
				}
				matches = matches && matched
			}
			if matches {
				if owns != nil && !owns() {
					return page, nil
				}
				e = s.DB.Tx(ctx, func(ctx context.Context) error {
					fresh, e := s.release(ctx, id)
					if e != nil {
						return e
					}
					if fresh.Bool("revoked") || fresh.String("artifact_dir") != release.String("artifact_dir") || fresh.String("targets") != release.String("targets") {
						return apierr.New(409, "CAPACITY_CHANGED", "发布内容或目标已改变，请重新读取容量检查")
					}
					page, e = s.Page(ctx, id, nil)
					if e != nil {
						return e
					}
					page.Allowed, e = s.persist(ctx, id, page)
					return e
				})
				return page, e
			}
		}
	}
	artifact, e := build.VerifyArtifact(release.String("artifact_dir"), id)
	if e != nil {
		return page, e
	}
	disk := s.AvailableDisk
	if disk == nil {
		disk = diskBytes
	}
	available, e := disk()
	if e != nil {
		return page, e
	}
	configured := []providers.Target{}
	for _, id := range selected {
		if t, ok := byID[id]; ok {
			configured = append(configured, t)
		}
	}
	reports, e := CapacityReportsForFiles(artifact.Manifest.Files, configured, FileOptions{ArtifactSHA256: artifact.Manifest.SHA256, AvailableDiskBytes: &available})
	if e != nil {
		return page, e
	}
	for _, targetID := range selected {
		if _, ok := byID[targetID]; ok {
			continue
		}
		total := int64(0)
		var largest *LargestFile
		for _, f := range artifact.Manifest.Files {
			total += f.Bytes
			if largest == nil || f.Bytes > largest.Bytes {
				largest = &LargestFile{f.Path, f.Bytes}
			}
		}
		issue := Issue{Code: "TARGET_NOT_CONFIGURED", Severity: "error", Message: "发布目标配置缺失，请恢复所选目标配置后再发布"}
		fingerprint, e := cryptox.LegacyJSONHash(Object{field("artifact", artifact.Manifest.SHA256), field("targetId", targetID), field("policyVersion", PolicyVersion), field("issue", issue.ordered())})
		if e != nil {
			return page, e
		}
		reports = append(reports, Report{TargetID: targetID, Provider: "unknown", ArtifactSHA256: artifact.Manifest.SHA256, Fingerprint: fingerprint, CheckedAt: database.Now(), PolicyVersion: PolicyVersion, TotalBytes: total, FileCount: len(artifact.Manifest.Files), LargestFile: largest, Issues: []Issue{issue}, Blocked: true})
	}
	if owns != nil && !owns() {
		return page, nil
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		fresh, e := s.release(ctx, id)
		if e != nil {
			return e
		}
		if fresh.Bool("revoked") || fresh.String("artifact_dir") != release.String("artifact_dir") || fresh.String("targets") != release.String("targets") {
			return apierr.New(409, "CAPACITY_CHANGED", "发布内容或目标已改变，请重新读取容量检查")
		}
		if owns != nil && !owns() {
			return nil
		}
		page, e = s.StoreReports(ctx, id, targets, reports)
		return e
	})
	return page, e
}
func (s *Service) grant(ctx context.Context, id string) error {
	if s.ValidateGrant != nil {
		return s.ValidateGrant(ctx, id)
	}
	return (&publishing.Service{DB: s.DB, Security: s.Security}).ValidateReleaseGrant(ctx, id)
}
func (s *Service) Acknowledge(ctx context.Context, actor *security.Principal, id string, raw any) (Page, error) {
	input, e := contracts.ParseObject("CapacityAcknowledgeInputSchema", raw)
	if e != nil {
		return Page{}, e
	}
	unique := map[string]bool{}
	values, _ := contracts.Get(input, "fingerprints").([]any)
	fingerprints := []string{}
	for _, v := range values {
		s, _ := v.(string)
		if !unique[s] {
			unique[s] = true
			fingerprints = append(fingerprints, s)
		}
	}
	sort.Strings(fingerprints)
	if _, e = s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return Page{}, e
	}
	release, e := s.release(ctx, id)
	if e != nil {
		return Page{}, e
	}
	if release.Bool("revoked") {
		return Page{}, apierr.New(409, "REVOKED_RELEASE", "此发布包含已撤回内容")
	}
	if e = s.grant(ctx, id); e != nil {
		return Page{}, e
	}
	page, e := s.Page(ctx, id, nil)
	if e != nil {
		return page, e
	}
	if release.String("artifact_dir") == "" {
		for _, r := range page.Reports {
			if r.Blocked {
				return page, apierr.New(409, "CAPACITY_BLOCKED", "随站素材超过已知限制，请转存后重新发布")
			}
		}
	}
	checked, e := s.Ensure(ctx, id, true, nil)
	if e != nil {
		return page, e
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		fresh, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{})
		if e != nil {
			return e
		}
		if e = s.grant(ctx, id); e != nil {
			return e
		}
		release, e := s.release(ctx, id)
		if e != nil {
			return e
		}
		if release.Bool("revoked") {
			return apierr.New(409, "REVOKED_RELEASE", "此发布包含已撤回内容")
		}
		orderedFingerprints := make([]any, len(fingerprints))
		for i, v := range fingerprints {
			orderedFingerprints[i] = v
		}
		hash, e := cryptox.LegacyJSONHash(Object{field("id", id), field("fingerprints", orderedFingerprints)})
		if e != nil {
			return e
		}
		prior, e := s.DB.One(ctx, "SELECT request_hash FROM release_capacity_operations WHERE actor_id=? AND operation_id=?", actor.AccountID, text(input, "operationId"))
		if e != nil {
			return e
		}
		if prior != nil && prior.String("request_hash") != hash {
			return apierr.New(409, "OPERATION_CONFLICT", "同一次操作的容量确认内容已改变")
		}
		current, e := s.Page(ctx, id, nil)
		if e != nil {
			return e
		}
		warnings, ack := map[string]bool{}, map[string]bool{}
		for _, v := range current.Acknowledged {
			ack[v] = true
		}
		for _, r := range current.Reports {
			if r.Blocked {
				return apierr.New(409, "CAPACITY_BLOCKED", "站点超过已知限制，无法通过风险确认继续发布")
			}
			if r.NeedsAcknowledgement {
				warnings[r.Fingerprint] = true
			}
		}
		reportKeys := func(p Page) string {
			keys := []string{}
			for _, r := range p.Reports {
				keys = append(keys, r.Fingerprint)
			}
			sort.Strings(keys)
			return encode(keys)
		}
		if reportKeys(current) != reportKeys(checked) {
			return apierr.New(409, "CAPACITY_CHANGED", "容量检查已更新，请重新核对")
		}
		for _, f := range fingerprints {
			if !warnings[f] {
				return apierr.New(409, "CAPACITY_CHANGED", "容量检查已更新，请重新核对全部未确认风险")
			}
		}
		for f := range warnings {
			if !unique[f] && !ack[f] {
				return apierr.New(409, "CAPACITY_CHANGED", "容量检查已更新，请重新核对全部未确认风险")
			}
		}
		for _, f := range fingerprints {
			if _, e = s.DB.Exec(ctx, "INSERT INTO release_capacity_acknowledgements VALUES(?,?,?,?,?,?) ON CONFLICT(release_id,fingerprint) DO UPDATE SET actor_id=excluded.actor_id,security_version=excluded.security_version,permissions_version=excluded.permissions_version,created_at=excluded.created_at", id, f, fresh.AccountID, fresh.SecurityVersion, fresh.PermissionsVersion, database.Now()); e != nil {
				return e
			}
		}
		if prior == nil {
			if _, e = s.DB.Exec(ctx, "INSERT INTO release_capacity_operations VALUES(?,?,?,?,?)", actor.AccountID, text(input, "operationId"), hash, id, database.Now()); e != nil {
				return e
			}
			auditID, e := database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,'release.capacity.acknowledge',?,?)", auditID, id, database.Now()); e != nil {
				return e
			}
		}
		page, e = s.Page(ctx, id, nil)
		if e != nil {
			return e
		}
		page.Allowed, e = s.persist(ctx, id, page)
		return e
	})
	return page, e
}
func (s *Service) Failure(ctx context.Context, id string, err error) error {
	message := "无法确认冻结站点文件，请检查构建产物后重试"
	var providerError *providers.Error
	if errors.As(err, &providerError) {
		message = providerError.Message
	}
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error=? WHERE release_id=? AND (state='queued' OR (state='blocked' AND error LIKE '容量检查：%'))", "容量检查："+message, id); e != nil {
			return e
		}
		_, e := s.DB.Exec(ctx, "INSERT INTO release_capacity_state VALUES(?,'blocked',?) ON CONFLICT(release_id) DO UPDATE SET state='blocked',checked_at=excluded.checked_at", id, database.Now())
		return e
	})
}

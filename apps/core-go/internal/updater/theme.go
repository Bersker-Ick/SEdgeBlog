package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"golang.org/x/mod/semver"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type ThemeDownload struct {
	File          *os.File
	ArchiveDigest string
	PackageDigest string
	Length        int64
}

func (c *Client) FetchTheme(ctx context.Context, a updateprotocol.Actor, payload any) (io.ReadCloser, string, string, error) {
	p, _ := json.Marshal(payload)
	now := time.Now()
	q := updateprotocol.Request{InstanceID: c.instance, InstallationEpoch: c.epoch, RequestID: uuid.NewString(), Action: "theme-fetch", Actor: a, Payload: p, IssuedAt: now.UTC().Format(time.RFC3339), ExpiresAt: now.Add(5 * time.Minute).UTC().Format(time.RFC3339), Nonce: uuid.NewString()}
	raw, _ := json.Marshal(q)
	secret, err := os.ReadFile(c.credential)
	if err != nil {
		return nil, "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://updater/v1/theme-fetch", bytes.NewReader(raw))
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set(SignatureHeader, sign(secret, raw))
	res, err := c.http.Do(req)
	if err != nil {
		return nil, "", "", err
	}
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/zip" {
		res.Body.Close()
		return nil, "", "", errors.New("trusted theme download unavailable")
	}
	return res.Body, res.Header.Get("X-Sedge-Archive-SHA256"), res.Header.Get("X-Sedge-Package-Digest"), nil
}
func (e *Engine) ThemePlan(ctx context.Context, a updateprotocol.Actor, raw json.RawMessage) (ActionPlan, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var input struct {
		ReleaseID             string `json:"releaseId"`
		ThemeID               string `json:"themeId"`
		SourceProfileRevision int64  `json:"sourceProfileRevision"`
	}
	if json.Unmarshal(raw, &input) != nil || input.SourceProfileRevision != e.Profile.Revision {
		return ActionPlan{}, fault("PLAN_STALE")
	}
	baseline, err := e.Runtime.Baseline(ctx)
	if err != nil {
		return ActionPlan{}, err
	}
	cat, err := e.checkedCatalog(ctx, a)
	if err != nil {
		return ActionPlan{}, err
	}
	for _, r := range cat.Releases {
		if r.ID == input.ReleaseID && r.Kind == "theme" && r.ThemeID == input.ThemeID && !r.Revoked {
			var bound map[string]any
			json.Unmarshal(raw, &bound)
			bound["manifestDigest"] = r.ManifestDigest
			bound["packageDigest"] = r.PackageDigest
			bound["version"] = r.Version
			bound["changes"] = strings.Join(r.Changes, "\n")
			bound["blockers"] = themeBlockers(r, baseline)
			fixed, _ := json.Marshal(bound)
			return e.actionPlanLocked(ctx, "theme", a, fixed)
		}
	}
	return ActionPlan{}, fault("UPDATE_INCOMPATIBLE")
}
func (e *Engine) ThemeFetch(ctx context.Context, a updateprotocol.Actor, raw json.RawMessage) (result *ThemeDownload, returnErr error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var input struct {
		PlanID      string `json:"planId"`
		Digest      string `json:"digest"`
		OperationID string `json:"operationId"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return nil, fault("PLAN_STALE")
	}
	p, err := e.actionPlan(input.PlanID, input.Digest, a)
	if err != nil || p.Kind != "theme" || len(p.Blockers) > 0 {
		return nil, fault("PLAN_STALE")
	}
	if e.active != "" || len(e.downloads) > 0 {
		return nil, fault("UPDATE_BUSY")
	}
	var target struct {
		ReleaseID      string `json:"releaseId"`
		ManifestDigest string `json:"manifestDigest"`
		PackageDigest  string `json:"packageDigest"`
	}
	json.Unmarshal(p.Payload, &target)
	o, _, err := e.begin(input.OperationID, "theme", Plan{PlanID: p.PlanID, Digest: p.Digest, ReleaseID: target.ReleaseID}, a)
	if err != nil {
		return nil, err
	}
	defer func() {
		if returnErr != nil {
			o.Phase = "failed"
			o.Error = &updateprotocol.Error{Code: "THEME_DOWNLOAD_FAILED", Message: "主题包获取未完成，请重新检查来源"}
			e.save(&o)
		}
	}()
	cat, err := e.checkedCatalog(ctx, a)
	if err != nil {
		return nil, err
	}
	var release updatefeed.Release
	for _, r := range cat.Releases {
		if r.ID == target.ReleaseID && r.Kind == "theme" && !r.Revoked && r.ManifestDigest == target.ManifestDigest && r.PackageDigest == target.PackageDigest {
			release = r
		}
	}
	if release.ID == "" {
		return nil, fault("PLAN_STALE")
	}
	dir := filepath.Join(e.Store.root, "staging", input.OperationID)
	bundle, err := e.boundedDownload(ctx, release, dir, a)
	if err != nil {
		return nil, err
	}
	if bundle.Release.ManifestDigest != target.ManifestDigest || bundle.Release.PackageDigest != target.PackageDigest {
		return nil, fault("PLAN_STALE")
	}
	if err = e.verifyBundleFiles(bundle); err != nil {
		return nil, err
	}
	for _, artifact := range bundle.Release.Artifacts {
		if !strings.HasSuffix(artifact.Name, ".zip") {
			continue
		}
		path := bundle.Artifacts[artifact.Name]
		if artifact.Length > 24<<20 || path == "" {
			return nil, fault("UPDATE_INCOMPATIBLE")
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() != artifact.Length {
			f.Close()
			return nil, fault("PLAN_STALE")
		}
		o.Phase = "prepared"
		o.Result = map[string]any{"packageDigest": target.PackageDigest, "archiveSha256": artifact.SHA256, "published": false}
		if err = e.save(&o); err != nil {
			f.Close()
			return nil, err
		}
		return &ThemeDownload{f, artifact.SHA256, target.PackageDigest, artifact.Length}, nil
	}
	return nil, fault("UPDATE_INCOMPATIBLE")
}

func themeBlockers(r updatefeed.Release, b Baseline) []string {
	blocks := []string{}
	if r.Revoked {
		blocks = append(blocks, "此主题发行已撤销")
	}
	if !contains(r.Platforms, b.Platform) {
		blocks = append(blocks, "此主题发行未覆盖当前平台")
	}
	if b.Schema < r.SchemaMin || b.Schema > r.SchemaMax {
		blocks = append(blocks, "当前系统数据库版本不在主题支持范围内")
	}
	if r.MinUpdaterVersion != "" && semver.Compare("v"+Version, "v"+r.MinUpdaterVersion) < 0 {
		blocks = append(blocks, "需先在服务器更新宿主更新器")
	}
	expectedRuntime := r.RuntimeBindings[b.Platform].RuntimeDigest
	if expectedRuntime == "" {
		expectedRuntime = r.RuntimeDigest
	}
	if expectedRuntime != "" && expectedRuntime != b.RuntimeDigest {
		blocks = append(blocks, "主题要求的构建运行时与当前系统不匹配")
	}
	return blocks
}
func (e *Engine) AnalyzeTheme(ctx context.Context, a updateprotocol.Actor, releaseID string) (any, error) {
	b, err := e.Runtime.Baseline(ctx)
	if err != nil {
		return nil, err
	}
	cat, err := e.checkedCatalog(ctx, a)
	if err != nil {
		return nil, err
	}
	for _, r := range cat.Releases {
		if r.ID == releaseID && r.Kind == "theme" {
			blocks := themeBlockers(r, b)
			return map[string]any{"current": b, "target": releaseProjection(r), "themeId": r.ThemeID, "packageDigest": r.PackageDigest, "compatibility": len(blocks) == 0, "blockers": blocks, "changes": strings.Join(r.Changes, "\n"), "backupImpact": "下载独立主题版本，不改变当前发布外观", "observedAt": e.now()}, nil
		}
	}
	return nil, fault("UPDATE_INCOMPATIBLE")
}

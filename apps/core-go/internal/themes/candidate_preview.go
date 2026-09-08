package themes

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

const candidatePreviewPrefix = "candidate-"

func isCandidatePreview(id string) bool { return strings.HasPrefix(id, candidatePreviewPrefix) }

// checkCandidatePreview is deliberately DB-only: ticket exchange holds a short
// write transaction, and every asset request must recheck expiry/revocation.
func (s *Service) checkCandidatePreview(ctx context.Context, preview database.Row) error {
	if !isCandidatePreview(preview.String("id")) {
		return nil
	}
	id := strings.TrimPrefix(preview.String("id"), candidatePreviewPrefix)
	if s.CandidatePreviewCheck == nil {
		return apierr.New(503, "CANDIDATE_PREVIEW_UNAVAILABLE", "候选预览服务尚未配置")
	}
	row, e := s.DB.One(ctx, "SELECT * FROM agent_candidates WHERE id=?", id)
	if e != nil {
		return e
	}
	if row == nil || row.String("state") != "ready" && row.String("state") != "deployed" || row.String("expires_at") <= database.Now() || row.String("fingerprint") != preview.String("base_fingerprint") || row.String("bundle_json") != preview.String("bundle") {
		return apierr.New(401, "PREVIEW_ACCESS_EXPIRED", "候选预览已结束，请从工作台重新打开")
	}
	var artifact build.Artifact
	if json.Unmarshal([]byte(row.String("artifact_json")), &artifact) != nil || artifact.Directory != preview.String("artifact_dir") || preview.String("expires_at") > row.String("expires_at") {
		return apierr.New(401, "PREVIEW_ACCESS_EXPIRED", "候选预览已结束，请从工作台重新打开")
	}
	return s.CandidatePreviewCheck(ctx, id)
}

// CandidatePreviewAccess issues a one-time ticket only to the candidate owner's
// browser session. It reuses the existing isolated preview origin/cookie handler
// and never invokes a builder or changes the candidate bundle.
func (s *Service) CandidatePreviewAccess(ctx context.Context, id, adminOrigin string, authorize func(context.Context) error) (map[string]any, error) {
	actor := security.FromContext(ctx)
	if actor == nil || actor.TokenHash == "" || actor.AgentGrantID != "" || authorize == nil {
		return nil, apierr.New(403, "BROWSER_REQUIRED", "请本人在后台打开候选预览")
	}
	if e := authorize(ctx); e != nil {
		return nil, e
	}
	previewID := candidatePreviewPrefix + id
	if !previewIDPattern(previewID) {
		return nil, apierr.New(404, "CANDIDATE_MISSING", "发布候选不存在")
	}
	origin := s.PreviewOrigin(previewID, adminOrigin)
	if origin == "" {
		return nil, apierr.New(503, "PREVIEW_UNCONFIGURED", "请先配置独立的网站预览域名")
	}
	if s.CandidatePreviewCheck == nil {
		return nil, apierr.New(503, "CANDIDATE_PREVIEW_UNAVAILABLE", "候选预览服务尚未配置")
	}
	row, e := s.DB.One(ctx, "SELECT * FROM agent_candidates WHERE id=? AND account_id=?", id, actor.AccountID)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, apierr.New(404, "CANDIDATE_MISSING", "发布候选不存在")
	}
	if e = s.CandidatePreviewCheck(ctx, id); e != nil {
		return nil, e
	}
	var artifact build.Artifact
	if json.Unmarshal([]byte(row.String("artifact_json")), &artifact) != nil {
		return nil, apierr.New(409, "CANDIDATE_NOT_READY", "候选尚未完成构建")
	}
	directory, e := filepath.Abs(filepath.Join(s.DataDir, "releases", id))
	if e != nil || directory != artifact.Directory {
		return nil, apierr.New(409, "ARTIFACT_CHANGED", "候选产物位置已改变")
	}
	// File verification is outside the writer transaction.
	checked, e := build.VerifyArtifact(directory, id)
	if e != nil {
		return nil, e
	}
	checkedJSON, _ := json.Marshal(checked.Manifest)
	storedJSON, _ := json.Marshal(artifact.Manifest)
	if !bytes.Equal(checkedJSON, storedJSON) {
		return nil, apierr.New(409, "ARTIFACT_CHANGED", "候选产物已改变，请重新准备")
	}
	bundle, e := decode([]byte(row.String("bundle_json")))
	if e != nil {
		return nil, e
	}
	if hash(raw(bundle)) != checked.Manifest.BundleSHA256 {
		return nil, apierr.New(409, "ARTIFACT_CHANGED", "候选冻结包与产物不一致")
	}
	snapshot, ok := object(value(bundle, "theme"))
	if !ok {
		return nil, apierr.New(409, "ARTIFACT_CHANGED", "候选主题信息无效")
	}
	state, e := s.DB.One(ctx, "SELECT selection_revision FROM theme_state WHERE id=1")
	if e != nil || state == nil {
		return nil, apierr.New(409, "THEME_SELECTION_CONFLICT", "主题状态已改变，请重新准备")
	}
	ticket := token()
	expires := time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05.000Z")
	if row.String("expires_at") < expires {
		expires = row.String("expires_at")
	}
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := authorize(ctx); e != nil {
			return e
		}
		if e := s.CandidatePreviewCheck(ctx, id); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO theme_previews(id,state,bundle,base_fingerprint,selection_revision,package_digest,config_revision,created_at,expires_at,artifact_dir) VALUES(?,'ready',?,?,?,?,?,?,?,?)", previewID, row.String("bundle_json"), row.String("fingerprint"), state.Int("selection_revision"), text(snapshot, "packageDigest"), integer(value(snapshot, "configRevision")), database.Now(), row.String("expires_at"), directory); e != nil {
			return e
		}
		preview, e := s.previewRow(ctx, previewID)
		if e != nil {
			return e
		}
		if preview.String("state") != "ready" || preview.String("expires_at") <= database.Now() {
			return apierr.New(409, "THEME_PREVIEW_EXPIRED", "预览已过期，请重新准备")
		}
		if e = s.checkCandidatePreview(ctx, preview); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO theme_preview_tickets VALUES(?,?,?)", hash([]byte(ticket)), previewID, expires); e != nil {
			return e
		}
		return s.audit(ctx, "release.candidate.preview", id)
	})
	if e != nil {
		return nil, e
	}
	return map[string]any{"url": origin + "/__preview/enter?ticket=" + url.QueryEscape(ticket), "expiresAt": expires}, nil
}
func previewIDPattern(id string) bool {
	return previewID.MatchString(id) && len(strings.Split(id, ".")[0]) <= 63
}

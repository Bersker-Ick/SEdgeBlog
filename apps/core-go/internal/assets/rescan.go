package assets

import (
	"context"
	"encoding/json"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type scanOperation struct {
	OperationID        string `json:"operationId"`
	BaseRevision       int64  `json:"baseRevision"`
	BasePolicyRevision int64  `json:"basePolicyRevision"`
}

func (s *Service) scanOwner(ctx context.Context, p *security.Principal) error {
	if e := s.authorize(ctx, p, "storage.manage"); e != nil {
		return e
	}
	if p.Role != "owner" {
		return fail(403, "OWNER_REQUIRED", "只有站点所有者可以执行附件检查操作")
	}
	return s.Security.RequireStepUp(ctx, p)
}
func (s *Service) Rescan(ctx context.Context, p *security.Principal, id string, raw any) (any, error) {
	var input scanOperation
	o, e := parse("AssetRescanInputSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	if e = s.scanOwner(ctx, p); e != nil {
		return nil, e
	}
	return s.request(ctx, p, input.OperationID, []any{"rescan", id, o}, func(ctx context.Context) (any, error) {
		if e := s.scanOwner(ctx, p); e != nil {
			return nil, e
		}
		source, e := s.AuthorizeAsset(ctx, p, id, true)
		if e != nil {
			return nil, e
		}
		if source.String("kind") == "image" {
			return nil, fail(400, "ASSET_NOT_ATTACHMENT", "图片不使用附件补扫")
		}
		if source.Int("revision") != input.BaseRevision {
			return nil, fail(409, "ASSET_CONFLICT", "素材已更新，请刷新后再操作")
		}
		policy, e := s.ScanPolicy(ctx)
		if e != nil {
			return nil, e
		}
		if policy.Revision != input.BasePolicyRevision {
			return nil, fail(409, "SCAN_POLICY_CONFLICT", "附件检查设置已更新，请刷新后再操作")
		}
		if !policy.Enabled {
			return nil, fail(409, "SCAN_POLICY_DISABLED", "请先开启附件检查，再创建补扫任务")
		}
		active, e := s.DB.One(ctx, "SELECT 1 FROM asset_rescan_jobs WHERE source_id=? AND state IN ('queued','scanning')", id)
		if e != nil {
			return nil, e
		}
		if active != nil {
			return nil, fail(409, "ASSET_RESCAN_BUSY", "此附件已有补扫任务，请等待当前任务完成")
		}
		job, e := database.NewID()
		if e != nil {
			return nil, e
		}
		stamp := s.now()
		if _, e = s.DB.Exec(ctx, "UPDATE asset_sources SET revision=revision+1 WHERE id=?", id); e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, `INSERT INTO asset_rescan_jobs(id,source_id,actor_id,username,security_version,permissions_version,source_revision,policy_revision,source_sha256,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,'queued',?,?)`, job, id, p.AccountID, p.Username, p.SecurityVersion, p.PermissionsVersion, input.BaseRevision+1, policy.Revision, source["sha256"], stamp, stamp); e != nil {
			return nil, e
		}
		if e = s.Security.BindAgentJob(ctx, p, "asset-rescan", job); e != nil {
			return nil, e
		}
		if e = s.audit(ctx, "asset.rescan.request", job); e != nil {
			return nil, e
		}
		return s.RescanJob(ctx, p, job)
	})
}
func (s *Service) RescanJob(ctx context.Context, p *security.Principal, id string) (map[string]any, error) {
	row, e := s.DB.One(ctx, "SELECT * FROM asset_rescan_jobs WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, fail(404, "ASSET_RESCAN_MISSING", "补扫记录不存在")
	}
	source, e := s.AuthorizeAsset(ctx, p, row.String("source_id"), false)
	if e != nil {
		return nil, e
	}
	var result struct {
		State   string `json:"state"`
		Version string `json:"version"`
	}
	if row.String("result") != "" {
		if e = json.Unmarshal([]byte(row.String("result")), &result); e != nil {
			return nil, e
		}
	}
	return map[string]any{"id": row["id"], "sourceId": row["source_id"], "revision": source["revision"], "policyRevision": row["policy_revision"], "state": row["state"], "scanState": result.State, "scanVersion": result.Version, "createdAt": row["created_at"], "updatedAt": row["updated_at"], "error": row["error"]}, nil
}
func (s *Service) RetryScanPolicy(ctx context.Context, p *security.Principal, id string, raw any) (any, error) {
	var input scanOperation
	o, e := parse("AssetScanRetryInputSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	if e = s.scanOwner(ctx, p); e != nil {
		return nil, e
	}
	return s.request(ctx, p, input.OperationID, []any{"retry-scan-policy", id, o}, func(ctx context.Context) (any, error) {
		if e := s.scanOwner(ctx, p); e != nil {
			return nil, e
		}
		job, e := s.Job(ctx, p, id)
		if e != nil {
			return nil, e
		}
		source, e := s.AuthorizeAsset(ctx, p, job["sourceId"].(string), true)
		if e != nil {
			return nil, e
		}
		if source.String("kind") == "image" {
			return nil, fail(400, "ASSET_NOT_ATTACHMENT", "图片不使用附件检查重试")
		}
		if source.Int("revision") != input.BaseRevision {
			return nil, fail(409, "ASSET_CONFLICT", "素材已更新，请刷新后再操作")
		}
		if source.String("scan_state") == "rejected" {
			return nil, fail(422, "ASSET_SCAN_REJECTED", "附件未通过检查，关闭检查不能放行此文件")
		}
		policy, e := s.ScanPolicy(ctx)
		if e != nil {
			return nil, e
		}
		if policy.Revision != input.BasePolicyRevision {
			return nil, fail(409, "SCAN_POLICY_CONFLICT", "附件检查设置已更新，请刷新后再操作")
		}
		if policy.Enabled {
			return nil, fail(409, "SCAN_POLICY_ENABLED", "检查已开启，请恢复检查服务后使用普通重试")
		}
		if job["canRetry"] != true {
			return nil, fail(409, "ASSET_JOB_STATE", "此任务当前不能重试，请刷新状态")
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO asset_scan_bindings VALUES('retry',?,?) ON CONFLICT(entity_type,entity_id) DO UPDATE SET revision=excluded.revision", id, policy.Revision); e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE asset_sources SET revision=revision+1 WHERE id=?", source["id"]); e != nil {
			return nil, e
		}
		if e = s.audit(ctx, "asset.scan-policy.retry", id); e != nil {
			return nil, e
		}
		return s.RetryJob(ctx, p, id, false)
	})
}

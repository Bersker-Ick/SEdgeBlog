package assets

import (
	"context"
	"encoding/json"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type ScanPolicy struct {
	Revision  int64  `json:"revision"`
	Enabled   bool   `json:"enabled"`
	UpdatedAt string `json:"updatedAt"`
}

func (s *Service) ScanPolicy(ctx context.Context) (ScanPolicy, error) {
	r, e := s.DB.One(ctx, "SELECT r.* FROM scan_policy_revisions r JOIN scan_policy_state s ON s.revision=r.revision WHERE s.id=1")
	if e != nil {
		return ScanPolicy{}, e
	}
	if r == nil {
		return ScanPolicy{}, fail(503, "SCAN_POLICY_UNAVAILABLE", "附件检查设置暂不可用")
	}
	return ScanPolicy{r.Int("revision"), r.Bool("enabled"), r.String("created_at")}, nil
}
func (s *Service) SetScanPolicy(ctx context.Context, p *security.Principal, raw any) (out ScanPolicy, err error) {
	var input struct {
		OperationID  string `json:"operationId"`
		BaseRevision int64  `json:"baseRevision"`
		Enabled      bool   `json:"enabled"`
	}
	o, e := parse("ScanPolicyInputSchema", raw, &input)
	if e != nil {
		return out, e
	}
	if e = s.authorize(ctx, p, "storage.manage"); e != nil {
		return out, e
	}
	if p.Role != "owner" {
		return out, fail(403, "OWNER_REQUIRED", "只有站点所有者可以修改附件检查设置")
	}
	if e = s.Security.RequireStepUp(ctx, p); e != nil {
		return out, e
	}
	hash, e := cryptox.LegacyJSONHash(o)
	if e != nil {
		return out, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "storage.manage"); e != nil {
			return e
		}
		if p.Role != "owner" {
			return fail(403, "OWNER_REQUIRED", "只有站点所有者可以修改附件检查设置")
		}
		prior, e := s.DB.One(ctx, "SELECT * FROM scan_policy_operations WHERE actor_id=? AND operation_id=?", p.AccountID, input.OperationID)
		if e != nil {
			return e
		}
		if prior != nil {
			if prior.String("request_hash") != hash {
				return fail(409, "OPERATION_CONFLICT", "操作编号已用于不同请求")
			}
			return json.Unmarshal([]byte(prior.String("result")), &out)
		}
		current, e := s.ScanPolicy(ctx)
		if e != nil {
			return e
		}
		if current.Revision != input.BaseRevision {
			return fail(409, "SCAN_POLICY_CONFLICT", "附件检查设置已更新，请刷新后重试")
		}
		out = ScanPolicy{current.Revision + 1, input.Enabled, s.now()}
		if _, e = s.DB.Exec(ctx, "INSERT INTO scan_policy_revisions VALUES(?,?,?,?)", out.Revision, out.Enabled, p.AccountID, out.UpdatedAt); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE scan_policy_state SET revision=? WHERE id=1", out.Revision); e != nil {
			return e
		}
		if out.Enabled {
			if _, e = s.DB.Exec(ctx, "INSERT INTO asset_scan_bindings SELECT 'required-version',v.id,? FROM asset_versions v JOIN asset_sources a ON a.id=v.source_id WHERE a.kind!='image' AND v.state NOT IN ('ready','cancelled') ON CONFLICT(entity_type,entity_id) DO UPDATE SET revision=excluded.revision", out.Revision); e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO asset_scan_bindings SELECT 'required-upload',id,? FROM asset_uploads WHERE state NOT IN ('ready','cancelled') ON CONFLICT(entity_type,entity_id) DO UPDATE SET revision=excluded.revision", out.Revision); e != nil {
				return e
			}
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO scan_policy_operations VALUES(?,?,?,?)", p.AccountID, input.OperationID, hash, jsonText(out)); e != nil {
			return e
		}
		return s.audit(ctx, "asset.scan-policy.update", jsonText(out.Revision))
	})
	return
}
func (s *Service) scanBinding(ctx context.Context, entity, id string) (ScanPolicy, error) {
	r, e := s.DB.One(ctx, "SELECT r.* FROM scan_policy_revisions r JOIN asset_scan_bindings b ON b.revision=r.revision WHERE b.entity_type=? AND b.entity_id=?", entity, id)
	if e != nil {
		return ScanPolicy{}, e
	}
	if r == nil {
		// Missing bindings belong to historical Node jobs. Their original mandatory
		// scanning requirement is preserved even when the new current policy is off.
		return ScanPolicy{Revision: 1, Enabled: true}, nil
	}
	return ScanPolicy{r.Int("revision"), r.Bool("enabled"), r.String("created_at")}, nil
}
func (s *Service) bindScan(ctx context.Context, entity, id string, revision int64) error {
	_, e := s.DB.Exec(ctx, "INSERT INTO asset_scan_bindings VALUES(?,?,?)", entity, id, revision)
	return e
}
func (s *Service) Capabilities(ctx context.Context) (map[string]any, error) {
	p, e := s.ScanPolicy(ctx)
	if e != nil {
		return nil, e
	}
	scan := s.available("scan")
	inspect := s.available("inspect")
	return map[string]any{"images": s.available("media") && s.options.ImageProcessorVersion != "", "attachments": inspect && (!p.Enabled || scan), "scannerConfigured": scan, "probeConfigured": inspect, "avif": s.options.AVIF}, nil
}

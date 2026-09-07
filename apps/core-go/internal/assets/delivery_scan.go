package assets

import (
	"context"
	"errors"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

// A policy upgrade is additive to the immutable upload/version binding. Only an
// explicit owner retry at a later disabled revision can relax a waiting job.
func (s *Service) deliveryScanPolicy(ctx context.Context, job database.Row) (ScanPolicy, error) {
	frozen, e := s.scanBinding(ctx, "version", job.String("version_id"))
	if e != nil {
		return ScanPolicy{}, e
	}
	current, e := s.ScanPolicy(ctx)
	if e != nil {
		return ScanPolicy{}, e
	}
	required, e := s.DB.One(ctx, "SELECT revision FROM asset_scan_bindings WHERE entity_type='required-version' AND entity_id=?", job["version_id"])
	if e != nil {
		return ScanPolicy{}, e
	}
	revision := int64(0)
	if frozen.Enabled {
		revision = frozen.Revision
	}
	if required.Int("revision") > revision {
		revision = required.Int("revision")
	}
	override, e := s.DB.One(ctx, "SELECT b.revision,r.enabled FROM asset_scan_bindings b JOIN scan_policy_revisions r ON r.revision=b.revision WHERE b.entity_type='retry' AND b.entity_id=?", job["id"])
	if e != nil {
		return ScanPolicy{}, e
	}
	if override != nil && !override.Bool("enabled") && override.Int("revision") >= revision {
		revision = 0
	}
	if current.Enabled {
		revision = current.Revision
	}
	if revision > 0 {
		return ScanPolicy{Revision: revision, Enabled: true}, nil
	}
	return current, nil
}

// This read-only check is also called inside the final ready transaction. No
// executor or external I/O may run in that transaction.
func (s *Service) checkDeliveryScan(ctx context.Context, job database.Row) error {
	source, e := s.Source(ctx, job.String("source_id"))
	if e != nil || source.String("kind") == "image" {
		return e
	}
	if source.String("scan_state") == "rejected" {
		return fail(422, "ASSET_SCAN_REJECTED", "附件未通过检查，请使用可信来源重新导出")
	}
	policy, e := s.deliveryScanPolicy(ctx, job)
	if e != nil {
		return e
	}
	if policy.Enabled && source.String("scan_state") != "clean" {
		return fail(409, "ASSET_SCAN_REQUIRED", "附件需要完成检查后才能交付")
	}
	if !policy.Enabled && source.String("scan_state") == "unavailable" {
		override, e := s.DB.One(ctx, "SELECT 1 FROM asset_scan_bindings WHERE entity_type='retry' AND entity_id=?", job["id"])
		if e != nil {
			return e
		}
		if override == nil {
			return fail(503, "ASSET_SCAN_UNAVAILABLE", "附件检查尚未完成，请由所有者确认后重试")
		}
	}
	return nil
}

func (s *Service) ensureDeliveryScan(ctx context.Context, job database.Row, original string, guard func(context.Context) error) error {
	source, e := s.Source(ctx, job.String("source_id"))
	if e != nil || source.String("kind") == "image" {
		return e
	}
	if source.String("scan_state") == "rejected" {
		return fail(422, "ASSET_SCAN_REJECTED", "附件未通过检查，请使用可信来源重新导出")
	}
	policy, e := s.deliveryScanPolicy(ctx, job)
	if e != nil {
		return e
	}
	if source.String("scan_state") == "clean" {
		return nil
	}
	if !policy.Enabled {
		if e = s.checkDeliveryScan(ctx, job); e != nil {
			return e
		}
		return s.DB.Tx(ctx, func(ctx context.Context) error {
			if e := guard(ctx); e != nil {
				return e
			}
			if e := s.checkDeliveryScan(ctx, job); e != nil {
				return e
			}
			_, e := s.DB.Exec(ctx, "UPDATE asset_sources SET scan_state='skipped-policy',scan_version='' WHERE id=? AND scan_state!='rejected'", job["source_id"])
			return e
		})
	}
	if e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := guard(ctx); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "INSERT INTO asset_scan_bindings VALUES('required-version',?,?) ON CONFLICT(entity_type,entity_id) DO UPDATE SET revision=MAX(revision,excluded.revision)", job["version_id"], policy.Revision); e != nil {
			return e
		}
		return s.setJobState(ctx, job.String("id"), "scanning", nil, 30)
	}); e != nil {
		return e
	}
	scan := protocol.ScanResult{State: "unavailable", Message: "附件检查服务暂不可用，请恢复服务后重试"}
	if s.available("scan") {
		path, runErr := s.execute(ctx, job, "scan", protocol.ScanRequest{SchemaVersion: 1, ScanPolicyRevision: policy.Revision}, original, guard)
		if runErr == nil {
			e = readResult(path, &scan)
		} else {
			e = runErr
		}
		if e != nil {
			if check := guard(ctx); check != nil {
				return check
			}
			scan = protocol.ScanResult{State: "unavailable", Message: "附件检查未完成，请恢复服务后重试"}
		}
	}
	if scan.State != "clean" && scan.State != "rejected" && scan.State != "unavailable" {
		return errors.New("invalid scan result")
	}
	if e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := guard(ctx); e != nil {
			return e
		}
		fresh, e := s.Source(ctx, job.String("source_id"))
		if e != nil {
			return e
		}
		if fresh.String("scan_state") == "rejected" && scan.State != "rejected" {
			return fail(422, "ASSET_SCAN_REJECTED", "附件未通过检查，请使用可信来源重新导出")
		}
		_, e = s.DB.Exec(ctx, "UPDATE asset_sources SET scan_state=?,scan_version=? WHERE id=?", scan.State, scan.Version, job["source_id"])
		return e
	}); e != nil {
		return e
	}
	if scan.State == "rejected" {
		return fail(422, "ASSET_SCAN_REJECTED", "附件未通过检查，请使用可信来源重新导出")
	}
	if scan.State == "unavailable" {
		return fail(503, "ASSET_SCAN_UNAVAILABLE", scan.Message)
	}
	return s.checkDeliveryScan(ctx, job)
}

func (s *Service) checkSourceScan(ctx context.Context, id string) error {
	source, e := s.Source(ctx, id)
	if e != nil {
		return e
	}
	if source.String("scan_state") == "rejected" {
		return fail(422, "ASSET_SCAN_REJECTED", "附件未通过检查，请从内容中移除或使用可信来源重新导出")
	}
	return nil
}

// CheckBundleScan revalidates a previously frozen release at delivery time.
// It performs database reads only and is safe inside the publication commit.
func (s *Service) CheckBundleScan(ctx context.Context, bundle cryptox.OrderedObject) error {
	ids := map[string]bool{}
	for _, key := range []string{"images", "attachments"} {
		items, _ := contracts.Get(contracts.Get(bundle, "mediaManifest"), key).([]any)
		for _, item := range items {
			if id, ok := contracts.Get(item, "sourceId").(string); ok && id != "" {
				ids[id] = true
			}
		}
	}
	items, _ := contracts.Get(bundle, "localAssets").([]any)
	for _, item := range items {
		if id, ok := contracts.Get(item, "sourceId").(string); ok && id != "" {
			ids[id] = true
		}
	}
	for id := range ids {
		if e := s.checkSourceScan(ctx, id); e != nil {
			return e
		}
	}
	return nil
}

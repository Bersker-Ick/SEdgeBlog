package releaseworker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
)

func nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}
func targetIdentity(t providers.Target) string {
	region := t.Region
	if region == "" {
		region = "china"
	}
	b, _ := json.Marshal([]any{t.Provider, nullable(t.AccountID), t.ProjectName, nullable(t.ProjectID), t.Environment, nullable(t.Branch), region, nullable(t.ProjectURL)})
	return string(b)
}
func (s *Service) targetMatches(ctx context.Context, id, releaseID string, target providers.Target, allowInitial bool) (bool, error) {
	row, e := s.DB.One(ctx, "SELECT target_snapshot FROM deployment_target_bindings WHERE deployment_id=?", id)
	if e != nil {
		return false, e
	}
	if row == nil {
		row, e = s.DB.One(ctx, "SELECT target_snapshot FROM deployment_preflights WHERE release_id=? AND target_id=?", releaseID, target.ID)
		if e != nil {
			return false, e
		}
	}
	snapshot := ""
	if row != nil && row.String("target_snapshot") != "null" {
		snapshot = row.String("target_snapshot")
		var frozen providers.Target
		if json.Unmarshal([]byte(snapshot), &frozen) != nil || targetIdentity(frozen) != targetIdentity(target) {
			return false, nil
		}
	}
	if snapshot == "" {
		if !allowInitial {
			return false, nil
		}
		raw, e := json.Marshal(target)
		if e != nil {
			return false, e
		}
		snapshot = string(raw)
	}
	_, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO deployment_target_bindings VALUES(?,?)", id, snapshot)
	return e == nil, e
}
func (s *Service) deploy(ctx context.Context, owner string, owns func() bool, targets []providers.Target) (bool, error) {
	targetMap := map[string]providers.Target{}
	for _, t := range targets {
		targetMap[t.ID] = t
	}
	rows, e := s.DB.Query(ctx, `SELECT d.*,r.artifact_dir,r.revoked FROM deployments d JOIN releases r ON r.id=d.release_id WHERE d.state IN ('unknown','verifying','queued') OR (d.state='blocked' AND d.error LIKE '容量检查：%' AND EXISTS(SELECT 1 FROM release_capacity_state cs WHERE cs.release_id=d.release_id AND cs.state IN ('blocked','awaiting_ack'))) ORDER BY CASE WHEN d.state IN ('unknown','verifying') THEN 0 ELSE 1 END,d.generation,d.target`)
	if e != nil {
		return false, e
	}
	seen := map[string]bool{}
	for _, d := range rows {
		if !owns() {
			return false, nil
		}
		targetID := d.String("target")
		if seen[targetID] {
			continue
		}
		seen[targetID] = true
		target, ok := targetMap[targetID]
		if !ok {
			if _, e = s.DB.Exec(ctx, "UPDATE deployments SET error='发布目标配置缺失，等待恢复配置' WHERE id=?", d.String("id")); e != nil {
				return false, e
			}
			continue
		}
		if d.String("state") != "blocked" {
			match, e := s.targetMatches(ctx, d.String("id"), d.String("release_id"), target, d.String("state") == "queued" && d.String("provider_id") == "")
			if e != nil {
				return false, e
			}
			if !match {
				if e = s.identityError(ctx, d.String("id")); e != nil {
					return false, e
				}
				continue
			}
		}
		if d.String("state") == "unknown" || d.String("state") == "verifying" {
			result := s.Client.Reconcile(ctx, target, d.String("provider_id"), d.String("release_id"))
			if !owns() {
				return true, nil
			}
			if s.checkReleaseScan(ctx, d.String("release_id")) != nil {
				if result.State == "succeeded" {
					result.State = "blocked"
				}
				result.Error = "文件检查结果已改变，请先核对远端已有副本再处理并重新发布"
			}
			_, e = s.DB.Exec(ctx, "UPDATE deployments SET state=?,provider_id=coalesce(?,provider_id),url=coalesce(?,url),error=? WHERE id=?", result.State, result.DeploymentID, result.URL, nullable(result.Error), d.String("id"))
			if e != nil {
				return true, e
			}
			continue
		}
		if d.Bool("revoked") {
			if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error='内容已撤回' WHERE id=?", d.String("id")); e != nil {
				return false, e
			}
			continue
		}
		earlier, e := s.DB.Query(ctx, "SELECT targets FROM releases WHERE generation<? AND state IN ('queued','building') AND revoked=0", d.Int("generation"))
		if e != nil {
			return false, e
		}
		pending := false
		for _, r := range earlier {
			var selected []string
			if e = json.Unmarshal([]byte(r.String("targets")), &selected); e != nil {
				return false, e
			}
			if contains(selected, targetID) {
				pending = true
				break
			}
		}
		if pending {
			continue
		}
		unresolved, e := s.DB.One(ctx, "SELECT 1 FROM deployments WHERE target=? AND id!=? AND state IN ('unknown','uploading','verifying')", targetID, d.String("id"))
		if e != nil {
			return false, e
		}
		if unresolved != nil {
			continue
		}
		newer, e := s.DB.One(ctx, "SELECT 1 FROM deployments WHERE target=? AND generation>? AND state='succeeded'", targetID, d.Int("generation"))
		if e != nil {
			return false, e
		}
		if newer != nil {
			if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='superseded' WHERE id=?", d.String("id")); e != nil {
				return false, e
			}
			continue
		}
		if e = s.checkReleaseScan(ctx, d.String("release_id")); e != nil {
			if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error='文件检查结果已改变，请处理对应素材后重新发布' WHERE id=?", d.String("id")); e != nil {
				return false, e
			}
			continue
		}
		if s.CandidateCheck != nil {
			if e = s.CandidateCheck(ctx, d.String("release_id")); e != nil {
				if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error='候选已改变，请重新生成并确认发布' WHERE id=?", d.String("id")); e != nil {
					return false, e
				}
				continue
			}
		}
		if e = s.Publishing.ValidateReleaseGrant(ctx, d.String("release_id")); e != nil {
			if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error='发布授权已失效，请重新确认发布' WHERE id=?", d.String("id")); e != nil {
				return false, e
			}
			continue
		}
		if s.Capacity == nil {
			return false, errors.New("release capacity gate required")
		}
		allowed, e := s.Capacity(ctx, d.String("release_id"), targets, owns)
		if e != nil {
			if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error='容量检查：暂时无法检查，请稍后重新检查' WHERE id=?", d.String("id")); e != nil {
				return false, e
			}
			delete(seen, targetID)
			continue
		}
		if !allowed {
			delete(seen, targetID)
			continue
		}
		match, e := s.targetMatches(ctx, d.String("id"), d.String("release_id"), target, true)
		if e != nil {
			return false, e
		}
		if !match {
			if e = s.identityError(ctx, d.String("id")); e != nil {
				return false, e
			}
			continue
		}
		if !owns() {
			return false, nil
		}
		if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='uploading',lease_owner=?,lease_until=? WHERE id=?", owner, s.leaseUntil(), d.String("id")); e != nil {
			return false, e
		}
		guard := func(ctx context.Context) error {
			if !owns() {
				return unavailable()
			}
			if e := s.checkReleaseScan(ctx, d.String("release_id")); e != nil {
				return e
			}
			if s.CandidateCheck != nil {
				if e := s.CandidateCheck(ctx, d.String("release_id")); e != nil {
					return e
				}
			}
			if e := s.Publishing.ValidateReleaseGrant(ctx, d.String("release_id")); e != nil {
				return e
			}
			live, e := s.DB.One(ctx, "SELECT state,lease_owner FROM deployments WHERE id=?", d.String("id"))
			if e != nil {
				return e
			}
			if live.String("state") != "uploading" || live.String("lease_owner") != owner {
				return unavailable()
			}
			// Resolve the live configuration again, never trust an edited local label.
			current, e := s.Targets(ctx)
			if e != nil {
				return e
			}
			for _, t := range current {
				if t.ID == target.ID && targetIdentity(t) == targetIdentity(target) {
					return nil
				}
			}
			return unavailable()
		}
		client := s.Client
		client.BeforeSubmit = guard
		if s.Uploads != nil {
			client.Transfer = s.Uploads.ProviderTransfer(d.String("release_id")+":"+d.String("id"), guard)
		}
		if e = guard(ctx); e != nil {
			if !owns() {
				return true, nil
			}
			_, updateErr := s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error='发布授权或目标配置已改变，请重新确认发布',lease_owner=NULL WHERE id=?", d.String("id"))
			return true, updateErr
		}
		result, e := client.Deploy(ctx, target, d.String("artifact_dir"), d.String("release_id"))
		if !owns() {
			return true, nil
		}
		if e == nil {
			e = s.recordDeploymentResult(ctx, d.String("id"), d.String("release_id"), result)
			return true, e
		}
		uncertain := true
		message := "平台响应尚未确认"
		var public *providers.Error
		if errors.As(e, &public) {
			uncertain = public.Uncertain
			message = public.Message
		}
		state := "failed"
		if uncertain {
			state = "unknown"
		}
		_, e = s.DB.Exec(ctx, "UPDATE deployments SET state=?,error=?,lease_owner=NULL WHERE id=?", state, message, d.String("id"))
		return true, e
	}
	return s.cleanup(ctx, owns, targetMap)
}
func (s *Service) identityError(ctx context.Context, id string) error {
	_, e := s.DB.Exec(ctx, "UPDATE deployments SET error='发布目标身份已改变或历史快照缺失，请从备份恢复原目标快照与配置后再核对；新项目请使用新的目标名称' WHERE id=?", id)
	return e
}

func (s *Service) recordDeploymentResult(ctx context.Context, id, releaseID string, result providers.Result) error {
	state := result.State
	err := s.DB.Tx(ctx, func(ctx context.Context) error {
		var message any
		if s.checkReleaseScan(ctx, releaseID) != nil {
			if state == "succeeded" {
				state = "blocked"
			}
			message = "文件检查结果已改变，请等待远端结果核对并处理已有副本后重新发布"
		}
		_, e := s.DB.Exec(ctx, "UPDATE deployments SET state=?,provider_id=?,url=?,error=?,lease_owner=NULL WHERE id=?", state, result.DeploymentID, result.URL, message, id)
		return e
	})
	if err != nil || state != "succeeded" || s.AfterReleaseSucceeded == nil {
		return err
	}
	// Notify search engines once the whole release landed. The callback is
	// idempotent per (release, engine) and swallows its own errors, so a push
	// problem cannot turn a successful deploy into a failure.
	if deployed, e := s.releaseDeployed(ctx, releaseID); e == nil && deployed {
		_ = s.AfterReleaseSucceeded(ctx, releaseID)
	}
	return nil
}

// releaseDeployed reports whether every deployment of the release succeeded.
// Superseded rows are not success: a newer release replaced them.
func (s *Service) releaseDeployed(ctx context.Context, releaseID string) (bool, error) {
	row, err := s.DB.One(ctx, `SELECT COUNT(*) total, COALESCE(SUM(CASE WHEN state='succeeded' THEN 1 ELSE 0 END),0) ok
FROM deployments WHERE release_id=?`, releaseID)
	if err != nil || row == nil {
		return false, err
	}
	total := row.Int("total")
	return total > 0 && row.Int("ok") == total, nil
}

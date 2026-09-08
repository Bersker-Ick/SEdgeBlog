package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/capacity"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func agentTargetStrings(v any) []string {
	raw, _ := json.Marshal(v)
	out := []string{}
	_ = json.Unmarshal(raw, &out)
	return out
}
func (a *App) agentTargets(ctx context.Context, p *security.Principal, v any) ([]string, error) {
	targets := agentTargetStrings(v)
	if len(targets) == 0 {
		return nil, apierr.New(400, "TARGET_REQUIRED", "请明确选择发布目标")
	}
	if _, e := a.publicationTargets(targets); e != nil {
		return nil, e
	}
	for _, id := range targets {
		if _, e := a.Security.Authorize(ctx, p, "content.publish", security.Resource{TargetID: id}); e != nil {
			return nil, e
		}
	}
	return targets, nil
}
func (a *App) agentReleaseScope(ctx context.Context, p *security.Principal, id string) (database.Row, error) {
	r, e := a.DB.One(ctx, "SELECT id,generation,state,revoked,targets FROM releases WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(404, "NOT_FOUND", "发布不存在")
	}
	if _, e = a.agentTargets(ctx, p, json.RawMessage(r.String("targets"))); e != nil {
		return nil, e
	}
	sels, e := a.Publishing.BundleSelections(ctx, id)
	if e != nil {
		return nil, e
	}
	for _, sel := range sels {
		if _, e = a.Security.Authorize(ctx, p, "content.publish", security.Resource{ContentID: sel.ID}); e != nil {
			return nil, e
		}
	}
	return r, nil
}
func (a *App) agentReconcileRelease(ctx context.Context, p *security.Principal, id string) (any, error) {
	if _, e := a.agentReleaseScope(ctx, p, id); e != nil {
		return nil, e
	}
	// The persistent release worker already prioritizes unknown/verifying. Keep the
	// original remote receipt and never move unknown back into the upload queue.
	rows, e := a.DB.Query(ctx, "SELECT id,target,state FROM deployments WHERE release_id=? ORDER BY target", id)
	if e != nil {
		return nil, e
	}
	return map[string]any{"releaseId": id, "deployments": rows, "reconciliation": "persistent-worker"}, nil
}
func (a *App) agentRetryRelease(ctx context.Context, p *security.Principal, id string) (any, error) {
	r, e := a.agentReleaseScope(ctx, p, id)
	if e != nil {
		return nil, e
	}
	e = a.Publishing.RetryRelease(ctx, p, id, agentTargetStrings(json.RawMessage(r.String("targets"))), "根据已批准诊断计划重试", func(ctx context.Context, id string) error {
		directory := filepath.Join(a.options.DataDir, "releases", id)
		task, e := a.DB.One(ctx, "SELECT b.executor_task_id,t.state FROM go_artifact_builds b LEFT JOIN go_executor_tasks t ON t.id=b.executor_task_id WHERE b.output_dir=?", directory)
		if e != nil {
			return e
		}
		if task == nil {
			return nil
		}
		switch task.String("state") {
		case "failed", "cancelled", "accepted", "released", "":
			_, e = a.DB.Exec(ctx, "DELETE FROM go_artifact_builds WHERE output_dir=?", directory)
			return e
		default:
			return apierr.New(409, "BUILD_RESULT_PENDING", "原构建仍待核对")
		}
	})
	return map[string]any{"releaseId": id, "queued": e == nil}, e
}
func (a *App) registerAgentPublishing() {
	load := a.options.LoadTargets
	if load == nil {
		load = func(context.Context) ([]providers.Target, error) { return a.options.ProviderTargets, nil }
	}
	dataDir := a.options.DataDir
	if dataDir == "" {
		dataDir = filepath.Dir(a.DB.Path)
	}
	candidates := &publishing.CandidateService{Publishing: a.Publishing, Builder: a.Build, DataDir: dataDir, Targets: load, CheckBundleScan: a.Assets.CheckBundleScan, CapacityFingerprint: func(ctx context.Context, bundle cryptox.OrderedObject, artifact *build.Artifact, targets []providers.Target) (string, error) {
		reports, e := capacity.CapacityReportsForFiles(artifact.Manifest.Files, targets, capacity.FileOptions{ArtifactSHA256: artifact.Manifest.SHA256})
		if e != nil {
			return "", e
		}
		stable := []string{}
		for _, r := range reports {
			if r.Blocked {
				return "", apierr.New(409, "CAPACITY_BLOCKED", "候选超过发布容量限制，请调整素材后重建")
			}
			stable = append(stable, r.Fingerprint)
		}
		return agentapi.Hash(stable), nil
	}}
	a.Themes.CandidatePreviewCheck = candidates.ValidatePreview
	a.route("GET /api/admin/agent-candidates/{id}", true, func(r *http.Request) (response, error) {
		v, e := candidates.Get(r.Context(), security.FromContext(r.Context()), r.PathValue("id"))
		return response{Data: v}, e
	})
	a.route("POST /api/admin/agent-candidates/{id}/preview-access", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		v, e := a.Themes.CandidatePreviewAccess(r.Context(), r.PathValue("id"), r.Header.Get("Origin"), func(ctx context.Context) error {
			_, e := candidates.Get(ctx, p, r.PathValue("id"))
			return e
		})
		return response{Data: v}, e
	})
	a.Candidates = candidates
	a.ReleaseWorker.CandidateCheck = candidates.ValidateRelease
	a.Agents.Bind("release.prepare", agentapi.Binding{External: true, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		if _, e := a.agentTargets(ctx, p, m["targets"]); e != nil {
			return nil, e
		}
		var input publishing.CandidateInput
		if e := json.Unmarshal(agentJSON(m), &input); e != nil {
			return nil, e
		}
		if _, e := a.Security.Authorize(ctx, p, "content.publish", security.Resource{BatchItems: int64(len(input.Selections))}); e != nil {
			return nil, e
		}
		v, e := candidates.Prepare(ctx, p, input)
		if e != nil {
			return nil, e
		}
		out := agentapi.Object(v)
		out["reviewUrl"] = "/admin/ai?candidate=" + v.ID
		return out, nil
	}})
	a.Agents.Bind("release.get", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		r, e := a.DB.One(ctx, "SELECT 1 FROM agent_candidates WHERE id=? AND grant_id=?", id, p.AgentGrantID)
		if e != nil {
			return nil, e
		}
		if r != nil {
			return candidates.Get(ctx, p, id)
		}
		release, e := a.agentReleaseScope(ctx, p, id)
		if e != nil {
			return nil, e
		}
		deploys, e := a.DB.Query(ctx, "SELECT id,target,state,url FROM deployments WHERE release_id=? ORDER BY target", id)
		return map[string]any{"release": release, "deployments": deploys}, e
	}})
	a.Agents.Bind("release.deploy.plan", agentapi.Binding{External: true, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		fp := agentapi.String(m, "_candidateFingerprint")
		v, e := candidates.Deploy(ctx, p, id, fp)
		if e != nil {
			return nil, e
		}
		// Capacity warnings in this exact candidate were included in the approved plan.
		page, e := a.Capacity.Ensure(ctx, v.ReleaseID, true, nil)
		if e != nil {
			return nil, e
		}
		fingerprints := []string{}
		for _, r := range page.Reports {
			if r.NeedsAcknowledgement {
				fingerprints = append(fingerprints, r.Fingerprint)
			}
		}
		if len(fingerprints) > 0 {
			_, e = a.Capacity.Acknowledge(ctx, p, v.ReleaseID, map[string]any{"operationId": m["operationId"], "fingerprints": fingerprints})
			if e != nil {
				return nil, e
			}
		}
		return v, nil
	}, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		fp, e := candidates.GetFingerprint(ctx, p, id)
		if e != nil {
			return nil, e
		}
		m["_candidateFingerprint"] = fp
		view, e := candidates.Get(ctx, p, id)
		if e != nil {
			return nil, e
		}
		artifact, e := candidates.Artifact(ctx, p, id)
		if e != nil {
			return nil, e
		}
		all, e := load(ctx)
		if e != nil {
			return nil, e
		}
		selected := []providers.Target{}
		for _, t := range all {
			for _, id := range view.Targets {
				if t.ID == id {
					selected = append(selected, t)
				}
			}
		}
		reports, e := capacity.CapacityReportsForFiles(artifact.Manifest.Files, selected, capacity.FileOptions{ArtifactSHA256: artifact.Manifest.SHA256})
		if e != nil {
			return nil, e
		}
		issues := []any{}
		for _, r := range reports {
			for _, issue := range r.Issues {
				issues = append(issues, issue.Message)
			}
		}
		m["_candidateSelections"] = view.Contents
		m["_candidateTargets"] = view.TargetDetails
		m["_capacityWarnings"] = issues
		m["_artifactDigest"] = view.ArtifactSHA256
		m["_reviewUrl"] = "/admin/ai?candidate=" + id
		return fp, nil
	}, Summary: func(m map[string]any) (string, []agentapi.Change) {
		return "把已构建的候选发布到选定目标", []agentapi.Change{{Label: "内容修订", Before: nil, After: m["_candidateSelections"]}, {Label: "发布目标", Before: nil, After: m["_candidateTargets"]}, {Label: "发布提醒", Before: nil, After: m["_capacityWarnings"]}, {Label: "候选文件摘要", Before: nil, After: m["_artifactDigest"]}}
	}})
	a.Agents.Bind("release.reconcile", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.agentReconcileRelease(ctx, p, agentapi.String(m, "id"))
	}})
	a.Agents.Bind("release.schedule.plan", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Operations.SchedulePublish(ctx, p, m["schedule"])
	}, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		schedule := agentapi.Object(m["schedule"])
		if _, e := a.agentTargets(ctx, p, schedule["targets"]); e != nil {
			return nil, e
		}
		id := agentapi.String(schedule, "contentId")
		if _, e := a.Security.Authorize(ctx, p, "content.publish", security.Resource{ContentID: id}); e != nil {
			return nil, e
		}
		r, e := a.Content.Row(ctx, id)
		if e != nil {
			return nil, e
		}
		if r.Int("revision") != agentNum(schedule, "revision") {
			return nil, apierr.New(409, "REVISION_CONFLICT", "草稿已改变")
		}
		targets, e := load(ctx)
		return map[string]any{"content": r, "targets": targets}, e
	}, Summary: func(m map[string]any) (string, []agentapi.Change) {
		return "在指定时间发布选定修订", []agentapi.Change{{Label: "定时发布", Before: nil, After: m["schedule"]}}
	}})
	for _, name := range []string{"release.withdraw.plan", "release.rollback.plan"} {
		a.Agents.Bind(name, agentapi.Binding{External: true, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
			targets, e := a.agentTargets(ctx, p, m["targets"])
			if e != nil {
				return nil, e
			}
			if _, e = a.Security.Authorize(ctx, p, "content.publish", security.Resource{}); e != nil {
				return nil, e
			}
			if e = a.Security.RequireStepUp(ctx, p); e != nil {
				return nil, e
			}
			if p.AgentOperation == "release.withdraw.plan" {
				return a.Publishing.AuthorizedWithdraw(ctx, p, agentapi.String(m, "id"), targets)
			}
			return a.Publishing.AuthorizedRollback(ctx, p, agentapi.String(m, "id"), targets, agentapi.String(m, "reason"))
		}, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
			if _, e := a.agentTargets(ctx, p, m["targets"]); e != nil {
				return nil, e
			}
			var v any
			var e error
			if p.AgentOperation == "release.withdraw.plan" {
				if _, e = a.Security.Authorize(ctx, p, "content.publish", security.Resource{ContentID: agentapi.String(m, "id")}); e != nil {
					return nil, e
				}
				v, e = a.Content.Row(ctx, agentapi.String(m, "id"))
			} else {
				v, e = a.agentReleaseScope(ctx, p, agentapi.String(m, "id"))
			}
			if e != nil {
				return nil, e
			}
			targets, e := load(ctx)
			latest, e2 := a.DB.One(ctx, "SELECT max(generation) generation FROM releases")
			if e != nil {
				return nil, e
			}
			return map[string]any{"object": v, "targets": targets, "latest": latest}, e2
		}, Summary: func(m map[string]any) (string, []agentapi.Change) {
			return "更新目标站点的公开内容", []agentapi.Change{{Label: "对象", Before: m["id"], After: m["reason"]}, {Label: "目标", Before: nil, After: m["targets"]}}
		}})
	}
}

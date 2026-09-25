package updater

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"math/rand/v2"
	"os"
	"time"
)

func defaultPolicy() Policy {
	return Policy{Revision: 1, Enabled: true, Channel: "stable", InstallMode: "manual", CheckIntervalHours: 24, MaxDownloadBytes: 8 << 30, MaxCacheBytes: 8 << 30}
}
func (e *Engine) Policy() Policy { p := defaultPolicy(); e.Store.Read("policy.json", &p); return p }
func (e *Engine) SetPolicy(a updateprotocol.Actor, raw json.RawMessage) (Policy, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var request struct {
		OperationID  string `json:"operationId"`
		BaseRevision int64  `json:"baseRevision"`
		Policy       Policy `json:"policy"`
	}
	if json.Unmarshal(raw, &request) != nil || request.Policy.InstallMode != "manual" || request.Policy.CheckIntervalHours < 1 || request.Policy.CheckIntervalHours > 168 || request.Policy.MaxDownloadBytes < 0 || request.Policy.MaxCacheBytes < 0 {
		return Policy{}, fault("PLAN_STALE")
	}
	if a.GrantID != "" {
		return Policy{}, fault("AUTH_STALE")
	}
	if _, err := uuid.Parse(request.OperationID); err != nil {
		return Policy{}, fault("PLAN_STALE")
	}
	var prior struct {
		Fingerprint string `json:"fingerprint"`
		Policy      Policy `json:"policy"`
	}
	key := "policy-operations/" + request.OperationID + ".json"
	fp := digest(raw)
	if err := e.Store.Read(key, &prior); err == nil {
		if prior.Fingerprint != fp {
			return Policy{}, fault("IDEMPOTENCY_CONFLICT")
		}
		return prior.Policy, nil
	} else if !os.IsNotExist(err) {
		return Policy{}, err
	}
	current := e.Policy()
	if request.BaseRevision != current.Revision {
		return current, fault("PLAN_STALE")
	}
	e.cacheMu.Lock()
	err := e.ensureCacheSpace(request.Policy.MaxCacheBytes, 0, nil)
	e.cacheMu.Unlock()
	if err != nil {
		return current, err
	}
	request.Policy.Revision = current.Revision + 1
	if err := e.Store.Put("policy.json", request.Policy); err != nil {
		return Policy{}, err
	}
	if err := e.Store.Put("policy-owner.json", a); err != nil {
		return Policy{}, err
	}
	prior.Fingerprint = fp
	prior.Policy = request.Policy
	return request.Policy, e.Store.Put(key, prior)
}
func (e *Engine) Scheduler(ctx context.Context) {
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			e.scheduledCheck(ctx)
		}
	}
}
func (e *Engine) scheduledCheck(ctx context.Context) {
	if e.pendingRecovery() {
		return
	}
	p := e.Policy()
	if !p.Enabled {
		return
	}
	var next time.Time
	if err := e.Store.Read("next-check.json", &next); err != nil {
		next = time.Now().Add(time.Duration(p.CheckIntervalHours)*time.Hour + time.Duration(rand.IntN(3601))*time.Second)
		e.Store.Put("next-check.json", next)
		return
	}
	if time.Now().Before(next) {
		return
	}
	e.mu.Lock()
	if e.active != "" || !e.Profile.Enabled {
		e.mu.Unlock()
		return
	}
	feed := e.Feed
	profile := e.Profile
	e.mu.Unlock()
	cat, err := feed.Check(ctx)
	if err != nil {
		e.Store.Put("next-check.json", time.Now().Add(time.Hour))
		return
	}
	e.mu.Lock()
	stillCurrent := e.Profile.Enabled && e.Profile.ID == profile.ID && e.Profile.Revision == profile.Revision
	e.mu.Unlock()
	if !stillCurrent {
		return
	}
	e.Store.Put("catalog.json", catalogProjection(cat.Releases))
	e.Store.Put("last-check.json", cat.ObservedAt)
	e.Store.Put("next-check.json", time.Now().Add(time.Duration(p.CheckIntervalHours)*time.Hour+time.Duration(rand.IntN(3601))*time.Second))
	if !p.AutoDownload {
		return
	}
	var actor updateprotocol.Actor
	if e.Store.Read("policy-owner.json", &actor) != nil {
		return
	}
	baseline, err := e.Runtime.Baseline(ctx)
	if err != nil || e.Runtime.Revalidate(ctx, actor, baseline) != nil {
		return
	}
	for _, release := range cat.Releases {
		if release.Kind != "system" || release.Channel != p.Channel || release.Revoked || !contains(release.FromVersions, baseline.Version) || releaseBytes(release, baseline.Platform) > p.MaxDownloadBytes {
			continue
		}
		e.mu.Lock()
		same := e.Profile.Enabled && e.Profile.ID == profile.ID && e.Profile.Revision == profile.Revision
		e.mu.Unlock()
		if !same {
			return
		}
		plan, err := e.PlanFor(ctx, actor, uuid.NewString(), release.ID, baseline.Generation)
		if err != nil || len(plan.Blockers) > 0 {
			continue
		}
		e.Download(ctx, uuid.NewString(), plan.PlanID, plan.Digest, actor)
		return
	}
}

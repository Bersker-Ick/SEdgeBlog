package updater

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"os"
	"path/filepath"
	"time"
)

type probeRecord struct {
	Profile updatefeed.SourceProfile `json:"profile"`
	Result  updatefeed.ProbeResult   `json:"result"`
	Actor   updateprotocol.Actor     `json:"actor"`
}

func (e *Engine) SourceList(a updateprotocol.Actor) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	profiles := map[string]updatefeed.SourceProfile{e.Profile.ID: e.Profile}
	entries, err := os.ReadDir(filepath.Join(e.Store.root, "sources"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		var p updatefeed.SourceProfile
		if err = e.Store.Read("sources/"+entry.Name(), &p); err != nil {
			return nil, err
		}
		profiles[p.ID] = p
	}
	out := []any{}
	for _, p := range profiles {
		if a.GrantID != "" && (a.UpdateScope == nil || !contains(a.UpdateScope.SourceIDs, p.ID)) {
			continue
		}
		out = append(out, p)
	}
	probes := []any{}
	entries, err = os.ReadDir(filepath.Join(e.Store.root, "probes"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		var record probeRecord
		if err = e.Store.Read("probes/"+entry.Name(), &record); err != nil {
			return nil, err
		}
		if record.Actor.ID != a.ID || record.Actor.GrantID != a.GrantID {
			continue
		}
		if _, ok := profiles[record.Profile.ID]; ok {
			probes = append(probes, probeProjection(record.Result))
		}
		if len(probes) >= 30 {
			break
		}
	}
	return map[string]any{"profiles": out, "activeRevision": e.Profile.Revision, "probes": probes}, nil
}
func (e *Engine) ProbeSource(ctx context.Context, a updateprotocol.Actor, raw json.RawMessage) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var input struct {
		OperationID   string                    `json:"operationId"`
		ProfileID     string                    `json:"profileId"`
		Revision      int64                     `json:"revision"`
		Candidate     *updatefeed.SourceProfile `json:"candidate"`
		MaxProbeBytes int64                     `json:"maxProbeBytes"`
	}
	if json.Unmarshal(raw, &input) != nil || input.MaxProbeBytes <= 0 {
		return nil, fault("PLAN_STALE")
	}
	if _, err := uuid.Parse(input.OperationID); err != nil {
		return nil, fault("PLAN_STALE")
	}
	if e.active != "" || len(e.downloads) > 0 {
		return nil, fault("UPDATE_BUSY")
	}
	profile := e.Profile
	if input.Candidate != nil {
		if a.GrantID != "" {
			return nil, fault("AUTH_STALE")
		}
		profile = *input.Candidate
	} else if input.ProfileID != "" && input.ProfileID != profile.ID {
		if err := e.Store.Read("sources/"+input.ProfileID+".json", &profile); err != nil {
			return nil, fault("PLAN_STALE")
		}
	}
	if input.Revision != 0 && profile.Revision != input.Revision {
		return nil, fault("PLAN_STALE")
	}
	if input.Candidate == nil && !profile.Enabled {
		return nil, fault("SOURCE_DISABLED")
	}
	if a.GrantID != "" && (a.UpdateScope == nil || !contains(a.UpdateScope.SourceIDs, profile.ID)) {
		return nil, fault("AUTH_STALE")
	}
	fingerprint := digest(raw)
	key := "probe-requests/" + input.OperationID + ".json"
	var existing struct {
		Fingerprint string                 `json:"fingerprint"`
		Actor       updateprotocol.Actor   `json:"actor"`
		Result      updatefeed.ProbeResult `json:"result"`
	}
	if err := e.Store.Read(key, &existing); err == nil {
		if existing.Fingerprint != fingerprint || !sameAuthority(existing.Actor, a) {
			return nil, fault("IDEMPOTENCY_CONFLICT")
		}
		return probeProjection(existing.Result), nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	f, ok := e.Feed.(*updatefeed.Service)
	if !ok {
		return nil, errors.New("source probe service unavailable")
	}
	candidate, err := f.WithProfile(profile)
	if err != nil {
		return nil, err
	}
	limit := input.MaxProbeBytes
	if profile.Policy.MaxProbeBytes > 0 && profile.Policy.MaxProbeBytes < limit {
		limit = profile.Policy.MaxProbeBytes
	}
	if limit > 64<<20 {
		limit = 64 << 20
	}
	if err = e.reserveProbe(a, profile.ID, limit); err != nil {
		return nil, err
	}
	started := time.Now()
	result, err := candidate.Probe(ctx, profile, limit)
	if err != nil {
		return nil, err
	}
	if err = e.Store.Put("probes/"+result.ProbeID+".json", probeRecord{profile, result, a}); err != nil {
		return nil, err
	}
	existing.Fingerprint = fingerprint
	existing.Actor = a
	existing.Result = result
	if err = e.Store.Put(key, existing); err != nil {
		return nil, err
	}
	out := probeProjection(result)
	out["elapsedMs"] = time.Since(started).Milliseconds()
	return out, nil
}
func (e *Engine) reserveProbe(a updateprotocol.Actor, source string, limit int64) error {
	if a.GrantID == "" {
		return nil
	}
	e.budgetMu.Lock()
	defer e.budgetMu.Unlock()
	if a.UpdateScope == nil || !contains(a.UpdateScope.SourceIDs, source) {
		return fault("AUTH_STALE")
	}
	var used struct {
		Download int64 `json:"download"`
		Probe    int64 `json:"probe"`
	}
	key := "budgets/" + digest([]byte(a.GrantID)) + ".json"
	if err := e.Store.Read(key, &used); err != nil && !os.IsNotExist(err) {
		return err
	}
	if limit <= 0 || limit > a.UpdateScope.MaxProbeBytes-used.Probe {
		return fault("AUTH_STALE")
	}
	used.Probe += limit
	return e.Store.Put(key, used)
}

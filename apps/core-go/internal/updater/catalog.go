package updater

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"os"
	"time"
)

type catalogDisk struct {
	Revision    int64                            `json:"revision"`
	Catalog     updatefeed.Catalog               `json:"catalog"`
	Digests     map[string]string                `json:"digests"`
	Descriptors map[string]updatefeed.Descriptor `json:"descriptors"`
}

// The caller holds Engine.mu so a source revision cannot change mid-refresh.
func (e *Engine) checkedCatalog(ctx context.Context, a updateprotocol.Actor) (updatefeed.Catalog, error) {
	return e.catalog(ctx, a, true)
}

func (e *Engine) freshCatalog(ctx context.Context, a updateprotocol.Actor) (updatefeed.Catalog, error) {
	return e.catalog(ctx, a, false)
}

func (e *Engine) catalog(ctx context.Context, a updateprotocol.Actor, useCache bool) (updatefeed.Catalog, error) {
	if !e.Profile.Enabled {
		return updatefeed.Catalog{}, fault("SOURCE_DISABLED")
	}
	if a.GrantID == "" {
		return e.Feed.Check(ctx)
	}
	if a.UpdateScope == nil || !contains(a.UpdateScope.SourceIDs, e.Profile.ID) {
		return updatefeed.Catalog{}, fault("AUTH_STALE")
	}
	var cached catalogDisk
	if useCache && e.Store.Read("trusted-catalog.json", &cached) == nil && cached.Revision == e.Profile.Revision && time.Since(cached.Catalog.ObservedAt) >= 0 && time.Since(cached.Catalog.ObservedAt) < time.Minute {
		for i := range cached.Catalog.Releases {
			r := &cached.Catalog.Releases[i]
			r.ManifestDigest = cached.Digests[r.ID]
			r.Descriptor = cached.Descriptors[r.ID]
		}
		return cached.Catalog, nil
	}
	var last time.Time
	key := "catalog-check-times/" + digest([]byte(a.GrantID)) + ".json"
	if useCache && e.Store.Read(key, &last) == nil && time.Since(last) < time.Minute {
		return updatefeed.Catalog{}, fault("UPDATE_BUSY")
	}
	limit := e.Profile.Policy.MaxProbeBytes
	if limit <= 0 || limit > 64<<20 {
		limit = 64 << 20
	}
	e.budgetMu.Lock()
	var used struct {
		Download int64 `json:"download"`
		Probe    int64 `json:"probe"`
	}
	readErr := e.Store.Read("budgets/"+digest([]byte(a.GrantID))+".json", &used)
	e.budgetMu.Unlock()
	if readErr != nil && !os.IsNotExist(readErr) {
		return updatefeed.Catalog{}, readErr
	}
	remaining := a.UpdateScope.MaxProbeBytes - used.Probe
	if remaining < limit {
		limit = remaining
	}
	if err := e.reserveProbe(a, e.Profile.ID, limit); err != nil {
		return updatefeed.Catalog{}, err
	}
	if err := e.Store.Put(key, time.Now()); err != nil {
		return updatefeed.Catalog{}, err
	}
	bounded, ok := e.Feed.(interface {
		CheckWithBudget(context.Context, int64) (updatefeed.Catalog, error)
	})
	if !ok {
		return updatefeed.Catalog{}, fault("AUTH_STALE")
	}
	cat, err := bounded.CheckWithBudget(ctx, limit)
	if err != nil {
		return cat, err
	}
	cached = catalogDisk{Revision: e.Profile.Revision, Catalog: cat, Digests: map[string]string{}, Descriptors: map[string]updatefeed.Descriptor{}}
	for _, r := range cat.Releases {
		cached.Digests[r.ID] = r.ManifestDigest
		cached.Descriptors[r.ID] = r.Descriptor
	}
	return cat, e.Store.Put("trusted-catalog.json", cached)
}
func (e *Engine) catalogSnapshot(ctx context.Context, a updateprotocol.Actor) (updatefeed.Catalog, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.checkedCatalog(ctx, a)
}

package httpapi

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/capacity"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/releaseworker"
)

func (a *App) providerTargets(ctx context.Context) ([]providers.Target, error) {
	if a.options.LoadTargets != nil {
		return a.options.LoadTargets(ctx)
	}
	return append([]providers.Target{}, a.options.ProviderTargets...), nil
}
func (a *App) registerReleaseWorker(dataDir string) {
	a.Capacity.Targets = a.providerTargets
	a.ReleaseWorker = &releaseworker.Service{CheckBundleScan: a.Assets.CheckBundleScan, DB: a.DB, Publishing: a.Publishing, Builder: a.Build, Uploads: a.Uploads, DataDir: dataDir, Targets: a.providerTargets,
		Capacity: func(ctx context.Context, id string, targets []providers.Target, owns func() bool) (bool, error) {
			page, e := a.Capacity.Ensure(ctx, id, false, owns)
			return page.Allowed, e
		},
		Preflight: func(ctx context.Context, bundle cryptox.OrderedObject, targets []providers.Target) error {
			reports, e := capacity.PreflightBundle(bundle, targets)
			if e != nil {
				return e
			}
			if len(reports) == 0 {
				return nil
			}
			if _, e = a.Capacity.StoreReports(ctx, content.Text(bundle, "releaseId"), targets, reports); e != nil {
				return e
			}
			return apierr.New(409, "DEPLOYMENT_CAPACITY_BLOCKED", "随站素材超过已知部署限制，请查看发布容量并转存对应素材")
		},
	}
}

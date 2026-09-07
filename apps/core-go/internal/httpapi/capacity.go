package httpapi

import (
	"context"
	"net/http"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/capacity"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (a *App) registerCapacity() {
	load := a.options.LoadTargets
	if load == nil {
		load = func(context.Context) ([]providers.Target, error) {
			return append([]providers.Target{}, a.options.ProviderTargets...), nil
		}
	}
	a.Capacity = &capacity.Service{DB: a.DB, Security: a.Security, Targets: load, ValidateGrant: a.Publishing.ValidateReleaseGrant}
	a.route("GET /api/admin/releases/{id}/capacity", true, func(r *http.Request) (response, error) {
		v, e := a.Capacity.Page(r.Context(), r.PathValue("id"), security.FromContext(r.Context()))
		return response{Data: v}, e
	})
	a.route("POST /api/admin/releases/{id}/capacity/acknowledge", true, func(r *http.Request) (response, error) {
		v, e := body(r)
		if e != nil {
			return response{}, e
		}
		page, e := a.Capacity.Acknowledge(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), v)
		return response{Data: page}, e
	})
}

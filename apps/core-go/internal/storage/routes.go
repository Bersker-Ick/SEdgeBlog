package storage

import (
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"net/http"
)

func (s *Service) RegisterRoutes(register func(string, bool, func(*http.Request) (any, int, error))) {
	register("GET /api/admin/storage-policies", true, func(r *http.Request) (any, int, error) {
		v, e := s.Page(r.Context(), security.FromContext(r.Context()))
		return v, 200, e
	})
	for _, route := range []struct {
		pattern, action string
		status          int
	}{{"POST /api/admin/storage-policies", "create", 201}, {"PATCH /api/admin/storage-policies/{id}", "patch", 200}, {"POST /api/admin/storage-policies/{id}/default", "default", 200}, {"POST /api/admin/storage-policies/{id}/probe", "probe", 200}} {
		register(route.pattern, true, func(r *http.Request) (any, int, error) {
			raw, e := readJSON(r)
			if e != nil {
				return nil, 0, e
			}
			p := security.FromContext(r.Context())
			if e = s.authorize(r.Context(), p, "storage.manage"); e != nil {
				return nil, 0, e
			}
			if e = s.Security.RequireStepUp(r.Context(), p); e != nil {
				return nil, 0, e
			}
			var out any
			switch route.action {
			case "create":
				out, e = s.Create(r.Context(), p, raw)
			case "patch":
				out, e = s.Patch(r.Context(), p, r.PathValue("id"), raw)
			case "default":
				out, e = s.Default(r.Context(), p, r.PathValue("id"), raw)
			case "probe":
				out, e = s.Probe(r.Context(), p, r.PathValue("id"), raw)
			}
			return out, route.status, e
		})
	}
}

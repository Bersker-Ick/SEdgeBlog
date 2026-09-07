package httpapi

import (
	"context"
	"net/http"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/writing"
)

func (a *App) registerWriting() {
	a.Writing = &writing.Service{DB: a.DB, Security: a.Security, Content: a.Content, Targets: func(context.Context) ([]string, error) { return a.options.Targets, nil }}
	a.route("POST /api/admin/writing/save", true, func(r *http.Request) (response, error) {
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, e := a.Writing.Save(r.Context(), security.FromContext(r.Context()), raw)
		return response{Data: data}, e
	})
	a.route("GET /api/admin/writing/operations/{id}", true, func(r *http.Request) (response, error) {
		data, e := a.Writing.Receipt(r.Context(), security.FromContext(r.Context()), r.PathValue("id"))
		return response{Data: data}, e
	})
	a.route("POST /api/admin/writing/batch", true, func(r *http.Request) (response, error) {
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, e := a.Writing.Batch(r.Context(), security.FromContext(r.Context()), raw)
		return response{Data: data}, e
	})
	a.route("GET /api/admin/writing/plugins", true, func(r *http.Request) (response, error) {
		plugins, e := a.Extensions.ListPlugins(r.Context())
		if e != nil {
			return response{}, e
		}
		result := []map[string]any{}
		for _, plugin := range plugins {
			result = append(result, map[string]any{"id": plugin.ID, "enabled": plugin.Enabled, "configured": plugin.Configured})
		}
		return response{Data: result}, nil
	})
	a.route("GET /api/admin/writing/settings", true, func(r *http.Request) (response, error) {
		settings, e := a.settings(r.Context())
		if e != nil {
			return response{}, e
		}
		m := contracts.Map(settings)
		out := map[string]any{"availableTargets": a.options.Targets}
		for _, k := range []string{"authors", "categoryDefinitions"} {
			if v, exists := m[k]; exists {
				out[k] = contracts.Plain(v)
			}
		}
		return response{Data: out}, nil
	})
	a.route("GET /api/admin/writing/templates", true, func(r *http.Request) (response, error) {
		data, e := a.Writing.ListTemplates(r.Context(), security.FromContext(r.Context()))
		return response{Data: data}, e
	})
	a.route("POST /api/admin/writing/templates", true, func(r *http.Request) (response, error) {
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, e := a.Writing.CreateTemplate(r.Context(), security.FromContext(r.Context()), raw)
		return response{Data: data, Status: 201}, e
	})
	a.route("PATCH /api/admin/writing/templates/{id}", true, func(r *http.Request) (response, error) {
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, e := a.Writing.UpdateTemplate(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), raw)
		return response{Data: data}, e
	})
	a.route("DELETE /api/admin/writing/templates/{id}", true, func(r *http.Request) (response, error) {
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, e := a.Writing.DeleteTemplate(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), raw)
		return response{Data: data}, e
	})
}

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (a *App) registerPreview() {
	a.route("GET /api/admin/preview-context", true, func(r *http.Request) (response, error) {
		settings, e := a.settings(r.Context())
		if e != nil {
			return response{}, e
		}
		manifest, e := a.previewMediaManifest(r.Context(), security.FromContext(r.Context()))
		if e != nil {
			return response{}, e
		}
		return response{Data: map[string]any{"siteUrl": content.Text(settings, "siteUrl"), "mediaManifest": manifest}}, nil
	})
	a.route("POST /api/admin/preview", true, func(r *http.Request) (response, error) {
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		input, e := contracts.ParseObject("PreviewInputSchema", raw)
		if e != nil {
			return response{}, e
		}
		if a.options.Executors == nil {
			return response{}, apierr.New(503, "EXECUTOR_UNAVAILABLE", "正文预览暂不可用，请检查渲染服务配置后重试")
		}
		settings, e := a.settings(r.Context())
		if e != nil {
			return response{}, e
		}
		siteURL := content.Text(settings, "siteUrl")
		directory, e := os.MkdirTemp(a.options.Executors.Root, "render-input-")
		if e != nil {
			return response{}, e
		}
		defer os.RemoveAll(directory)
		manifest, e := a.previewMediaManifest(r.Context(), security.FromContext(r.Context()))
		if e != nil {
			return response{}, e
		}
		values := map[string]any{}
		for _, field := range input {
			values[field.Name] = field.Value
		}
		values["siteUrl"] = siteURL
		values["mediaManifest"] = manifest
		payload, e := json.Marshal(values)
		if e != nil {
			return response{}, e
		}
		inputFile := filepath.Join(directory, "render.json")
		if e = os.WriteFile(inputFile, payload, 0600); e != nil {
			return response{}, e
		}
		blob := filepath.Join(directory, "input")
		if e = executor.CreateInput(blob, "render", map[string]string{"render.json": inputFile}); e != nil {
			return response{}, e
		}
		task, e := a.options.Executors.EnqueuePreview(r.Context(), blob)
		if e != nil {
			return response{}, e
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			_ = a.options.Executors.AbandonPreview(cleanup, task)
		}()
		output, e := a.options.Executors.Await(r.Context(), task)
		if e != nil {
			return response{}, e
		}
		if _, e = a.Security.Recheck(r.Context(), security.FromContext(r.Context())); e != nil {
			return response{}, e
		}
		bytes, e := os.ReadFile(output)
		if e != nil {
			return response{}, e
		}
		var result map[string]any
		if e = json.Unmarshal(bytes, &result); e != nil {
			return response{}, e
		}
		result["siteUrl"] = siteURL
		_ = a.options.Executors.Release(context.WithoutCancel(r.Context()), task)
		return response{Data: result}, nil
	})
}

// A browser receives its own or shared media only; the global publication
// manifest must never become an author-visible asset inventory.
func (a *App) previewMediaManifest(ctx context.Context, p *security.Principal) (map[string]any, error) {
	fresh, e := a.Security.Authorize(ctx, p, "media.read", security.Resource{})
	if e != nil {
		return nil, e
	}
	manifest, e := a.Assets.MediaManifest(ctx)
	if e != nil {
		return nil, e
	}
	if fresh.Role == "owner" || fresh.Role == "admin" {
		return manifest, nil
	}
	sources, e := a.DB.Query(ctx, "SELECT id FROM asset_sources WHERE account_id=? OR shared=1", fresh.AccountID)
	if e != nil {
		return nil, e
	}
	allowed := map[string]bool{}
	for _, s := range sources {
		allowed[s.String("id")] = true
	}
	for _, kind := range []string{"images", "attachments"} {
		filtered := []any{}
		for _, raw := range manifest[kind].([]any) {
			item := raw.(map[string]any)
			if allowed[item["sourceId"].(string)] {
				filtered = append(filtered, item)
			}
		}
		manifest[kind] = filtered
	}
	return manifest, nil
}

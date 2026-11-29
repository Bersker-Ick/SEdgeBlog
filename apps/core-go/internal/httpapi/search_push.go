package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/searchsubmit"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

// registerSearchPush wires the queue, the release hook and the admin routes.
// It must run after registerReleaseWorker so the hook lands on a live service.
func (a *App) registerSearchPush(dataDir string) {
	a.SearchPush = &searchsubmit.Service{DB: a.DB, DataDir: dataDir}
	if a.ReleaseWorker != nil {
		a.ReleaseWorker.AfterReleaseSucceeded = a.SearchPush.Enqueue
	}
	a.route("GET /api/admin/search-push", true, func(r *http.Request) (response, error) {
		settings, revision, e := a.SearchPush.LoadSettings(r.Context())
		if e != nil {
			return response{}, e
		}
		return response{Data: map[string]any{
			"settings":    settings,
			"revision":    revision,
			"credentials": a.SearchPush.CredentialStatus(),
			"limits": map[string]any{
				"maxUrls":       searchsubmit.MaxURLsPerRelease,
				"maxAttempts":   searchsubmit.MaxAttempts,
				"googleBatch":   5,
				"googleNote":    "Google Indexing API 只保证招聘与直播类页面，普通文章提交后不保证收录，配额约 200 条/天。",
				"credentialDir": "$SEDGE_ROOT/credentials/search",
			},
		}}, nil
	})
	a.route("PUT /api/admin/search-push", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		if _, e := a.Security.Authorize(r.Context(), p, "settings.manage", security.Resource{}); e != nil {
			return response{}, e
		}
		if e := a.Security.RequireStepUp(r.Context(), p); e != nil {
			return response{}, e
		}
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		input, e := parseSettingsInput(raw)
		if e != nil {
			return response{}, e
		}
		if e := input.Settings.Validate(); e != nil {
			return response{}, apierr.New(400, "INVALID_SETTINGS", e.Error())
		}
		settings, revision, e := a.SearchPush.SaveSettings(r.Context(), input.Settings, input.Revision)
		if errors.Is(e, searchsubmit.ErrRevisionConflict) {
			return response{}, apierr.New(409, "SEARCH_PUSH_CONFLICT", "推送设置已在别处修改，请刷新后重试")
		}
		if e != nil {
			return response{}, apierr.New(500, "SEARCH_PUSH_SAVE_FAILED", "保存推送设置失败，请稍后重试")
		}
		return response{Data: map[string]any{
			"settings":    settings,
			"revision":    revision,
			"credentials": a.SearchPush.CredentialStatus(),
		}}, nil
	})
	a.route("GET /api/admin/releases/{id}/search-push", true, func(r *http.Request) (response, error) {
		items, e := a.SearchPush.Detail(r.Context(), r.PathValue("id"))
		if e != nil {
			return response{}, e
		}
		return response{Data: items}, nil
	})
	a.route("POST /api/admin/releases/{id}/search-push/retry", true, func(r *http.Request) (response, error) {
		engine := ""
		if raw, e := body(r); e == nil {
			if values, ok := raw.(map[string]any); ok {
				if value, ok := values["engine"].(string); ok {
					engine = strings.TrimSpace(value)
				}
			}
		}
		if e := a.SearchPush.Retry(r.Context(), r.PathValue("id"), engine); e != nil {
			if errors.Is(e, searchsubmit.ErrRetryUnavailable) {
				return response{}, apierr.New(409, "SEARCH_PUSH_RETRY", e.Error())
			}
			return response{}, apierr.New(500, "SEARCH_PUSH_RETRY_FAILED", "重新入队失败，请稍后重试")
		}
		items, e := a.SearchPush.Detail(r.Context(), r.PathValue("id"))
		if e != nil {
			return response{}, e
		}
		return response{Data: items}, nil
	})
}

type settingsInput struct {
	Settings searchsubmit.Settings `json:"settings"`
	Revision int64                 `json:"revision"`
}

// parseSettingsInput keeps the wire format in one place: the admin UI sends
// {settings, revision} and a field rename here would silently drop a channel.
func parseSettingsInput(raw any) (settingsInput, error) {
	var input settingsInput
	encoded, err := json.Marshal(raw)
	if err != nil {
		return input, apierr.New(400, "INVALID_SETTINGS", "推送设置格式无效")
	}
	if err = json.Unmarshal(encoded, &input); err != nil {
		return input, apierr.New(400, "INVALID_SETTINGS", "推送设置格式无效")
	}
	return input, nil
}

// searchPushWorker adapts the queue to the shared scheduler class signature.
func (a *App) searchPushWorker(ctx context.Context, owner string, owns func() bool) (bool, error) {
	if a.SearchPush == nil {
		return false, nil
	}
	if worked, err := a.SearchPush.RunOne(ctx, owner, owns); worked || err != nil {
		return worked, err
	}
	return a.SearchPush.Reconcile(ctx)
}

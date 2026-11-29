package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
)

type themeUpdateFetcher interface {
	FetchTheme(context.Context, updateprotocol.Actor, any) (io.ReadCloser, string, string, error)
}

func (a *App) installThemeUpdate(r *http.Request) (response, error) {
	p := security.FromContext(r.Context())
	if e := a.themeGuard(r.Context(), p); e != nil {
		return response{}, e
	}
	raw, e := body(r)
	if e != nil {
		return response{}, e
	}
	m, e := contracts.ParseObject("UpdateExecuteInputSchema", raw)
	if e != nil {
		return response{}, e
	}
	b, _ := json.Marshal(contracts.Plain(m))
	var payload map[string]any
	_ = json.Unmarshal(b, &payload)
	v, e := a.runThemeUpdate(r.Context(), p, payload)
	return response{Data: v, Status: 202}, e
}
func (a *App) runThemeUpdate(ctx context.Context, p *security.Principal, m map[string]any) (out any, retErr error) {
	a.themeUpdateMu.Lock()
	defer a.themeUpdateMu.Unlock()
	if e := a.themeGuard(ctx, p); e != nil {
		return nil, e
	}
	if p.AgentGrantID == "" {
		if e := a.Security.RequireStepUp(ctx, p); e != nil {
			return nil, e
		}
	}
	fetcher, ok := a.options.Updates.Caller.(themeUpdateFetcher)
	if !ok {
		return nil, apierr.New(409, "UPDATE_NOT_MANAGED", "请先在服务器启用受管更新")
	}
	id := agentapi.String(m, "operationId")
	fp := agentapi.Hash(m)
	row, e := a.DB.One(ctx, "SELECT * FROM theme_update_operations WHERE operation_id=?", id)
	if e != nil {
		return nil, e
	}
	if row != nil {
		if row.String("actor_id") != p.AccountID || row.String("request_hash") != fp {
			return nil, apierr.New(409, "IDEMPOTENCY_CONFLICT", "此操作编号已用于其他请求")
		}
		if row.String("state") == "succeeded" {
			var v any
			_ = json.Unmarshal([]byte(row.String("result_json")), &v)
			return v, nil
		}
	} else {
		if _, e = a.DB.Exec(ctx, "INSERT INTO theme_update_operations VALUES(?,?,?,'running',NULL,NULL,?,?)", id, p.AccountID, fp, database.Now(), database.Now()); e != nil {
			return nil, e
		}
	}
	defer func() {
		if retErr == nil {
			return
		}
		code := "THEME_INSTALL_FAILED"
		var typed *apierr.Error
		if errors.As(retErr, &typed) {
			code = typed.Code
		}
		failed := map[string]any{"operationId": id, "kind": "theme", "phase": "failed", "sequence": 1, "updatedAt": database.Now(), "errorCode": code, "recoveryActions": []string{}, "checks": []any{}}
		encoded, _ := json.Marshal(failed)
		a.DB.Exec(ctx, "UPDATE theme_update_operations SET state='failed',error_code=?,result_json=?,updated_at=? WHERE operation_id=? AND state<>'succeeded'", code, string(encoded), database.Now(), id)
	}()
	plan, e := a.DB.One(ctx, "SELECT * FROM theme_update_plans WHERE plan_id=? AND digest=? AND actor_id=?", m["planId"], m["digest"], p.AccountID)
	if e != nil {
		return nil, e
	}
	if plan == nil {
		return nil, apierr.New(409, "PLAN_STALE", "请重新准备主题安装计划")
	}
	source := map[string]any{"sourcePackageDigest": plan.String("source_package_digest"), "sourceConfigRevision": plan.Int("source_config_revision"), "themeId": plan.String("theme_id")}
	if e = a.validateThemeUpdateSource(ctx, source); e != nil {
		return nil, e
	}
	actor, e := a.updateDelegation(ctx, p)
	if e != nil {
		return nil, e
	}
	actor.AgentOperationID = id
	stream, archiveDigest, packageDigest, e := fetcher.FetchTheme(ctx, actor, m)
	if e != nil {
		return nil, e
	}
	defer stream.Close()
	if _, e = contracts.Parse("ThemeDigestSchema", packageDigest); e != nil {
		return nil, e
	}
	if e = os.MkdirAll(a.Themes.Root, 0700); e != nil {
		return nil, e
	}
	f, e := os.CreateTemp(a.Themes.Root, ".online-update-*.zip")
	if e != nil {
		return nil, e
	}
	defer os.Remove(f.Name())
	hash := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, hash), io.LimitReader(stream, (24<<20)+1))
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return nil, e
	}
	if ce != nil {
		return nil, ce
	}
	if n > 24<<20 || hex.EncodeToString(hash.Sum(nil)) != archiveDigest {
		return nil, apierr.New(409, "TRUST_INVALID", "主题下载校验未通过")
	}
	installed, e := a.Themes.InstallExpected(ctx, f.Name(), p.Username, packageDigest, func(ctx context.Context) error { return a.themeGuard(ctx, p) })
	if e != nil {
		return nil, e
	}
	result := map[string]any{"operationId": id, "kind": "theme", "phase": "succeeded", "sequence": 1, "createdAt": database.Now(), "updatedAt": database.Now(), "checks": []any{}, "recoveryActions": []string{}, "result": installed}
	e = a.DB.Tx(ctx, func(ctx context.Context) error {
		if e := a.themeGuard(ctx, p); e != nil {
			return e
		}
		if e := a.validateThemeUpdateSource(ctx, source); e != nil {
			return e
		}
		if packageDigest != plan.String("source_package_digest") {
			configuration, e := a.Themes.CopyConfigRevision(ctx, packageDigest, plan.String("source_package_digest"), plan.Int("source_config_revision"), 1)
			if e != nil {
				return e
			}
			result["configuration"] = configuration
			result["result"] = configuration["theme"]
		}
		if _, e := a.DB.Exec(ctx, "INSERT OR IGNORE INTO theme_package_origins VALUES(?,?,?,?,?)", packageDigest, plan.String("release_id"), archiveDigest, plan.Int("source_revision"), database.Now()); e != nil {
			return e
		}
		encoded, e := json.Marshal(result)
		if e != nil {
			return e
		}
		_, e = a.DB.Exec(ctx, "UPDATE theme_update_operations SET state='succeeded',result_json=?,updated_at=? WHERE operation_id=?", string(encoded), database.Now(), id)
		return e
	})
	return result, e
}

func (a *App) validateThemeUpdateSource(ctx context.Context, m map[string]any) error {
	row, e := a.DB.One(ctx, "SELECT manifest FROM themes WHERE package_digest=? AND enabled=1", m["sourcePackageDigest"])
	if e != nil {
		return e
	}
	if row == nil {
		return apierr.New(409, "PLAN_STALE", "请重新选择已安装主题")
	}
	var manifest map[string]any
	if e = json.Unmarshal([]byte(row.String("manifest")), &manifest); e != nil {
		return e
	}
	config, e := a.DB.One(ctx, "SELECT revision FROM theme_configs WHERE package_digest=? ORDER BY revision DESC LIMIT 1", m["sourcePackageDigest"])
	if e != nil {
		return e
	}
	if config == nil || config.Int("revision") != agentInt(m, "sourceConfigRevision") || manifest["id"] != m["themeId"] {
		return apierr.New(409, "PLAN_STALE", "主题或配置已改变，请重新准备安装计划")
	}
	return nil
}

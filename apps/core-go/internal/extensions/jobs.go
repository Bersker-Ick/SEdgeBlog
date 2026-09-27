package extensions

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"strconv"
)

type Identity struct {
	Actor   *security.Principal
	Service string
}

func (s *Service) ready(ctx context.Context) (bool, error) {
	r, e := s.DB.One(ctx, "SELECT restore_locked FROM security_state WHERE id=1")
	if e != nil {
		return false, e
	}
	a, e := s.DB.One(ctx, "SELECT maintenance FROM authorization_state WHERE id=1")
	return !r.Bool("restore_locked") && !a.Bool("maintenance"), e
}
func (s *Service) bind(ctx context.Context, id string, identity Identity, contentID string) error {
	return s.BindTask(ctx, "extension", id, identity, "settings.manage", contentID)
}

// BindTask and ValidateTask share the original task_authorizations contract
// with the operations backup worker; neither creates a parallel identity store.
func (s *Service) BindTask(ctx context.Context, kind, id string, identity Identity, capability, contentID string) error {
	if kind != "extension" && kind != "backup" {
		return apierr.New(400, "TASK_KIND", "不支持的任务类型")
	}
	if e := s.ensureTaskAuthorization(ctx); e != nil {
		return e
	}
	var v map[string]any
	if identity.Actor != nil {
		p, e := s.Security.Authorize(ctx, identity.Actor, capability, security.Resource{ContentID: contentID})
		if e != nil {
			return e
		}
		if e = s.Security.BindAgentJob(ctx, p, kind, id); e != nil {
			return e
		}
		v = map[string]any{"accountId": p.AccountID, "username": p.Username, "role": p.Role, "securityVersion": p.SecurityVersion, "permissionsVersion": p.PermissionsVersion}
	} else {
		switch identity.Service {
		case "feed-scheduler", "publication-mail", "subscription-mail", "backup-scheduler":
			v = map[string]any{"service": identity.Service}
		default:
			return apierr.New(403, "TASK_ACTOR_REQUIRED", "请重新创建任务并确认操作账号")
		}
	}
	var cid any
	if contentID != "" {
		cid = contentID
	}
	_, e := s.DB.Exec(ctx, "INSERT OR REPLACE INTO task_authorizations VALUES(?,?,?,?,?)", kind, id, encode(v), capability, cid)
	return e
}
func (s *Service) validate(ctx context.Context, id, service string) (*security.Principal, error) {
	return s.ValidateTask(ctx, "extension", id, service)
}
func (s *Service) BackgroundReady(ctx context.Context) (bool, error) { return s.ready(ctx) }
func (s *Service) ValidateTask(ctx context.Context, kind, id, service string) (*security.Principal, error) {
	if e := s.ensureTaskAuthorization(ctx); e != nil {
		return nil, e
	}
	ready, e := s.ready(ctx)
	if e != nil {
		return nil, e
	}
	if !ready {
		return nil, apierr.New(409, "TASK_RECONFIRM", "恢复后请先完成站点安全检查")
	}
	r, e := s.DB.One(ctx, "SELECT * FROM task_authorizations WHERE kind=? AND task_id=?", kind, id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(409, "TASK_RECONFIRM", "旧任务缺少操作账号，请重新创建或确认任务")
	}
	v := decode(r.String("identity"))
	if value, ok := v["service"]; ok {
		if value != service {
			return nil, apierr.New(409, "TASK_RECONFIRM", "后台任务身份与操作不匹配")
		}
		return s.Security.RecheckAgentJob(ctx, nil, kind, id)
	}
	p := &security.Principal{AccountID: str(v, "accountId"), Username: str(v, "username"), Role: str(v, "role"), SecurityVersion: number(v["securityVersion"]), PermissionsVersion: number(v["permissionsVersion"])}
	p, e = s.Security.RecheckAgentJob(ctx, p, kind, id)
	if e != nil {
		return nil, e
	}
	return s.Security.Authorize(ctx, p, r.String("capability"), security.Resource{ContentID: r.String("content_id")})
}
func (s *Service) ensureTaskAuthorization(ctx context.Context) error {
	// Validation is a read operation once the legacy lazy-created table exists.
	// Reissuing DDL here would also reacquire the core writer from ownership
	// callbacks running inside a final commit transaction.
	r, e := s.DB.One(ctx, "SELECT 1 FROM sqlite_master WHERE type='table' AND name='task_authorizations'")
	if e != nil || r != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "CREATE TABLE IF NOT EXISTS task_authorizations(kind TEXT NOT NULL,task_id TEXT NOT NULL,identity TEXT NOT NULL,capability TEXT NOT NULL,content_id TEXT,PRIMARY KEY(kind,task_id))")
	return e
}
func serviceFor(kind string) string {
	switch kind {
	case "feed.refresh":
		return "feed-scheduler"
	case "mail.notify":
		return "publication-mail"
	case "mail.confirm", "mail.manage":
		return "subscription-mail"
	}
	return ""
}
func (s *Service) Enqueue(ctx context.Context, plugin, kind, key string, payload any, contentID string, identity Identity) (map[string]string, error) {
	var result map[string]string
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		existing, e := s.DB.One(ctx, "SELECT id FROM extension_jobs WHERE idempotency_key=?", key)
		if e != nil {
			return e
		}
		if existing != nil {
			if _, e = s.validate(ctx, existing.String("id"), identity.Service); e != nil {
				return e
			}
			result = map[string]string{"jobId": existing.String("id")}
			return nil
		}
		id, e := database.NewID()
		if e != nil {
			return e
		}
		var cid any
		if contentID != "" {
			cid = contentID
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO extension_jobs(id,plugin_id,kind,idempotency_key,payload,created_at,content_id) VALUES(?,?,?,?,?,?,?)", id, plugin, kind, key, encode(payload), database.Now(), cid); e != nil {
			return e
		}
		if identity.Actor == nil && identity.Service == "" && plugin == "mail" {
			identity.Service = serviceFor(kind)
		}
		if e = s.bind(ctx, id, identity, contentID); e != nil {
			return e
		}
		result = map[string]string{"jobId": id}
		return nil
	})
	return result, e
}
func (s *Service) ListJobs(ctx context.Context) ([]database.Row, error) {
	return s.DB.Query(ctx, "SELECT id,plugin_id pluginId,kind,state,attempts,created_at createdAt,error,content_id contentId FROM extension_jobs ORDER BY created_at DESC,id DESC LIMIT 200")
}
func (s *Service) JobDetail(ctx context.Context, id string) (database.Row, error) {
	r, e := s.DB.One(ctx, "SELECT id,plugin_id pluginId,kind,state,attempts,created_at createdAt,error,content_id contentId,result FROM extension_jobs WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(404, "JOB_NOT_FOUND", "任务不存在")
	}
	if r.String("pluginId") == "ai" && r.String("result") != "" {
		r["result"] = decode(r.String("result"))
	} else {
		r["result"] = nil
	}
	return r, nil
}
func (s *Service) Retry(ctx context.Context, id string, actor *security.Principal) (map[string]string, error) {
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		r, e := s.DB.One(ctx, "SELECT * FROM extension_jobs WHERE id=?", id)
		if e != nil {
			return e
		}
		if r == nil {
			return apierr.New(404, "JOB_NOT_FOUND", "任务不存在")
		}
		if _, e = s.Require(ctx, r.String("plugin_id"), true); e != nil {
			return e
		}
		if r.String("state") != "failed" || r.Int("attempts") >= 3 {
			message := "此任务不能重试，请重新创建任务"
			if r.String("state") == "unknown" {
				message = "发送结果未知，不能重复发送；请先核对收件端"
			}
			return apierr.New(409, "JOB_NOT_RETRYABLE", message)
		}
		if actor != nil {
			if e = s.bind(ctx, id, Identity{Actor: actor}, r.String("content_id")); e != nil {
				return e
			}
		} else {
			if _, e = s.validate(ctx, id, serviceFor(r.String("kind"))); e != nil {
				return e
			}
		}
		if _, e = s.DB.Exec(ctx, "UPDATE extension_jobs SET state='queued',error=NULL,next_attempt=0 WHERE id=? AND state='failed' AND attempts<3", id); e != nil {
			return e
		}
		return s.audit(ctx, "extension.retry", id)
	})
	return map[string]string{"jobId": id}, e
}
func (s *Service) QueueFeed(ctx context.Context, id string, identity Identity) (map[string]string, error) {
	if identity.Actor == nil && identity.Service == "" {
		identity.Service = "feed-scheduler"
	}
	var result map[string]string
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Require(ctx, "feeds", false); e != nil {
			return e
		}
		source, e := s.Feed(ctx, id)
		if e != nil {
			return e
		}
		if source["enabled"] != true {
			return apierr.New(409, "FEED_DISABLED", "请先启用订阅源")
		}
		if identity.Actor != nil {
			if _, e = s.Security.Authorize(ctx, identity.Actor, "settings.manage", security.Resource{}); e != nil {
				return e
			}
		}
		active, e := s.DB.One(ctx, "SELECT id FROM extension_jobs WHERE kind='feed.refresh' AND json_extract(payload,'$.sourceId')=? AND state IN ('queued','running')", id)
		if e != nil {
			return e
		}
		if active != nil {
			if _, e = s.validate(ctx, active.String("id"), "feed-scheduler"); e == nil {
				result = map[string]string{"jobId": active.String("id")}
				return nil
			}
			if _, e = s.DB.Exec(ctx, "UPDATE extension_jobs SET state='failed',error='操作账号已失效，请重新创建任务',lease_owner=NULL,lease_until=NULL WHERE id=?", active.String("id")); e != nil {
				return e
			}
		}
		unique, e := database.NewID()
		if e != nil {
			return e
		}
		result, e = s.Enqueue(ctx, "feeds", "feed.refresh", "feed:"+id+":"+unique, map[string]any{"sourceId": id, "revision": source.Int("revision")}, "", identity)
		return e
	})
	return result, e
}
func (s *Service) QueueSummary(ctx context.Context, id string, revision int64, actor *security.Principal) (map[string]string, error) {
	if actor == nil {
		return nil, apierr.New(403, "TASK_ACTOR_REQUIRED", "请重新确认生成摘要的操作账号")
	}
	var result map[string]string
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		plugin, e := s.Require(ctx, "ai", true)
		if e != nil {
			return e
		}
		if e = secureAI(str(plugin.Settings, "endpoint")); e != nil {
			return e
		}
		row, e := s.Content.Row(ctx, id)
		if e != nil {
			return e
		}
		if row.Bool("withdrawn") {
			return apierr.New(409, "WITHDRAWN", "撤回内容不能生成摘要")
		}
		raw, e := s.Content.Revision(ctx, id, revision)
		if e != nil {
			return e
		}
		c := decode(string(raw))
		if str(c, "kind") != "post" {
			return apierr.New(400, "AI_POST_ONLY", "请为文章生成摘要")
		}
		result, e = s.Enqueue(ctx, "ai", "ai.summarize", "ai:"+id+":"+fmtInt(revision)+":"+fmtInt(plugin.Revision), map[string]any{"revision": revision, "content": c, "endpoint": plugin.Settings["endpoint"], "model": plugin.Settings["model"]}, id, Identity{Actor: actor})
		return e
	})
	return result, e
}

func fmtInt(n int64) string { return strconv.FormatInt(n, 10) }

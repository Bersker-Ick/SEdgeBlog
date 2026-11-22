package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Service struct {
	DB       *database.Store
	Security *security.Service
	Content  *content.Service
	Options  Options
	SendMail func(context.Context, Message) error
}

func (s *Service) Send(ctx context.Context, m Message) error {
	if m.From == "" {
		m.From = s.Options.From
	}
	if s.SendMail != nil {
		return s.SendMail(ctx, m)
	}
	return SendSMTP(ctx, s.Options, m)
}
func (s *Service) Settings(ctx context.Context) (map[string]any, error) {
	r, e := s.DB.One(ctx, "SELECT value FROM moderation_settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	var v any
	if e = json.Unmarshal([]byte(r.String("value")), &v); e != nil {
		return nil, e
	}
	p, e := contracts.Parse("ModerationSettingsSchema", v)
	if e != nil {
		return nil, e
	}
	return contracts.Plain(p).(map[string]any), nil
}
func (s *Service) QueueReply(ctx context.Context, reply, parent string) error {
	cfg, e := s.Settings(ctx)
	if e != nil {
		return e
	}
	if cfg["replyNotifications"] != true {
		return nil
	}
	p, e := s.DB.One(ctx, "SELECT notify FROM comment_preferences WHERE comment_id=?", parent)
	if e != nil || !p.Bool("notify") {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO reply_notifications VALUES(?,'queued',?,?,NULL)", reply, database.Now(), database.Now())
	return e
}
func (s *Service) ResetAfterRestore(ctx context.Context) error {
	_, e := s.DB.Exec(ctx, "UPDATE reply_notifications SET state='cancelled',error='备份恢复后已取消旧通知',updated_at=? WHERE state IN ('queued','sending','failed','unknown')", database.Now())
	return e
}

// finishTarget 是写完发送结果的目标队列。用枚举而不是表名/键名形参，
// 使 finish 内只出现固定 SQL 文本，不留任意标识符通道。
type finishTarget int

const (
	finishSecurityMail finishTarget = iota
	finishReplyNotification
)

func (s *Service) finish(ctx context.Context, target finishTarget, id string, sendErr error) error {
	state := "sent"
	var message any
	if sendErr != nil {
		state = "unknown"
		message = "发送结果未知，请核对收件端"
		var m *MailSendError
		if errors.As(sendErr, &m) && !m.Uncertain {
			state = "failed"
			message = m.Error()
		}
	}
	switch target {
	case finishSecurityMail:
		// 安全邮件正文含临时口令，发送结束后立即清空。
		_, e := s.DB.Exec(ctx, "UPDATE security_mail_jobs SET state=?,updated_at=?,error=?,body='' WHERE id=? AND state='sending'", state, database.Now(), message, id)
		return e
	case finishReplyNotification:
		_, e := s.DB.Exec(ctx, "UPDATE reply_notifications SET state=?,updated_at=?,error=? WHERE reply_id=? AND state='sending'", state, database.Now(), message, id)
		return e
	}
	return errors.New("unknown notification finish target")
}
func (s *Service) RunSecurity(ctx context.Context, owns func() bool) (bool, error) {
	if owns == nil {
		owns = func() bool { return true }
	}
	if !owns() {
		return false, nil
	}
	var job database.Row
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{"UPDATE security_mail_jobs SET state='cancelled',body='',updated_at=? WHERE state='queued' AND event_id IN (SELECT id FROM auth_challenges WHERE expires_at<=? OR consumed_at IS NOT NULL)", []any{database.Now(), database.Now()}},
			{"DELETE FROM auth_challenges WHERE expires_at<?", []any{time.Now().UTC().Add(-24 * time.Hour).Format("2006-01-02T15:04:05.000Z")}},
			{"UPDATE security_mail_jobs SET state='unknown',body='',updated_at=?,error='发送结果未知，请核对收件端' WHERE state='sending' AND updated_at<?", []any{database.Now(), time.Now().UTC().Add(-2 * time.Minute).Format("2006-01-02T15:04:05.000Z")}},
		} {
			if _, e := s.DB.Exec(ctx, q.sql, q.args...); e != nil {
				return e
			}
		}
		var e error
		job, e = s.DB.One(ctx, "SELECT * FROM security_mail_jobs WHERE state='queued' ORDER BY created_at LIMIT 1")
		if e != nil || job == nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE security_mail_jobs SET state='sending',updated_at=? WHERE id=? AND state='queued'", database.Now(), job.String("id"))
		return e
	})
	if e != nil || job == nil {
		return false, e
	}
	sendErr := s.Send(ctx, Message{To: job.String("recipient"), Subject: job.String("subject"), Text: job.String("body"), MessageID: "<security-" + job.String("event_id") + "@sedgeblog.local>"})
	if !owns() {
		return true, nil
	}
	return true, s.finish(ctx, finishSecurityMail, job.String("id"), sendErr)
}
func (s *Service) RunReply(ctx context.Context, owns func() bool) (bool, error) {
	if owns == nil {
		owns = func() bool { return true }
	}
	if !owns() {
		return false, nil
	}
	var job, row database.Row
	var subject map[string]any
	cancelled := false
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.DB.Exec(ctx, "UPDATE reply_notifications SET state='unknown',error='发送中断，请核对收件结果',updated_at=? WHERE state='sending'", database.Now()); e != nil {
			return e
		}
		cfg, e := s.Settings(ctx)
		if e != nil || cfg["replyNotifications"] != true {
			return e
		}
		job, e = s.DB.One(ctx, "SELECT reply_id FROM reply_notifications WHERE state='queued' ORDER BY created_at LIMIT 1")
		if e != nil || job == nil {
			return e
		}
		row, e = s.DB.One(ctx, "SELECT c.body,c.subject_id,c.status,p.status parent_status,p.email,p.id parent_id FROM comments c JOIN comments p ON p.id=c.parent_id WHERE c.id=?", job.String("reply_id"))
		if e != nil {
			return e
		}
		pref, e := s.DB.One(ctx, "SELECT notify FROM comment_preferences WHERE comment_id=?", row.String("parent_id"))
		if e != nil {
			return e
		}
		if row != nil && s.Content != nil {
			subject, _ = s.Content.PublicSubject(ctx, row.String("subject_id"))
		}
		state := "sending"
		if row == nil || row.String("status") != "approved" || row.String("parent_status") != "approved" || subject == nil || !pref.Bool("notify") {
			state = "cancelled"
			cancelled = true
		}
		_, e = s.DB.Exec(ctx, "UPDATE reply_notifications SET state=?,updated_at=?,error=NULL WHERE reply_id=? AND state='queued'", state, database.Now(), job.String("reply_id"))
		return e
	})
	if e != nil || job == nil {
		return false, e
	}
	if cancelled {
		return true, nil
	}
	settings, e := s.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return true, e
	}
	var cfg map[string]any
	if e = json.Unmarshal([]byte(settings.String("value")), &cfg); e != nil {
		return true, e
	}
	title, _ := cfg["title"].(string)
	site, _ := cfg["siteUrl"].(string)
	path, _ := subject["path"].(string)
	base, _ := url.Parse(site)
	ref, _ := url.Parse(path)
	link := path
	if base != nil && ref != nil {
		link = base.ResolveReference(ref).String()
	}
	sendErr := s.Send(ctx, Message{To: row.String("email"), Subject: title + "：你的留言有新回复", Text: row.String("body") + "\n\n查看回复：" + link + "#comments-" + row.String("subject_id") + "\n\n你在留言时选择了回复通知。本邮件仅通知这条留言的博主回复。", MessageID: "<reply-" + job.String("reply_id") + "@sedgeblog.local>"})
	if !owns() {
		return true, nil
	}
	return true, s.finish(ctx, finishReplyNotification, job.String("reply_id"), sendErr)
}
func (s *Service) RegisterRoutes(register func(string, bool, func(*http.Request) (any, int, error))) {
	register("GET /api/admin/moderation", true, func(r *http.Request) (any, int, error) {
		cfg, e := s.Settings(r.Context())
		if e != nil {
			return nil, 0, e
		}
		rows, e := s.DB.Query(r.Context(), "SELECT reply_id as replyId,state,created_at as createdAt,updated_at as updatedAt,error FROM reply_notifications ORDER BY created_at DESC LIMIT 100")
		return map[string]any{"settings": cfg, "mailConfigured": s.Options.Host != "" && s.Options.From != "", "notifications": rows}, 200, e
	})
	register("PUT /api/admin/moderation", true, func(r *http.Request) (any, int, error) {
		raw, e := io.ReadAll(io.LimitReader(r.Body, 1024*1024))
		if e != nil {
			return nil, 0, e
		}
		v, e := contracts.DecodeJSON(raw)
		if e != nil {
			return nil, 0, e
		}
		p, e := contracts.Parse("ModerationSettingsSchema", v)
		if e != nil {
			return nil, 0, e
		}
		v = contracts.Plain(p)
		data, e := json.Marshal(v)
		if e != nil {
			return nil, 0, e
		}
		e = s.DB.Tx(r.Context(), func(ctx context.Context) error {
			if _, e := s.Security.Authorize(ctx, security.FromContext(r.Context()), "comments.manage", security.Resource{}); e != nil {
				return e
			}
			if _, e := s.DB.Exec(ctx, "UPDATE moderation_settings SET value=? WHERE id=1", string(data)); e != nil {
				return e
			}
			auditID, e := database.NewID()
			if e != nil {
				return e
			}
			_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?, 'moderation.settings',NULL,?)", auditID, database.Now())
			return e
		})
		return v, 200, e
	})
	register("POST /api/admin/moderation/notifications/{id}/retry", true, func(r *http.Request) (any, int, error) {
		e := s.DB.Tx(r.Context(), func(ctx context.Context) error {
			if _, e := s.Security.Authorize(ctx, security.FromContext(r.Context()), "comments.manage", security.Resource{}); e != nil {
				return e
			}
			result, e := s.DB.Exec(ctx, "UPDATE reply_notifications SET state='queued',error=NULL,updated_at=? WHERE reply_id=? AND state='failed'", database.Now(), r.PathValue("id"))
			if e != nil {
				return e
			}
			n, e := result.RowsAffected()
			if e == nil && n == 0 {
				return apierr.New(409, "NOT_RETRYABLE", "仅明确未发送的通知可以重试；结果未知时请先核对")
			}
			return e
		})
		return map[string]bool{"queued": true}, 200, e
	})
	register("DELETE /api/admin/moderation/notifications/{id}", true, func(r *http.Request) (any, int, error) {
		e := s.DB.Tx(r.Context(), func(ctx context.Context) error {
			if _, e := s.Security.Authorize(ctx, security.FromContext(r.Context()), "comments.manage", security.Resource{}); e != nil {
				return e
			}
			_, e := s.DB.Exec(ctx, "UPDATE reply_notifications SET state='cancelled',updated_at=? WHERE reply_id=? AND state IN ('failed','unknown','queued')", database.Now(), r.PathValue("id"))
			return e
		})
		return map[string]bool{"cancelled": true}, 200, e
	})
}

package operations

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func scheduleView(r database.Row) (Object, error) {
	var targets []string
	if e := json.Unmarshal([]byte(r.String("targets")), &targets); e != nil {
		return nil, e
	}
	return toObject(map[string]any{"id": r["id"], "revision": r["revision"], "contentId": r["content_id"], "contentRevision": r["content_revision"], "title": r["title"], "scheduledAt": r["scheduled_at"], "targets": targets, "state": r["state"], "createdAt": r["created_at"], "error": r["error"], "releaseId": r["release_id"]})
}
func (s *Service) Schedules(ctx context.Context, contentID string) ([]any, error) {
	query := "SELECT * FROM ops_schedules"
	args := []any{}
	if contentID != "" {
		query += " WHERE content_id=?"
		args = append(args, contentID)
	}
	rows, e := s.DB.Query(ctx, query+" ORDER BY created_at DESC LIMIT 100", args...)
	if e != nil {
		return nil, e
	}
	out := []any{}
	for _, r := range rows {
		v, e := scheduleView(r)
		if e != nil {
			return nil, e
		}
		out = append(out, contracts.Plain(v))
	}
	return out, nil
}
func future(value string) (string, error) {
	t, e := time.Parse(time.RFC3339Nano, value)
	now := time.Now()
	if e != nil || !t.After(now) || t.After(now.Add(365*24*time.Hour)) {
		return "", apierr.New(400, "INVALID_SCHEDULE", "请选择未来一年内的发布时间")
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z"), nil
}
func (s *Service) SchedulePublish(ctx context.Context, actor *security.Principal, raw any) (Object, error) {
	input, e := contracts.ParseObject("SchedulePublishInputSchema", raw)
	if e != nil {
		return nil, e
	}
	if _, e = s.Security.Authorize(ctx, actor, "content.publish", security.Resource{ContentID: str(input, "contentId")}); e != nil {
		return nil, e
	}
	return s.receipt(ctx, actor.Username, str(input, "operationId"), input, func(ctx context.Context) (Object, error) {
		if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{ContentID: str(input, "contentId")}); e != nil {
			return nil, e
		}
		at, e := future(str(input, "scheduledAt"))
		if e != nil {
			return nil, e
		}
		r, e := s.DB.One(ctx, "SELECT r.value,c.withdrawn FROM revisions r JOIN contents c ON c.id=r.content_id WHERE r.content_id=? AND r.revision=?", str(input, "contentId"), num(input, "revision"))
		if e != nil {
			return nil, e
		}
		if r == nil || r.Bool("withdrawn") {
			return nil, apierr.New(409, "CONTENT_UNAVAILABLE", "这篇内容已撤回或修订不存在，请重新读取")
		}
		content, e := decode(r.String("value"))
		if e != nil {
			return nil, e
		}
		if e = s.Content.RequirePlugin(ctx, content); e != nil {
			return nil, e
		}
		available, e := s.targets(ctx)
		if e != nil {
			return nil, e
		}
		targets := available
		if get(input, "targets") != nil {
			targets = stringsOf(get(input, "targets"))
		}
		seen := map[string]bool{}
		for _, target := range targets {
			found := false
			for _, a := range available {
				if target == a {
					found = true
				}
			}
			if !found || seen[target] {
				return nil, apierr.New(400, "TARGET_UNAVAILABLE", "发布目标已变更，请重新读取")
			}
			seen[target] = true
		}
		id, e := database.NewID()
		if e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO ops_schedules VALUES(?,1,?,?,?,?,?,'scheduled',?,NULL,NULL)", id, str(input, "contentId"), num(input, "revision"), str(content, "title"), at, encode(targets), database.Now()); e != nil {
			return nil, e
		}
		grant, e := s.Publishing.CreatePublicationGrant(ctx, actor, []publishing.Selection{{ID: str(input, "contentId"), Revision: num(input, "revision")}}, targets, str(input, "reason"), nil)
		if e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO schedule_grants VALUES(?,?)", id, grant); e != nil {
			return nil, e
		}
		if e = s.audit(ctx, "schedule.create", id); e != nil {
			return nil, e
		}
		row, e := s.DB.One(ctx, "SELECT * FROM ops_schedules WHERE id=?", id)
		if e != nil {
			return nil, e
		}
		return scheduleView(row)
	})
}
func (s *Service) CancelSchedule(ctx context.Context, id string, revision int64) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		result, e := s.DB.Exec(ctx, "UPDATE ops_schedules SET state='cancelled',revision=revision+1 WHERE id=? AND revision=? AND state='scheduled'", id, revision)
		if e != nil {
			return e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return e
		}
		if n == 0 {
			return apierr.New(409, "SCHEDULE_CHANGED", "计划已变更或开始发布，请重新读取")
		}
		return s.audit(ctx, "schedule.cancel", id)
	})
}
func (s *Service) ReschedulePublish(ctx context.Context, actor *security.Principal, id string, raw any) (Object, error) {
	input, e := contracts.ParseObject("ReschedulePublishInputSchema", raw)
	if e != nil {
		return nil, e
	}
	if _, e = s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return nil, e
	}
	request := Object{{Name: "id", Value: id}}
	request = append(request, input...)
	return s.receipt(ctx, actor.Username, str(input, "operationId"), request, func(ctx context.Context) (Object, error) {
		if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
			return nil, e
		}
		row, e := s.DB.One(ctx, "SELECT * FROM ops_schedules WHERE id=?", id)
		if e != nil {
			return nil, e
		}
		if row == nil {
			return nil, apierr.New(404, "NOT_FOUND", "计划不存在")
		}
		var targets []string
		if e = json.Unmarshal([]byte(row.String("targets")), &targets); e != nil {
			return nil, e
		}
		grant, e := s.Publishing.CreatePublicationGrant(ctx, actor, []publishing.Selection{{ID: row.String("content_id"), Revision: row.Int("content_revision")}}, targets, str(input, "reason"), nil)
		if e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "INSERT OR REPLACE INTO schedule_grants VALUES(?,?)", id, grant); e != nil {
			return nil, e
		}
		at, e := future(str(input, "scheduledAt"))
		if e != nil {
			return nil, e
		}
		result, e := s.DB.Exec(ctx, "UPDATE ops_schedules SET scheduled_at=?,state='scheduled',error=NULL,revision=revision+1 WHERE id=? AND revision=? AND state IN ('failed','cancelled')", at, id, num(input, "baseRevision"))
		if e != nil {
			return nil, e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return nil, e
		}
		if n == 0 {
			return nil, apierr.New(409, "SCHEDULE_CHANGED", "计划已变更，请重新读取")
		}
		if e = s.audit(ctx, "schedule.reschedule", id); e != nil {
			return nil, e
		}
		row, e = s.DB.One(ctx, "SELECT * FROM ops_schedules WHERE id=?", id)
		if e != nil {
			return nil, e
		}
		return scheduleView(row)
	})
}
func (s *Service) runSchedules(ctx context.Context, owns func() bool) (bool, error) {
	rows, e := s.DB.Query(ctx, "SELECT * FROM ops_schedules WHERE state='scheduled' AND scheduled_at<=? ORDER BY scheduled_at LIMIT 20", database.Now())
	if e != nil {
		return false, e
	}
	worked := false
	for _, row := range rows {
		if !owns() {
			return worked, nil
		}
		selection := []publishing.Selection{{ID: row.String("content_id"), Revision: row.Int("content_revision")}}
		prepared := *s.Publishing
		preparedCtx := ctx
		// Executor parsing may block and must precede the atomic schedule recheck.
		if prepared.Prepare != nil {
			preparedCtx, e = prepared.Prepare(ctx, selection)
			prepared.Prepare = nil
		}
		if e == nil {
			e = s.DB.Tx(preparedCtx, func(ctx context.Context) error {
				if !owns() {
					return errOwnershipLost
				}
				current, e := s.DB.One(ctx, "SELECT state,revision,scheduled_at FROM ops_schedules WHERE id=?", row.String("id"))
				if e != nil {
					return e
				}
				if current == nil || current.String("state") != "scheduled" || current.Int("revision") != row.Int("revision") || current.String("scheduled_at") > database.Now() {
					return nil
				}
				var targets []string
				if e = json.Unmarshal([]byte(row.String("targets")), &targets); e != nil {
					return e
				}
				available, e := s.targets(ctx)
				if e != nil {
					return e
				}
				for _, target := range targets {
					found := false
					for _, a := range available {
						if a == target {
							found = true
						}
					}
					if !found {
						return apierr.New(409, "TARGET_UNAVAILABLE", "发布目标已变更，请恢复配置后重排")
					}
				}
				link, e := s.DB.One(ctx, "SELECT grant_id FROM schedule_grants WHERE schedule_id=?", row.String("id"))
				if e != nil {
					return e
				}
				if link == nil {
					return apierr.New(409, "PUBLISH_RECONFIRM", "旧计划需要重新确认发布")
				}
				grant, e := prepared.ValidateGrant(ctx, link.String("grant_id"))
				if e != nil {
					return e
				}
				actor, e := s.Security.ResolveActor(ctx, grant.String("username"))
				if e != nil {
					return e
				}
				actor, e = s.Security.RecheckAgentJob(ctx, actor, "publication", link.String("grant_id"))
				if e != nil {
					return e
				}
				release, e := prepared.QueueAuthorizedRelease(ctx, actor, selection, targets, grant.String("reason"))
				if e != nil {
					return e
				}
				_, e = s.DB.Exec(ctx, "UPDATE ops_schedules SET state='queued',revision=revision+1,release_id=?,error=NULL WHERE id=? AND state='scheduled'", str(release, "releaseId"), row.String("id"))
				return e
			})
		}
		if e != nil {
			if !owns() {
				return worked, nil
			}
			message := safeError(e, "发布准备失败，请检查内容与主题设置后重排")
			if _, e = s.DB.Exec(ctx, "UPDATE ops_schedules SET state='failed',revision=revision+1,error=? WHERE id=? AND state='scheduled' AND revision=?", message, row.String("id"), row.Int("revision")); e != nil {
				return worked, e
			}
		}
		worked = true
	}
	return worked, nil
}

package interactions

import (
	"context"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"time"
)

func (s *Service) ListComments(ctx context.Context, actor *security.Principal, status string) ([]any, error) {
	if _, e := s.Security.Authorize(ctx, actor, "comments.manage", security.Resource{}); e != nil {
		return nil, e
	}
	if status != "" && status != "pending" && status != "approved" && status != "hidden" {
		return nil, apierr.New(400, "INVALID_STATUS", "审核状态无效")
	}
	query := "SELECT * FROM comments ORDER BY created_at DESC LIMIT 500"
	args := []any{}
	if status != "" {
		query = "SELECT * FROM comments WHERE status=? ORDER BY created_at DESC LIMIT 500"
		args = append(args, status)
	}
	rows, e := s.DB.Query(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	out := []any{}
	for _, r := range rows {
		pref, e := s.DB.One(ctx, "SELECT reason FROM comment_preferences WHERE comment_id=?", r.String("id"))
		if e != nil {
			return nil, e
		}
		parent, e := s.Content.Row(ctx, r.String("subject_id"))
		if e != nil {
			return nil, e
		}
		revision, e := s.Content.Revision(ctx, r.String("subject_id"), parent.Int("revision"))
		if e != nil {
			return nil, e
		}
		out = append(out, map[string]any{"id": r.String("id"), "subjectId": r.String("subject_id"), "parentId": r["parent_id"], "name": r.String("name"), "email": r.String("email"), "website": r.String("website"), "body": r.String("body"), "status": r.String("status"), "isAdmin": r.Bool("is_admin"), "createdAt": r.String("created_at"), "moderationReason": pref.String("reason"), "subjectTitle": func() string {
			var value map[string]any
			_ = json.Unmarshal(revision, &value)
			text, _ := value["title"].(string)
			return text
		}()})
	}
	return out, nil
}
func (s *Service) Moderate(ctx context.Context, actor *security.Principal, id, status string, targets []string) (out map[string]any, err error) {
	if _, e := contracts.ParseObject("CommentModerationInputSchema", map[string]any{"status": status}); e != nil {
		return nil, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Security.Authorize(ctx, actor, "comments.manage", security.Resource{}); e != nil {
			return e
		}
		row, e := s.DB.One(ctx, "SELECT status FROM comments WHERE id=?", id)
		if e != nil {
			return e
		}
		if row == nil {
			return apierr.New(404, "NOT_FOUND", "评论不存在")
		}
		if _, e = s.DB.Exec(ctx, "UPDATE comments SET status=? WHERE id=?", status, id); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", database.ID(), "comment."+status, id, database.Now()); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)", time.Now().UnixMilli()); e != nil {
			return e
		}
		out = map[string]any{"updated": true}
		if row.String("status") == "approved" && status != "approved" {
			if e = s.Invalidate(ctx, "comment", id); e != nil {
				return e
			}
			refreshes, e := s.Refresh(ctx, targets)
			if e != nil {
				return e
			}
			out["refreshes"] = refreshes
		}
		return nil
	})
	return
}
func (s *Service) Reply(ctx context.Context, actor *security.Principal, parentID string, raw any) (result json.RawMessage, err error) {
	input, e := contracts.ParseObject("AdminCommentReplyInputSchema", raw)
	if e != nil {
		return nil, e
	}
	operation := content.Text(input, "operationId")
	if operation == "" {
		operation = database.ID()
	}
	identity := "admin:" + actor.Username
	body := content.Text(input, "body")
	digest, e := cryptox.LegacyJSONHash(cryptox.OrderedObject{{Name: "kind", Value: "reply"}, {Name: "parentId", Value: parentID}, {Name: "body", Value: body}})
	if e != nil {
		return nil, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Security.Authorize(ctx, actor, "comments.manage", security.Resource{}); e != nil {
			return e
		}
		existing, e := s.previous(ctx, identity, operation, digest)
		if e != nil {
			return e
		}
		if existing != nil {
			result = existing
			return nil
		}
		parent, e := s.DB.One(ctx, "SELECT subject_id,status FROM comments WHERE id=?", parentID)
		if e != nil {
			return e
		}
		if parent == nil || parent.String("status") != "approved" {
			return apierr.New(400, "INVALID_PARENT", "请先通过审核，再回复该评论")
		}
		if _, e = s.Content.PublicSubject(ctx, parent.String("subject_id")); e != nil {
			return e
		}
		settings, e := s.settings(ctx)
		if e != nil {
			return e
		}
		id, stamp := database.ID(), database.Now()
		if _, e = s.DB.Exec(ctx, "INSERT INTO comments VALUES(?,?,?,?,?,?,?,?,?,?,?)", id, parent.String("subject_id"), parentID, identity, settings["author"], "", "", body, "approved", 1, stamp); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", database.ID(), "comment.reply", id, stamp); e != nil {
			return e
		}
		if e = s.QueueReply(ctx, id, parentID); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)", time.Now().UnixMilli()); e != nil {
			return e
		}
		result, e = s.remember(ctx, identity, operation, digest, map[string]any{"id": id, "subjectId": parent.String("subject_id"), "parentId": parentID, "body": body, "status": "approved", "createdAt": stamp})
		return e
	})
	return
}

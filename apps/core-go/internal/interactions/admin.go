package interactions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"strconv"
	"strings"
	"time"
)

const commentCursorPrefix = "c1."

// AdminCommentPage is one moderation page. The cursor carries the composite
// sort key so a backlog is walked in bounded reads instead of one 500 row grab.
type AdminCommentPage struct {
	Items      []any `json:"items"`
	NextCursor any   `json:"nextCursor"`
	HasMore    bool  `json:"hasMore"`
}

const AdminCommentPageMax = 200

func encodeAdminCommentCursor(createdAt, id string) string {
	return commentCursorPrefix + base64.RawURLEncoding.EncodeToString([]byte(createdAt+"\x1f"+id))
}

func decodeAdminCommentCursor(raw string) (string, string, error) {
	if !strings.HasPrefix(raw, commentCursorPrefix) {
		return "", "", apierr.New(400, "INVALID_CURSOR", "分页游标无效，请重新加载")
	}
	decoded, e := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(raw, commentCursorPrefix))
	if e != nil {
		return "", "", apierr.New(400, "INVALID_CURSOR", "分页游标无效，请重新加载")
	}
	parts := strings.Split(string(decoded), "\x1f")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", apierr.New(400, "INVALID_CURSOR", "分页游标无效，请重新加载")
	}
	return parts[0], parts[1], nil
}

func (s *Service) AdminCommentPage(ctx context.Context, actor *security.Principal, status, limitRaw, cursor string) (*AdminCommentPage, error) {
	if _, e := s.Security.Authorize(ctx, actor, "comments.manage", security.Resource{}); e != nil {
		return nil, e
	}
	where, args := "", []any{}
	if status != "" {
		if status != "pending" && status != "approved" && status != "hidden" {
			return nil, apierr.New(400, "INVALID_STATUS", "审核状态无效")
		}
		where = " WHERE status=?"
		args = append(args, status)
	}
	limit := 50
	if n, e := strconv.Atoi(limitRaw); e == nil && n > 0 {
		limit = n
	}
	if limit > AdminCommentPageMax {
		limit = AdminCommentPageMax
	}
	if cursor != "" {
		createdAt, id, e := decodeAdminCommentCursor(cursor)
		if e != nil {
			return nil, e
		}
		clause := " AND (created_at<? OR (created_at=? AND id<?))"
		if where == "" {
			where = " WHERE 1=1"
		}
		where += clause
		args = append(args, createdAt, createdAt, id)
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM comments"+where+" ORDER BY created_at DESC,id DESC LIMIT ?", append(append([]any{}, args...), limit+1)...)
	if e != nil {
		return nil, e
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	items, e := s.decorateAdminComments(ctx, rows)
	if e != nil {
		return nil, e
	}
	page := &AdminCommentPage{Items: items, HasMore: hasMore}
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		page.NextCursor = encodeAdminCommentCursor(last.String("created_at"), last.String("id"))
	}
	return page, nil
}

// Moderation reasons and subject titles are read for the whole page at once:
// a 500 comment backlog must not turn into a thousand single-row lookups.
func (s *Service) decorateAdminComments(ctx context.Context, rows []database.Row) ([]any, error) {
	out := []any{}
	if len(rows) == 0 {
		return out, nil
	}
	ids, placeholders := []any{}, []string{}
	subjects := map[string]bool{}
	for _, r := range rows {
		ids = append(ids, r.String("id"))
		placeholders = append(placeholders, "?")
		subjects[r.String("subject_id")] = true
	}
	reasons := map[string]string{}
	if prefs, e := s.DB.Query(ctx, "SELECT comment_id,reason FROM comment_preferences WHERE comment_id IN ("+strings.Join(placeholders, ",")+")", ids...); e != nil {
		return nil, e
	} else {
		for _, p := range prefs {
			reasons[p.String("comment_id")] = p.String("reason")
		}
	}
	subjectIDs, subjectArgs := []any{}, []string{}
	for id := range subjects {
		subjectIDs = append(subjectIDs, id)
		subjectArgs = append(subjectArgs, "?")
	}
	titles := map[string]string{}
	if len(subjectIDs) > 0 {
		rows, e := s.DB.Query(ctx, "SELECT c.id,r.value FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.revision WHERE c.id IN ("+strings.Join(subjectArgs, ",")+")", subjectIDs...)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			var value map[string]any
			_ = json.Unmarshal([]byte(r.String("value")), &value)
			title, _ := value["title"].(string)
			titles[r.String("id")] = title
		}
	}
	for _, r := range rows {
		out = append(out, map[string]any{"id": r.String("id"), "subjectId": r.String("subject_id"), "parentId": r["parent_id"], "name": r.String("name"), "email": r.String("email"), "website": r.String("website"), "body": r.String("body"), "status": r.String("status"), "isAdmin": r.Bool("is_admin"), "createdAt": r.String("created_at"), "moderationReason": reasons[r.String("id")], "subjectTitle": titles[r.String("subject_id")]})
	}
	return out, nil
}

func (s *Service) ListComments(ctx context.Context, actor *security.Principal, status string) ([]any, error) {
	if _, e := s.Security.Authorize(ctx, actor, "comments.manage", security.Resource{}); e != nil {
		return nil, e
	}
	if status != "" && status != "pending" && status != "approved" && status != "hidden" {
		return nil, apierr.New(400, "INVALID_STATUS", "审核状态无效")
	}
	query := "SELECT * FROM comments ORDER BY created_at DESC,id DESC LIMIT 500"
	args := []any{}
	if status != "" {
		query = "SELECT * FROM comments WHERE status=? ORDER BY created_at DESC,id DESC LIMIT 500"
		args = append(args, status)
	}
	rows, e := s.DB.Query(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	return s.decorateAdminComments(ctx, rows)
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
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "comment."+status, id, database.Now()); e != nil {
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
		operation, e = database.NewID()
		if e != nil {
			return nil, e
		}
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
		id, e := database.NewID()
		if e != nil {
			return e
		}
		stamp := database.Now()
		if _, e = s.DB.Exec(ctx, "INSERT INTO comments VALUES(?,?,?,?,?,?,?,?,?,?,?)", id, parent.String("subject_id"), parentID, identity, settings["author"], "", "", body, "approved", 1, stamp); e != nil {
			return e
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "comment.reply", id, stamp); e != nil {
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

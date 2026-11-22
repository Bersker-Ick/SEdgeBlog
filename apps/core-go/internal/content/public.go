package content

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

// CommentPageLimit is the online page size. The static snapshot keeps reading
// every comment, so only the online route is bounded.
const CommentPageLimit = 50

// visibleParent resolves a reply target with one primary key probe per page
// row. A reply whose parent is not an approved comment of the same subject
// reads as a top level comment instead of leaking the parent.
const visibleParent = `(SELECT p.id FROM comments p WHERE p.id=c.parent_id AND p.subject_id=c.subject_id AND p.status='approved') visible_parent`

type CommentPage struct {
	Comments   []PublicComment `json:"comments"`
	NextCursor any             `json:"nextCursor"`
}

type commentCursor struct {
	subject, createdAt, id string
}

const commentCursorPrefix = "c1."

// EncodeCommentCursor packs subject, sort key and id into one opaque token.
// Carrying the subject lets the reader reject a token minted for another
// article instead of quietly restarting that article's first page.
func EncodeCommentCursor(subject, createdAt, id string) string {
	return commentCursorPrefix + base64.RawURLEncoding.EncodeToString([]byte(subject+"\x1f"+createdAt+"\x1f"+id))
}

func decodeCommentCursor(token string) (commentCursor, bool) {
	raw, e := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, commentCursorPrefix))
	if e != nil {
		return commentCursor{}, false
	}
	parts := strings.Split(string(raw), "\x1f")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return commentCursor{}, false
	}
	return commentCursor{parts[0], parts[1], parts[2]}, true
}

type PublicComment struct {
	ID        string `json:"id"`
	SubjectID string `json:"subjectId"`
	ParentID  any    `json:"parentId"`
	Name      string `json:"name"`
	Website   string `json:"website"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
	IsAdmin   bool   `json:"isAdmin"`
	// Provider and Subject are reserved for third-party sign-in: the pair
	// (provider, subject) will identify a signed-in author, and anonymous
	// comments stay empty. No request may set them today — only a future server
	// side OAuth exchange writes them — so omitempty keeps current payloads
	// byte-identical and the site's field allowlist already forwards them.
	Provider string `json:"provider,omitempty"`
	Subject  string `json:"subject,omitempty"`
}
type Snapshot struct {
	Comments    []PublicComment `json:"comments"`
	Likes       int64           `json:"likes"`
	Views       int64           `json:"views"`
	GeneratedAt string          `json:"generatedAt"`
}

func (s *Service) PublicComments(ctx context.Context, id string) ([]PublicComment, error) {
	rows, e := s.DB.Query(ctx, "SELECT id,subject_id,parent_id,name,website,body,created_at,is_admin FROM comments WHERE subject_id=? AND status='approved' ORDER BY created_at,id", id)
	if e != nil {
		return nil, e
	}
	approved := map[string]bool{}
	for _, r := range rows {
		approved[r.String("id")] = true
	}
	out := make([]PublicComment, 0, len(rows))
	for _, r := range rows {
		var parent any
		if approved[r.String("parent_id")] {
			parent = r.String("parent_id")
		}
		out = append(out, PublicComment{
			ID:        r.String("id"),
			SubjectID: r.String("subject_id"),
			ParentID:  parent,
			Name:      r.String("name"),
			Website:   r.String("website"),
			Body:      r.String("body"),
			CreatedAt: r.String("created_at"),
			IsAdmin:   r.Bool("is_admin"),
		})
	}
	return out, nil
}

// CommentPage reads one bounded page of approved comments after the cursor.
// A missing or malformed cursor is an explicit failure: silently serving the
// first page again would duplicate rows and lose the reading position.
func (s *Service) CommentPage(ctx context.Context, subject, cursor string, limit int) (*CommentPage, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	where, args := "", []any{subject}
	if cursor != "" {
		key, e := s.commentKey(ctx, subject, cursor)
		if e != nil {
			return nil, e
		}
		where, args = " AND (c.created_at,c.id) > (?,?)", append(args, key.createdAt, key.id)
	}
	rows, e := s.DB.Query(ctx, `SELECT c.id,c.subject_id,`+visibleParent+`,c.name,c.website,c.body,c.created_at,c.is_admin
FROM comments c WHERE c.subject_id=? AND c.status='approved'`+where+` ORDER BY c.created_at,c.id LIMIT ?`, append(args, limit+1)...)
	if e != nil {
		return nil, e
	}
	page := &CommentPage{Comments: make([]PublicComment, 0, limit)}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		page.NextCursor = EncodeCommentCursor(subject, last.String("created_at"), last.String("id"))
	}
	for _, r := range rows {
		var parent any
		if r["visible_parent"] != nil {
			parent = r.String("visible_parent")
		}
		page.Comments = append(page.Comments, PublicComment{
			ID:        r.String("id"),
			SubjectID: r.String("subject_id"),
			ParentID:  parent,
			Name:      r.String("name"),
			Website:   r.String("website"),
			Body:      r.String("body"),
			CreatedAt: r.String("created_at"),
			IsAdmin:   r.Bool("is_admin"),
		})
	}
	return page, nil
}

// commentKey turns a request cursor into a row value comparison key. A legacy
// bare comment id is resolved by primary key so a token that no longer names an
// approved comment of this subject is refused, not treated as the first page.
func (s *Service) commentKey(ctx context.Context, subject, token string) (commentCursor, error) {
	invalid := apierr.New(400, "COMMENT_CURSOR_INVALID", "留言翻页位置已失效，请重新加载本页后继续查看")
	// A real token is a few hundred bytes; anything longer is not one.
	if len(token) > 512 {
		return commentCursor{}, invalid
	}
	if strings.HasPrefix(token, commentCursorPrefix) {
		key, ok := decodeCommentCursor(token)
		if !ok || key.subject != subject {
			return commentCursor{}, invalid
		}
		return key, nil
	}
	row, e := s.DB.One(ctx, "SELECT subject_id,created_at FROM comments WHERE id=? AND status='approved' LIMIT 1", token)
	if e != nil {
		return commentCursor{}, e
	}
	if row == nil || row.String("subject_id") != subject {
		return commentCursor{}, invalid
	}
	return commentCursor{subject, row.String("created_at"), token}, nil
}
func (s *Service) Snapshot(ctx context.Context, id string) (*Snapshot, error) {
	comments, e := s.PublicComments(ctx, id)
	if e != nil {
		return nil, e
	}
	likes, e := s.DB.One(ctx, "SELECT count(*) n FROM reactions WHERE subject_id=? AND liked=1", id)
	if e != nil {
		return nil, e
	}
	views, e := s.DB.One(ctx, "SELECT count(*) n FROM views WHERE subject_id=?", id)
	if e != nil {
		return nil, e
	}
	// The old site only exported totals, so the baseline is stored apart and
	// added here. It survives rebuilds and can be cleared with import-stats.
	legacy, e := s.DB.One(ctx, "SELECT views,likes FROM legacy_stats WHERE subject_id=?", id)
	if e != nil {
		return nil, e
	}
	baseViews, baseLikes := int64(0), int64(0)
	if legacy != nil {
		baseViews, baseLikes = legacy.Int("views"), legacy.Int("likes")
	}
	return &Snapshot{comments, likes.Int("n") + baseLikes, views.Int("n") + baseViews, database.Now()}, nil
}
func (s *Service) PublicSubject(ctx context.Context, id string) (map[string]any, error) {
	row, e := s.Row(ctx, id)
	if e != nil {
		return nil, e
	}
	if row.Bool("withdrawn") || row["selected_revision"] == nil {
		return nil, apierr.New(404, "NOT_FOUND", "内容暂不可访问")
	}
	encoded, e := s.Revision(ctx, id, row.Int("selected_revision"))
	if e != nil {
		return nil, e
	}
	var raw map[string]any
	if e = json.Unmarshal(encoded, &raw); e != nil {
		return nil, e
	}
	input, e := s.Parse("ContentInputSchema", raw)
	if e != nil {
		return nil, e
	}
	kind := Text(input, "kind")
	features, _ := Value(input, "features").(Object)
	plugin := map[string]string{"link": "links", "moment": "moments", "album": "photos"}[kind]
	if plugin == "" {
		plugin = map[string]string{"links": "links", "moments": "moments", "photos": "photos", "feeds": "feeds"}[Text(features, "template")]
	}
	if plugin != "" {
		p, e := s.DB.One(ctx, "SELECT enabled FROM plugins WHERE id=?", plugin)
		if e != nil {
			return nil, e
		}
		if p == nil || !p.Bool("enabled") {
			return nil, apierr.New(404, "NOT_FOUND", "内容暂不可访问")
		}
	}
	return raw, nil
}

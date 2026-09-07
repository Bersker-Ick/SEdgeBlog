package content

import (
	"context"
	"encoding/json"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

type PublicComment struct {
	ID        string `json:"id"`
	SubjectID string `json:"subjectId"`
	ParentID  any    `json:"parentId"`
	Name      string `json:"name"`
	Website   string `json:"website"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
	IsAdmin   bool   `json:"isAdmin"`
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
		out = append(out, PublicComment{r.String("id"), r.String("subject_id"), parent, r.String("name"), r.String("website"), r.String("body"), r.String("created_at"), r.Bool("is_admin")})
	}
	return out, nil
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
	return &Snapshot{comments, likes.Int("n"), views.Int("n"), database.Now()}, nil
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

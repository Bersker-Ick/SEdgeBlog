package content

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

// ContentListQuery narrows the admin content list. Every filter is applied in
// SQL together with the ownership rule, so listing a long blog stays one query
// instead of a per-content authorization sweep.
type ContentListQuery struct {
	Kind     string
	Search   string
	Status   string
	Group    string
	Page     int
	PageSize int
	Unpaged  bool
}

type ContentPage struct {
	Items      []*AdminContent `json:"items"`
	Total      int             `json:"total"`
	Page       int             `json:"page"`
	PageSize   int             `json:"pageSize"`
	TotalPages int             `json:"totalPages"`
}

const ContentPageMax = 200

var contentStatuses = map[string]bool{"": true, "all": true, "draft": true, "changed": true, "published": true, "withdrawn": true}

func clip(v string, max int) string {
	if len([]rune(v)) > max {
		return string([]rune(v)[:max])
	}
	return v
}

func ListQueryFromValues(kind, search, status, group, page, pageSize string) ContentListQuery {
	query := ContentListQuery{Kind: clip(kind, 32), Search: strings.TrimSpace(clip(search, 200)), Status: clip(status, 16), Group: clip(group, 80)}
	if !contentStatuses[query.Status] {
		query.Status = "all"
	}
	query.Page, query.PageSize = 1, 24
	if n, e := strconv.Atoi(page); e == nil && n > 0 {
		query.Page = n
	}
	if n, e := strconv.Atoi(pageSize); e == nil && n > 0 {
		query.PageSize = n
	}
	if query.PageSize > ContentPageMax {
		query.PageSize = ContentPageMax
	}
	return query
}

func (s *Service) List(ctx context.Context, actor *security.Principal, query ContentListQuery) (*ContentPage, error) {
	where, args := []string{}, []any{}
	if query.Kind != "" {
		where = append(where, "json_extract(r.value,'$.kind')=?")
		args = append(args, query.Kind)
	}
	if actor.Role != "owner" && actor.Role != "admin" {
		where = append(where, "EXISTS (SELECT 1 FROM content_ownership o WHERE o.content_id=c.id AND o.account_id=?)")
		args = append(args, actor.AccountID)
	}
	switch query.Status {
	case "draft":
		where = append(where, "c.selected_revision IS NULL AND c.withdrawn=0")
	case "changed":
		where = append(where, "c.selected_revision IS NOT NULL AND c.selected_revision!=c.revision AND c.withdrawn=0")
	case "published":
		where = append(where, "c.selected_revision IS NOT NULL AND c.withdrawn=0")
	case "withdrawn":
		where = append(where, "c.withdrawn=1")
	}
	if query.Search != "" {
		where = append(where, "(instr(lower(json_extract(r.value,'$.title')),lower(?))>0 OR instr(lower(c.path),lower(?))>0 OR instr(lower(json_extract(r.value,'$.path')),lower(?))>0 OR EXISTS (SELECT 1 FROM json_each(r.value,'$.tags') t WHERE instr(lower(t.value),lower(?))>0))")
		for range 4 {
			args = append(args, query.Search)
		}
	}
	if query.Group != "" {
		where = append(where, "json_extract(r.value,'$.features.link.group')=?")
		args = append(args, query.Group)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	join := " FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.revision" + clause
	count, e := s.DB.One(ctx, "SELECT count(*) n"+join, args...)
	if e != nil {
		return nil, e
	}
	total := int(count.Int("n"))
	const projection = "SELECT c.id,c.revision,c.selected_revision,c.withdrawn,c.updated_at,r.value"
	order := " ORDER BY c.updated_at DESC,c.rowid ASC"
	var rows []database.Row
	if query.Unpaged {
		rows, e = s.DB.Query(ctx, projection+join+order, args...)
	} else {
		rows, e = s.DB.Query(ctx, projection+join+order+" LIMIT ? OFFSET ?", append(append([]any{}, args...), query.PageSize, (query.Page-1)*query.PageSize)...)
	}
	if e != nil {
		return nil, e
	}
	items := make([]*AdminContent, 0, len(rows))
	for _, row := range rows {
		var value json.RawMessage
		if e := json.Unmarshal([]byte(row.String("value")), &value); e != nil {
			return nil, e
		}
		items = append(items, &AdminContent{ID: row.String("id"), Revision: row.Int("revision"), PublishedRevision: row["selected_revision"], Withdrawn: row.Bool("withdrawn"), UpdatedAt: row.String("updated_at"), Content: value})
	}
	pages := 0
	if query.PageSize > 0 {
		pages = (total + query.PageSize - 1) / query.PageSize
	}
	return &ContentPage{Items: items, Total: total, Page: query.Page, PageSize: query.PageSize, TotalPages: pages}, nil
}

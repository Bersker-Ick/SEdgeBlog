package publishing

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

const (
	releasePageMaximum = 100
	releasePageDefault = 25
)

type ReleasePage struct {
	Items      []any `json:"items"`
	NextCursor any   `json:"nextCursor"`
	HasMore    bool  `json:"hasMore"`
}

func releasePageLimit(raw string) (int, error) {
	if raw == "" {
		return releasePageDefault, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return 0, apierr.New(400, "PAGE_INVALID", "分页大小无效")
	}
	if value > releasePageMaximum {
		value = releasePageMaximum
	}
	return value, nil
}

func releasePageCursor(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, apierr.New(400, "PAGE_INVALID", "分页位置无效")
	}
	return value, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// releaseRows reads release summaries without loading any content bundle. A
// cursor of zero means "newest first from the top" rather than an empty range.
func (s *Service) releaseRows(ctx context.Context, before int64, limit int, attention bool) ([]database.Row, error) {
	query := `SELECT r.id id,r.generation generation,r.created_at created_at,r.state state,r.error error,r.revoked revoked,s.theme theme,coalesce(b.built_by,'') built_by
FROM releases r LEFT JOIN release_summaries s ON s.release_id=r.id LEFT JOIN go_artifact_builds b ON b.release_id=r.id
WHERE 1=1`
	args := []any{}
	if before > 0 {
		query += " AND r.generation < ?"
		args = append(args, before)
	}
	if attention {
		query += ` AND (r.state IN ('queued','building','awaiting_builder','failed') OR r.revoked=1
  OR EXISTS(SELECT 1 FROM deployments d WHERE d.release_id=r.id AND d.state IN ('unknown','blocked','failed'))
  OR EXISTS(SELECT 1 FROM cleanup_jobs c WHERE c.release_id=r.id AND c.state<>'deleted'))`
	}
	return s.DB.Query(ctx, query+" ORDER BY r.generation DESC LIMIT ?", append(args, limit)...)
}

// ReleasePageResult lists release summaries newest first. Older generations stay
// reachable through the cursor, and unfinished work can be requested on its own
// so a long history cannot hide an unknown or pending-cleanup release.
func (s *Service) ReleasePageResult(ctx context.Context, actor *security.Principal, limitRaw, beforeRaw string, attention bool) (ReleasePage, error) {
	if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return ReleasePage{}, e
	}
	limit, e := releasePageLimit(limitRaw)
	if e != nil {
		return ReleasePage{}, e
	}
	before, e := releasePageCursor(beforeRaw)
	if e != nil {
		return ReleasePage{}, e
	}
	rows, e := s.releaseRows(ctx, before, limit+1, attention)
	if e != nil {
		return ReleasePage{}, e
	}
	page := ReleasePage{Items: []any{}}
	if len(rows) > limit {
		rows = rows[:limit]
		page.HasMore = true
	}
	if len(rows) == 0 {
		return page, nil
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.String("id")
	}
	mark := placeholders(len(ids))
	deployments, e := s.DB.Query(ctx, "SELECT id,release_id,target,state,url,error FROM deployments WHERE release_id IN ("+mark+") ORDER BY release_id,target", toAny(ids)...)
	if e != nil {
		return ReleasePage{}, e
	}
	cleanup, e := s.DB.Query(ctx, "SELECT id,release_id,target,state,error FROM cleanup_jobs WHERE release_id IN ("+mark+") ORDER BY release_id,target", toAny(ids)...)
	if e != nil {
		return ReleasePage{}, e
	}
	grouped := map[string][]database.Row{}
	for _, row := range deployments {
		id := row.String("release_id")
		grouped[id] = append(grouped[id], row)
	}
	cleaned := map[string][]database.Row{}
	for _, row := range cleanup {
		id := row.String("release_id")
		cleaned[id] = append(cleaned[id], row)
	}
	for _, row := range rows {
		var theme any
		if value := row.String("theme"); value != "" {
			if e = json.Unmarshal([]byte(value), &theme); e != nil {
				return ReleasePage{}, e
			}
		}
		id := row.String("id")
		page.Items = append(page.Items, map[string]any{
			"id":          id,
			"generation":  row.Int("generation"),
			"createdAt":   row.String("created_at"),
			"state":       row.String("state"),
			"error":       row["error"],
			"revoked":     row.Bool("revoked"),
			"theme":       theme,
			"builtBy":     decodeBuiltBy(row.String("built_by")),
			"deployments": rowsOrEmpty(grouped[id]),
			"cleanup":     rowsOrEmpty(cleaned[id]),
		})
	}
	if len(rows) == limit {
		page.NextCursor = rows[len(rows)-1].Int("generation")
	}
	return page, nil
}

// ReleaseDetail returns one release summary, decoding its stored theme only when
// the frozen summary row is missing.
func (s *Service) ReleaseDetail(ctx context.Context, actor *security.Principal, id string) (any, error) {
	if _, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, `SELECT r.id id,r.generation generation,r.created_at created_at,r.state state,r.error error,r.revoked revoked,s.theme theme,coalesce(b.built_by,'') built_by
FROM releases r LEFT JOIN release_summaries s ON s.release_id=r.id LEFT JOIN go_artifact_builds b ON b.release_id=r.id WHERE r.id=?`, id)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, apierr.New(404, "NOT_FOUND", "发布记录不存在")
	}
	summary := row.String("theme")
	if summary == "" {
		bundle, e := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", id)
		if e != nil {
			return nil, e
		}
		if summary, e = database.ReleaseThemeSummary(bundle.String("bundle")); e != nil {
			return nil, e
		}
	}
	var theme any
	if summary != "" {
		if e = json.Unmarshal([]byte(summary), &theme); e != nil {
			return nil, e
		}
	}
	deployments, e := s.DB.Query(ctx, "SELECT id,release_id,target,state,url,error FROM deployments WHERE release_id=? ORDER BY target", id)
	if e != nil {
		return nil, e
	}
	cleanup, e := s.DB.Query(ctx, "SELECT id,release_id,target,state,error FROM cleanup_jobs WHERE release_id=? ORDER BY target", id)
	if e != nil {
		return nil, e
	}
	return map[string]any{
		"id":          row.String("id"),
		"generation":  row.Int("generation"),
		"createdAt":   row.String("created_at"),
		"state":       row.String("state"),
		"error":       row["error"],
		"revoked":     row.Bool("revoked"),
		"theme":       theme,
		"builtBy":     decodeBuiltBy(row.String("built_by")),
		"deployments": rowsOrEmpty(deployments),
		"cleanup":     rowsOrEmpty(cleanup),
	}, nil
}

// decodeBuiltBy exposes the non-verifiable build identity (which device or
// executor produced the artifact). An empty or invalid value stays null.
func decodeBuiltBy(raw string) any {
	if raw == "" {
		return nil
	}
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return nil
	}
	return value
}

func rowsOrEmpty(rows []database.Row) []database.Row {
	if rows == nil {
		return []database.Row{}
	}
	return rows
}

func toAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

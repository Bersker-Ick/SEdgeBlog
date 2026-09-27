package extensions

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func (s *Service) ListFeeds(ctx context.Context) ([]database.Row, error) {
	rows, e := s.DB.Query(ctx, "SELECT s.id,s.title,s.url,s.enabled,s.revision,s.last_fetched_at lastFetchedAt,s.next_fetch_at nextFetchAt,s.error,(SELECT count(*) FROM feed_entries e WHERE e.source_id=s.id) entryCount FROM feed_sources s ORDER BY s.title,s.id")
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		r["enabled"] = r.Bool("enabled")
	}
	return rows, nil
}
func (s *Service) Feed(ctx context.Context, id string) (database.Row, error) {
	rows, e := s.ListFeeds(ctx)
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		if r.String("id") == id {
			return r, nil
		}
	}
	return nil, apierr.New(404, "FEED_NOT_FOUND", "订阅源不存在")
}
func (s *Service) SaveFeed(ctx context.Context, raw any, id string) (database.Row, error) {
	input, e := parse("FeedSourceInputSchema", raw)
	if e != nil {
		return nil, e
	}
	var result database.Row
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Require(ctx, "feeds", false); e != nil {
			return e
		}
		if id != "" {
			before, e := s.Feed(ctx, id)
			if e != nil {
				return e
			}
			if number(input["baseRevision"]) != before.Int("revision") {
				return apierr.New(409, "REVISION_CONFLICT", "订阅源已改变，请重新读取")
			}
			if _, e = s.DB.Exec(ctx, "UPDATE feed_sources SET title=?,url=?,enabled=?,revision=revision+1,next_fetch_at=?,error=NULL WHERE id=?", str(input, "title"), str(input, "url"), input["enabled"] == true, database.Now(), id); e != nil {
				return e
			}
			if str(input, "url") != before.String("url") {
				if _, e = s.DB.Exec(ctx, "DELETE FROM feed_entries WHERE source_id=?", id); e != nil {
					return e
				}
			}
		} else {
			var e error
			id, e = database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO feed_sources(id,title,url,enabled,revision,next_fetch_at) VALUES(?,?,?,?,1,?)", id, str(input, "title"), str(input, "url"), input["enabled"] == true, database.Now()); e != nil {
				return e
			}
		}
		if e := s.InvalidatePreviews(ctx); e != nil {
			return e
		}
		if e := s.audit(ctx, "feed.save", id); e != nil {
			return e
		}
		var e error
		result, e = s.Feed(ctx, id)
		return e
	})
	return result, e
}
func (s *Service) DeleteFeed(ctx context.Context, id string) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Require(ctx, "feeds", false); e != nil {
			return e
		}
		if _, e := s.Feed(ctx, id); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "DELETE FROM feed_sources WHERE id=?", id); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "UPDATE extension_jobs SET state='failed',error='订阅源已删除' WHERE kind='feed.refresh' AND json_extract(payload,'$.sourceId')=? AND state='queued'", id); e != nil {
			return e
		}
		if e := s.InvalidatePreviews(ctx); e != nil {
			return e
		}
		return s.audit(ctx, "feed.delete", id)
	})
}

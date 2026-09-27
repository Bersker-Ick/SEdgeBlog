package analytics

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

var errLiveSnapshot = errors.New("analytics backup scrubbing requires a separate snapshot path")

func (s *Service) Aggregate(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 1000 {
		limit = 1000
	}
	processed := 0
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		state, _, e := s.state(ctx)
		if e != nil {
			return e
		}
		cursor, e := s.DB.One(ctx, "SELECT last_id FROM analytics_aggregation_cursor WHERE epoch=?", state.String("epoch"))
		if e != nil {
			return e
		}
		rows, e := s.DB.Query(ctx, "SELECT * FROM analytics_events WHERE epoch=? AND id>? ORDER BY id LIMIT ?", state.String("epoch"), cursor.Int("last_id"), limit)
		if e != nil {
			return e
		}
		for _, r := range rows {
			if _, e = s.DB.Exec(ctx, "INSERT INTO analytics_daily VALUES(?,?,?,?,?,1) ON CONFLICT(day,content_id,path,event_type,source) DO UPDATE SET count=count+1", r.String("day"), r.String("content_id"), r.String("path"), r.String("event_type"), r.String("source")); e != nil {
				return e
			}
			if r.String("event_type") == "pageview" {
				for _, kind := range []string{"session", "visitor"} {
					if key := r.String(kind + "_key"); key != "" {
						if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO analytics_daily_visitors VALUES(?,?,?,?)", r.String("day"), r.String("content_id"), kind, key); e != nil {
							return e
						}
					}
				}
			}
			if r.String("event_type") == "search" {
				p := decode(r.String("properties"))
				bucket := "many"
				if number(p["resultCount"]) == 0 {
					bucket = "zero"
				} else if number(p["resultCount"]) < 10 {
					bucket = "few"
				}
				if _, e = s.DB.Exec(ctx, "INSERT INTO analytics_search_daily VALUES(?,?,?,?,1) ON CONFLICT(day,term,duration,results_bucket) DO UPDATE SET count=count+1", r.String("day"), str(p, "term"), str(p, "duration"), bucket); e != nil {
					return e
				}
			}
		}
		processed = len(rows)
		if processed > 0 {
			_, e = s.DB.Exec(ctx, "INSERT INTO analytics_aggregation_cursor VALUES(?,?) ON CONFLICT(epoch) DO UPDATE SET last_id=excluded.last_id", state.String("epoch"), rows[processed-1].Int("id"))
		}
		return e
	})
	return processed, e
}
func (s *Service) Maintain(ctx context.Context) error {
	if _, e := s.Aggregate(ctx, 500); e != nil {
		return e
	}
	raw, summary := day(time.Now().Add(-30*24*time.Hour)), day(time.Now().Add(-730*24*time.Hour))
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		// Never delete rows the bounded aggregator has not reached yet.
		if _, e := s.DB.Exec(ctx, "DELETE FROM analytics_events WHERE id IN (SELECT e.id FROM analytics_events e JOIN analytics_aggregation_cursor c ON c.epoch=e.epoch WHERE e.day<? AND e.id<=c.last_id LIMIT 500)", raw); e != nil {
			return e
		}
		for _, table := range []string{"analytics_daily", "analytics_daily_visitors", "analytics_search_daily", "analytics_collection_days", "analytics_audience_history", "analytics_conversion_history"} {
			if _, e := s.DB.Exec(ctx, "DELETE FROM "+table+" WHERE day<?", summary); e != nil {
				return e
			}
		}
		if _, e := s.DB.Exec(ctx, "DELETE FROM analytics_conversion_receipts WHERE accepted_at<?", summary); e != nil {
			return e
		}
		_, e := s.DB.Exec(ctx, "UPDATE analytics_state SET raw_available_from=CASE WHEN raw_available_from IS NULL OR raw_available_from<? THEN ? ELSE raw_available_from END WHERE id=1", raw, raw)
		return e
	})
}
func (s *Service) Attribution(ctx context.Context, raw any) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	a, e := parse("AnalyticsAttributionSchema", raw)
	if e != nil {
		return nil, nil
	}
	state, cfg, e := s.state(ctx)
	if e != nil {
		return nil, e
	}
	if cfg["enabled"] != true || str(a, "siteId") != state.String("site_id") || str(a, "epoch") != state.String("epoch") {
		return nil, nil
	}
	routes, e := s.PublicRoutes(ctx)
	if e != nil {
		return nil, e
	}
	path := normalize(str(a, "pagePath"))
	id, ok := routes[path]
	if !ok || (str(a, "contentId") != "" && str(a, "contentId") != id) {
		return nil, nil
	}
	return map[string]any{"contentId": id, "path": path, "source": sourceHost(str(a, "referrerHost"))}, nil
}
func (s *Service) SubscriptionAccepted(ctx context.Context, subscriberID, operationID string, raw any) error {
	a, e := s.Attribution(ctx, raw)
	if e != nil || a == nil {
		return e
	}
	state, _, e := s.state(ctx)
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO analytics_conversion_receipts VALUES(?,?,?,NULL,?,?,?)", operationID, hash(state.String("secret"), "conversion|"+subscriberID), database.Now(), str(a, "contentId"), str(a, "path"), str(a, "source"))
	return e
}
func (s *Service) SubscriptionConfirmed(ctx context.Context, subscriberID string) error {
	state, cfg, e := s.state(ctx)
	if e != nil || cfg["enabled"] != true {
		return e
	}
	_, e = s.DB.Exec(ctx, "UPDATE analytics_conversion_receipts SET confirmed_at=? WHERE id=(SELECT id FROM analytics_conversion_receipts WHERE subscriber_key=? AND confirmed_at IS NULL ORDER BY accepted_at DESC LIMIT 1) AND confirmed_at IS NULL", database.Now(), hash(state.String("secret"), "conversion|"+subscriberID))
	return e
}

// PrepareBackup must only be invoked on a verified backup-copy Service. Caller
// explicitly supplies the live path so accidentally scrubbing it is rejected.
func (s *Service) PrepareBackup(ctx context.Context, livePath string, compact bool) error {
	if livePath == "" {
		return errLiveSnapshot
	}
	live, e := filepath.Abs(livePath)
	if e != nil {
		return e
	}
	snapshot, e := filepath.Abs(s.DB.Path)
	if e != nil {
		return e
	}
	if live == snapshot {
		return errLiveSnapshot
	}
	left, e := os.Stat(live)
	if e != nil {
		return e
	}
	right, e := os.Stat(snapshot)
	if e != nil {
		return e
	}
	if os.SameFile(left, right) {
		return errLiveSnapshot
	}
	return s.scrub(ctx, compact)
}
func (s *Service) scrub(ctx context.Context, compact bool) error {
	for {
		n, e := s.Aggregate(ctx, 1000)
		if e != nil {
			return e
		}
		if n == 0 {
			break
		}
	}
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		_, e := s.DB.Exec(ctx, `INSERT INTO analytics_audience_history SELECT day,kind,count(DISTINCT anonymous_key) FROM analytics_daily_visitors WHERE 1 GROUP BY day,kind ON CONFLICT(day,kind) DO UPDATE SET count=count+excluded.count;
 INSERT INTO analytics_conversion_history SELECT substr(accepted_at,1,10),content_id,path,source,count(*),sum(CASE WHEN confirmed_at IS NOT NULL THEN 1 ELSE 0 END),sum(CASE WHEN confirmed_at IS NOT NULL AND julianday(confirmed_at)-julianday(accepted_at)<=7 THEN 1 ELSE 0 END) FROM analytics_conversion_receipts WHERE 1 GROUP BY substr(accepted_at,1,10),content_id,path,source ON CONFLICT(day,content_id,path,source) DO UPDATE SET accepted=accepted+excluded.accepted,confirmed=confirmed+excluded.confirmed,confirmed_seven=confirmed_seven+excluded.confirmed_seven;
 DELETE FROM analytics_events; DELETE FROM analytics_daily_visitors; DELETE FROM analytics_conversion_receipts; DELETE FROM analytics_aggregation_cursor;`)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE analytics_state SET secret=? WHERE id=1", randomSecret())
		return e
	})
	if e != nil {
		return e
	}
	if compact {
		_, e = s.DB.Exec(ctx, "VACUUM")
	}
	return e
}
func (s *Service) ResetAfterRestore(ctx context.Context) error {
	if e := s.scrub(ctx, false); e != nil {
		return e
	}
	epoch, e := database.NewID()
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "UPDATE analytics_state SET epoch=?,raw_available_from=? WHERE id=1", epoch, day(time.Now()))
	return e
}
func (s *Service) ClearSearchTerms(ctx context.Context) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		rows, e := s.DB.Query(ctx, "SELECT day,duration,results_bucket,sum(count) count FROM analytics_search_daily GROUP BY day,duration,results_bucket")
		if e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "DELETE FROM analytics_search_daily; UPDATE analytics_events SET properties=json_set(properties,'$.term','') WHERE event_type='search'"); e != nil {
			return e
		}
		for _, r := range rows {
			if _, e = s.DB.Exec(ctx, "INSERT INTO analytics_search_daily VALUES(?,'',?,?,?)", r.String("day"), r.String("duration"), r.String("results_bucket"), r.Int("count")); e != nil {
				return e
			}
		}
		return nil
	})
}

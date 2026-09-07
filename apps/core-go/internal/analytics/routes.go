package analytics

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (s *Service) Query(ctx context.Context, actor *security.Principal, view string, q url.Values) (any, error) {
	actor, e := s.Security.Authorize(ctx, actor, "analytics.read", security.Resource{})
	if e != nil {
		return nil, e
	}
	from, to := q.Get("from"), q.Get("to")
	if from == "" {
		from = day(time.Now().Add(-29 * 24 * time.Hour))
	}
	if to == "" {
		to = day(time.Now())
	}
	a, e := time.Parse("2006-01-02", from)
	if e != nil {
		return nil, apierr.New(400, "VALIDATION", "日期范围无效")
	}
	b, e := time.Parse("2006-01-02", to)
	if e != nil || a.After(b) || b.Sub(a) > 365*24*time.Hour {
		return nil, apierr.New(400, "VALIDATION", "日期范围最长366天")
	}
	scope := ""
	if actor.Role == "author" {
		scope = " AND content_id IN (SELECT content_id FROM content_ownership WHERE account_id=@actor)"
	}
	params := []any{sql.Named("from", from), sql.Named("to", to), sql.Named("actor", actor.AccountID)}
	query := func(query string) ([]database.Row, error) { return s.DB.Query(ctx, query, params...) }
	switch view {
	case "contents":
		return query("SELECT content_id contentId,path,sum(count) views FROM analytics_daily WHERE day>=@from AND day<=@to AND event_type='pageview'" + scope + " GROUP BY content_id,path ORDER BY views DESC LIMIT 100")
	case "sources":
		return query("SELECT source,sum(count) views FROM analytics_daily WHERE day>=@from AND day<=@to AND event_type='pageview'" + scope + " GROUP BY source ORDER BY views DESC LIMIT 100")
	case "search":
		if actor.Role == "author" {
			return map[string]any{"terms": []any{}, "buckets": []any{}}, nil
		}
		terms, e := query("SELECT term,sum(count) count FROM (SELECT CASE WHEN sum(count)>=5 AND term!='' THEN term ELSE '其他' END term,sum(count) count FROM analytics_search_daily WHERE day>=@from AND day<=@to GROUP BY term) GROUP BY term ORDER BY count DESC LIMIT 100")
		if e != nil {
			return nil, e
		}
		buckets, e := query("SELECT duration,results_bucket resultsBucket,sum(count) count FROM analytics_search_daily WHERE day>=@from AND day<=@to GROUP BY duration,results_bucket")
		return map[string]any{"terms": terms, "buckets": buckets}, e
	case "conversions":
		live, e := s.DB.One(ctx, "SELECT count(*) accepted,sum(CASE WHEN confirmed_at IS NOT NULL THEN 1 ELSE 0 END) confirmedForCohort,sum(CASE WHEN julianday('now')-julianday(accepted_at)>=7 THEN 1 ELSE 0 END) matureAccepted,sum(CASE WHEN julianday('now')-julianday(accepted_at)>=7 AND confirmed_at IS NOT NULL AND julianday(confirmed_at)-julianday(accepted_at)<=7 THEN 1 ELSE 0 END) matureConfirmed FROM analytics_conversion_receipts WHERE substr(accepted_at,1,10)>=@from AND substr(accepted_at,1,10)<=@to"+scope, params...)
		if e != nil {
			return nil, e
		}
		history, e := s.DB.One(ctx, "SELECT sum(accepted) accepted,sum(confirmed) confirmedForCohort,sum(CASE WHEN julianday('now')-julianday(day||'T23:59:59Z')>=7 THEN accepted ELSE 0 END) matureAccepted,sum(CASE WHEN julianday('now')-julianday(day||'T23:59:59Z')>=7 THEN confirmed_seven ELSE 0 END) matureConfirmed FROM analytics_conversion_history WHERE day>=@from AND day<=@to"+scope, params...)
		if e != nil {
			return nil, e
		}
		out := map[string]int64{}
		for _, key := range []string{"accepted", "confirmedForCohort", "matureAccepted", "matureConfirmed"} {
			out[key] = live.Int(key) + history.Int(key)
		}
		return out, nil
	case "overview":
		cfg, e := s.Settings(ctx)
		if e != nil {
			return nil, e
		}
		trend, e := query("SELECT day,event_type eventType,sum(count) count FROM analytics_daily WHERE day>=@from AND day<=@to" + scope + " GROUP BY day,event_type ORDER BY day")
		if e != nil {
			return nil, e
		}
		days := int(b.Sub(a)/(24*time.Hour)) + 1
		previous, e := s.DB.Query(ctx, "SELECT event_type eventType,sum(count) count FROM analytics_daily WHERE day>=@from AND day<=@to"+scope+" GROUP BY event_type", sql.Named("from", day(a.Add(-time.Duration(days)*24*time.Hour))), sql.Named("to", day(a.Add(-24*time.Hour))), sql.Named("actor", actor.AccountID))
		if e != nil {
			return nil, e
		}
		history := ""
		if actor.Role != "author" {
			history = " UNION ALL SELECT day,kind,count FROM analytics_audience_history WHERE day>=@from AND day<=@to"
		}
		audience, e := query("SELECT day,kind,sum(count) count FROM (SELECT day,kind,count(DISTINCT anonymous_key) count FROM analytics_daily_visitors WHERE day>=@from AND day<=@to" + scope + " GROUP BY day,kind" + history + ") GROUP BY day,kind ORDER BY day")
		if e != nil {
			return nil, e
		}
		collected, e := query("SELECT day FROM analytics_collection_days WHERE day>=@from AND day<=@to ORDER BY day")
		return map[string]any{"settings": cfg, "range": map[string]string{"from": from, "to": to}, "trend": trend, "previous": previous, "dailyAudience": audience, "collectedDays": collected}, e
	}
	return nil, apierr.New(400, "ANALYTICS_QUERY", "不支持的统计维度")
}
func (s *Service) limit(source string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limiter == nil {
		s.limiter = map[string]rate{}
		s.salt = randomSecret()
	}
	key := hash(s.salt, source)
	now := time.Now()
	r, ok := s.limiter[key]
	if ok && now.Sub(r.at) < 10*time.Second {
		if r.count >= 60 {
			return apierr.New(429, "ANALYTICS_RATE", "采集请求过于频繁")
		}
		r.count++
		s.limiter[key] = r
		return nil
	}
	if len(s.limiter) >= 10000 {
		for k, r := range s.limiter {
			if now.Sub(r.at) >= 10*time.Second {
				delete(s.limiter, k)
			}
		}
		if len(s.limiter) >= 10000 {
			return apierr.New(429, "ANALYTICS_RATE", "采集暂忙")
		}
	}
	s.limiter[key] = rate{now, 1}
	return nil
}
func (s *Service) RegisterRoutes(register func(string, bool, func(*http.Request) (any, int, error))) {
	register("POST /api/analytics/events", false, func(r *http.Request) (any, int, error) {
		site, e := s.DB.One(r.Context(), "SELECT value FROM settings WHERE id=1")
		if e != nil {
			return nil, 0, e
		}
		u, e := url.Parse(str(decode(site.String("value")), "siteUrl"))
		if e != nil || r.Header.Get("Origin") != u.Scheme+"://"+u.Host {
			return nil, 0, apierr.New(403, "ORIGIN_DENIED", "采集来源不允许")
		}
		host, _, e := net.SplitHostPort(r.RemoteAddr)
		if e != nil {
			host = r.RemoteAddr
		}
		if e = s.limit(host); e != nil {
			return nil, 0, e
		}
		raw, e := io.ReadAll(io.LimitReader(r.Body, 8193))
		if e != nil {
			return nil, 0, e
		}
		if len(raw) > 8192 {
			return nil, 0, apierr.New(413, "TOO_LARGE", "采集批次过大")
		}
		v, e := contracts.DecodeJSON(raw)
		if e != nil {
			return nil, 0, e
		}
		out, e := s.Collect(r.Context(), v)
		return out, 202, e
	})
	register("GET /api/admin/analytics/settings", true, func(r *http.Request) (any, int, error) { v, e := s.Settings(r.Context()); return v, 200, e })
	register("PUT /api/admin/analytics/settings", true, func(r *http.Request) (any, int, error) {
		if _, e := s.Security.Authorize(r.Context(), security.FromContext(r.Context()), "analytics.manage", security.Resource{}); e != nil {
			return nil, 0, e
		}
		raw, e := io.ReadAll(io.LimitReader(r.Body, 8193))
		if e != nil {
			return nil, 0, e
		}
		v, e := contracts.DecodeJSON(raw)
		if e != nil {
			return nil, 0, e
		}
		cfg, e := parse("AnalyticsSettingsSchema", v)
		if e != nil {
			return nil, 0, e
		}
		e = s.DB.Tx(r.Context(), func(ctx context.Context) error {
			if _, e := s.Security.Authorize(ctx, security.FromContext(r.Context()), "analytics.manage", security.Resource{}); e != nil {
				return e
			}
			if _, e := s.DB.Exec(ctx, "UPDATE analytics_state SET settings=?,started_at=CASE WHEN ? AND started_at IS NULL THEN ? ELSE started_at END WHERE id=1", encode(cfg), cfg["enabled"] == true, database.Now()); e != nil {
				return e
			}
			if cfg["estimateVisitors"] != true {
				if _, e := s.DB.Exec(ctx, "DELETE FROM analytics_daily_visitors WHERE kind='visitor'; DELETE FROM analytics_audience_history WHERE kind='visitor'; UPDATE analytics_events SET visitor_key=NULL"); e != nil {
					return e
				}
			}
			if cfg["recordSearchTerms"] != true {
				return s.ClearSearchTerms(ctx)
			}
			return nil
		})
		if e != nil {
			return nil, 0, e
		}
		out, e := s.Settings(r.Context())
		return out, 200, e
	})
	register("DELETE /api/admin/analytics/settings", true, func(r *http.Request) (any, int, error) {
		e := s.DB.Tx(r.Context(), func(ctx context.Context) error {
			if _, e := s.Security.Authorize(ctx, security.FromContext(r.Context()), "analytics.manage", security.Resource{}); e != nil {
				return e
			}
			return s.ClearSearchTerms(ctx)
		})
		return map[string]bool{"deleted": true}, 200, e
	})
	for _, view := range []string{"overview", "contents", "sources", "search", "conversions"} {
		register("GET /api/admin/analytics/"+view, true, func(r *http.Request) (any, int, error) {
			v, e := s.Query(r.Context(), security.FromContext(r.Context()), view, r.URL.Query())
			return v, 200, e
		})
	}
}

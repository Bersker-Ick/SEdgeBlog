package analytics

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Service struct {
	DB       *database.Store
	Security *security.Service
	Content  *content.Service
	Options  Options
	mu       sync.Mutex
	limiter  map[string]rate
	salt     string
}
type Options struct{}
type rate struct {
	at    time.Time
	count int
}

func str(m map[string]any, k string) string { v, _ := m[k].(string); return v }
func obj(v any) map[string]any              { r, _ := v.(map[string]any); return r }
func arr(v any) []any                       { r, _ := v.([]any); return r }
func number(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}
func parse(schema string, v any) (map[string]any, error) {
	p, e := contracts.Parse(schema, v)
	if e != nil {
		return nil, e
	}
	return obj(contracts.Plain(p)), nil
}
func decode(s string) map[string]any {
	var v map[string]any
	_ = json.Unmarshal([]byte(s), &v)
	return v
}
func encode(v any) string    { b, _ := json.Marshal(v); return string(b) }
func day(t time.Time) string { return t.UTC().Format("2006-01-02") }
func (s *Service) state(ctx context.Context) (database.Row, map[string]any, error) {
	r, e := s.DB.One(ctx, "SELECT * FROM analytics_state WHERE id=1")
	if e != nil {
		return nil, nil, e
	}
	p, e := parse("AnalyticsSettingsSchema", decode(r.String("settings")))
	return r, p, e
}
func (s *Service) Settings(ctx context.Context) (map[string]any, error) {
	r, p, e := s.state(ctx)
	if e != nil {
		return nil, e
	}
	p["startedAt"], p["rawAvailableFrom"] = r["started_at"], r["raw_available_from"]
	return p, nil
}
func (s *Service) Public(ctx context.Context) (map[string]any, error) {
	r, p, e := s.state(ctx)
	if e != nil || p["enabled"] != true {
		return nil, e
	}
	site, e := s.DB.One(ctx, "SELECT value FROM settings WHERE id=1")
	if e != nil {
		return nil, e
	}
	cfg := decode(site.String("value"))
	u, e := url.Parse(str(cfg, "siteUrl"))
	if e != nil {
		return nil, e
	}
	origin := u.Scheme + "://" + u.Host
	base := str(cfg, "apiUrl")
	if base == "" {
		base = str(cfg, "siteUrl")
	}
	u, e = url.Parse(base)
	if e != nil {
		return nil, e
	}
	u.Path = "/api/analytics/events"
	u.RawQuery = ""
	u.Fragment = ""
	return map[string]any{"schemaVersion": 1, "enabled": true, "siteId": r.String("site_id"), "epoch": r.String("epoch"), "endpoint": u.String(), "allowedOrigins": []string{origin}, "estimateVisitors": p["estimateVisitors"], "recordSearchTerms": p["recordSearchTerms"], "respectPrivacy": p["respectPrivacy"]}, nil
}
func normalize(path string) string {
	p, e := url.PathUnescape(path)
	if e != nil {
		return ""
	}
	if p == "/" {
		return p
	}
	return strings.TrimRight(p, "/")
}
func (s *Service) PublicRoutes(ctx context.Context) (map[string]string, error) {
	rows, e := s.DB.Query(ctx, `SELECT DISTINCT r.bundle FROM releases r JOIN deployments d ON d.release_id=r.id WHERE d.state='succeeded' AND r.revoked=0 AND NOT EXISTS (SELECT 1 FROM deployments newer JOIN releases nr ON nr.id=newer.release_id WHERE newer.target=d.target AND newer.state='succeeded' AND nr.generation>r.generation)`)
	if e != nil {
		return nil, e
	}
	out := map[string]string{}
	for _, row := range rows {
		b := decode(row.String("bundle"))
		if b["preview"] == true {
			continue
		}
		cfg := obj(b["settings"])
		contents := arr(b["contents"])
		postCount := 0
		for _, p := range []string{"/", "/archives", "/tags", "/categories", "/search", "/404", "/ly"} {
			out[p] = ""
		}
		if obj(cfg["enhancements"])["safeLinks"] == true {
			out["/out"] = ""
		}
		for _, category := range contracts.CategoryEntries(contents, arr(cfg["categoryDefinitions"])) {
			out[normalize(str(category, "href"))] = ""
		}
		for _, v := range contents {
			c := obj(v)
			out[normalize(str(c, "path"))] = str(c, "id")
			if str(c, "kind") == "post" {
				postCount++
				for _, term := range arr(c["tags"]) {
					out[normalize(contracts.TaxonomyPath("tags", fmt.Sprint(term)))] = ""
				}
			}
		}
		pageSize := number(cfg["pageSize"])
		if pageSize <= 0 {
			return nil, errors.New("invalid published page size")
		}
		for p := 2; p <= (postCount+pageSize-1)/pageSize; p++ {
			out[fmt.Sprintf("/page/%d", p)] = ""
		}
		ext := obj(b["extensions"])
		for _, collection := range contracts.CollectionDefinitions(contents, ext, pageSize) {
			id := ""
			count := 0
			for _, v := range contents {
				c := obj(v)
				if str(c, "path") == str(collection, "containerPath") {
					id = str(c, "id")
				}
				if str(c, "kind") == str(collection, "contentKind") {
					count++
				}
			}
			if str(collection, "kind") == "feeds" {
				count = len(arr(ext["feeds"]))
			}
			size := number(collection["pageSize"])
			if size <= 0 {
				return nil, errors.New("invalid collection page size")
			}
			pages := (count + size - 1) / size
			if pages < 1 {
				pages = 1
			}
			path := str(collection, "path")
			out[normalize(path)] = id
			for page := 2; page <= pages; page++ {
				out[normalize(fmt.Sprintf("%s/page/%d", path, page))] = id
			}
		}

	}
	return out, nil
}
func sourceHost(v string) string {
	v = strings.TrimSuffix(strings.ToLower(v), ".")
	if v == "localhost" || !strings.Contains(v, ".") || len(v) > 253 || regexp.MustCompile(`^\d+[.:]`).MatchString(v) {
		return ""
	}
	return v
}
func hash(secret, value string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(value))
	return hex.EncodeToString(h.Sum(nil))
}

var unsafeTerm = regexp.MustCompile(`@|\d[\d\s+()-]{6,}|[A-Za-z0-9_=-]{24,}|https?://`)

func safeTerm(v string, enabled bool) string {
	if !enabled {
		return ""
	}
	v = strings.TrimSpace(v)
	if unsafeTerm.MatchString(v) {
		return ""
	}
	return v
}
func (s *Service) Collect(ctx context.Context, raw any) (map[string]int, error) {
	state, cfg, e := s.state(ctx)
	if e != nil {
		return nil, e
	}
	if cfg["enabled"] != true {
		return nil, apierr.New(403, "ANALYTICS_DISABLED", "访问统计未启用")
	}
	input, e := parse("AnalyticsBatchSchema", raw)
	if e != nil {
		return nil, e
	}
	if str(input, "siteId") != state.String("site_id") || str(input, "epoch") != state.String("epoch") {
		return nil, apierr.New(409, "ANALYTICS_EPOCH", "采集配置已更新")
	}
	routes, e := s.PublicRoutes(ctx)
	if e != nil {
		return nil, e
	}
	received := database.Now()
	date := received[:10]
	events := arr(input["events"])
	for _, v := range events {
		event := obj(v)
		path := normalize(str(event, "pagePath"))
		id, ok := routes[path]
		if !ok || (str(event, "contentId") != "" && str(event, "contentId") != id) {
			return nil, apierr.New(400, "ANALYTICS_PATH", "页面不在公开路由中")
		}
		when, e := time.Parse(time.RFC3339Nano, str(event, "occurredAt"))
		if e != nil || time.Since(when) > 10*time.Minute || time.Until(when) > 10*time.Minute {
			return nil, apierr.New(400, "ANALYTICS_TIME", "事件时间已过期")
		}
		event["path"], event["contentId"] = path, id
		if str(event, "eventType") == "search" {
			props := obj(event["properties"])
			props["term"] = safeTerm(str(props, "term"), cfg["recordSearchTerms"] == true)
		} else {
			event["properties"] = map[string]any{}
		}
	}
	accepted := 0
	e = s.DB.TryTx(ctx, func(ctx context.Context) error {
		// Recheck configuration under the writer to avoid collecting identifiers
		// immediately after an operator disabled them.
		current, live, e := s.state(ctx)
		if e != nil {
			return e
		}
		if current.String("epoch") != state.String("epoch") || live["enabled"] != true {
			return apierr.New(409, "ANALYTICS_EPOCH", "采集配置已更新")
		}
		count, e := s.DB.One(ctx, "SELECT accepted FROM analytics_collection_days WHERE day=?", date)
		if e != nil {
			return e
		}
		seen := map[string]bool{}
		fresh := []map[string]any{}
		for _, v := range events {
			event := obj(v)
			id := str(event, "eventId")
			if seen[id] {
				continue
			}
			seen[id] = true
			r, e := s.DB.One(ctx, "SELECT 1 FROM analytics_events WHERE epoch=? AND event_id=?", state.String("epoch"), id)
			if e != nil {
				return e
			}
			if r == nil {
				fresh = append(fresh, event)
			}
		}
		if count.Int("accepted")+int64(len(fresh)) > int64(number(live["dailyBudget"])) {
			return apierr.New(429, "ANALYTICS_BUDGET", "当日采集已达到限额")
		}
		for _, event := range fresh {
			var session, visitor any
			anonymize := func(purpose, value string) string {
				return hash(current.String("secret"), current.String("epoch")+"|"+date+"|"+purpose+"|"+value)
			}
			if v := str(event, "sessionId"); v != "" {
				session = anonymize("session", v)
			}
			if v := str(event, "visitorToken"); live["estimateVisitors"] == true && v != "" {
				visitor = anonymize("visitor", v)
			}
			if str(event, "eventType") == "search" && live["recordSearchTerms"] != true {
				obj(event["properties"])["term"] = ""
			}
			result, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO analytics_events(epoch,event_id,event_type,day,content_id,path,source,session_key,visitor_key,properties,received_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", current.String("epoch"), str(event, "eventId"), str(event, "eventType"), date, str(event, "contentId"), str(event, "path"), sourceHost(str(event, "referrerHost")), session, visitor, encode(event["properties"]), received)
			if e != nil {
				return e
			}
			n, e := result.RowsAffected()
			if e != nil {
				return e
			}
			accepted += int(n)
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO analytics_collection_days VALUES(?,?) ON CONFLICT(day) DO UPDATE SET accepted=accepted+excluded.accepted", date, accepted)
		return e
	})
	if errors.Is(e, database.ErrWriterBusy) {
		return nil, apierr.New(503, "ANALYTICS_BUSY", "采集暂忙")
	}
	return map[string]int{"accepted": accepted}, e
}
func randomSecret() string {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}

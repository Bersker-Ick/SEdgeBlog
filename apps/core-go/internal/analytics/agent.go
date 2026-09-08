package analytics

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"strings"
	"time"
)

// AgentQuery aggregates only permitted content before computing totals. It never
// exposes visitor/session identifiers, referrers or search terms.
func (s *Service) AgentQuery(ctx context.Context, p *security.Principal, days int, contentID string) (any, error) {
	p, err := s.Security.Authorize(ctx, p, "analytics.read", security.Resource{ContentID: contentID})
	if err != nil {
		return nil, err
	}
	if days < 1 || days > 90 {
		days = 30
	}
	to := day(time.Now())
	from := day(time.Now().Add(-time.Duration(days-1) * 24 * time.Hour))
	where := "day>=? AND day<=?"
	args := []any{from, to}
	if p.Role == "author" {
		where += " AND content_id IN(SELECT content_id FROM content_ownership WHERE account_id=?)"
		args = append(args, p.AccountID)
	}
	if p.AgentGrantID != "" {
		value, e := s.Security.AgentGrantFor(ctx, p)
		if e != nil {
			return nil, e
		}
		g := value.(*security.AgentGrant)
		switch g.ContentScope {
		case "own":
			where += " AND content_id IN(SELECT content_id FROM content_ownership WHERE account_id=?)"
			args = append(args, p.AccountID)
		case "selected":
			if len(g.ContentIDs) == 0 {
				where += " AND 0=1"
			} else {
				where += " AND content_id IN(" + strings.TrimRight(strings.Repeat("?,", len(g.ContentIDs)), ",") + ")"
				for _, id := range g.ContentIDs {
					args = append(args, id)
				}
			}
		}
	}
	if contentID != "" {
		where += " AND content_id=?"
		args = append(args, contentID)
	}
	trend, err := s.DB.Query(ctx, "SELECT day,event_type eventType,sum(count) count FROM analytics_daily WHERE "+where+" GROUP BY day,event_type ORDER BY day,event_type", args...)
	if err != nil {
		return nil, err
	}
	totals, err := s.DB.Query(ctx, "SELECT event_type eventType,sum(count) count FROM analytics_daily WHERE "+where+" GROUP BY event_type ORDER BY event_type", args...)
	if err != nil {
		return nil, err
	}
	contents, err := s.DB.Query(ctx, "SELECT content_id contentId,sum(count) views FROM analytics_daily WHERE "+where+" AND event_type='pageview' GROUP BY content_id ORDER BY views DESC,content_id LIMIT 100", args...)
	if err != nil {
		return nil, err
	}
	cfg, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"range": map[string]string{"from": from, "to": to}, "trend": trend, "totals": totals, "contents": contents, "collectionEnabled": cfg["enabled"], "startedAt": cfg["startedAt"], "rawAvailableFrom": cfg["rawAvailableFrom"], "contentLimit": 100}, nil
}

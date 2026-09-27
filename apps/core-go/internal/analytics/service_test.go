package analytics

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func setup(t *testing.T) (*Service, map[string]any) {
	t.Helper()
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "analytics.db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	s := &Service{DB: db}
	cfg, _ := parse("AnalyticsSettingsSchema", map[string]any{"enabled": true, "estimateVisitors": true, "recordSearchTerms": true})
	if _, e = db.Exec(ctx, "UPDATE analytics_state SET settings=? WHERE id=1", encode(cfg)); e != nil {
		t.Fatal(e)
	}
	bundle := map[string]any{"settings": map[string]any{"pageSize": 10}, "contents": []any{map[string]any{"id": database.MustID(), "kind": "post", "path": "/文章", "tags": []string{"Go 开发"}, "categories": []string{}}}}
	if _, e = db.Exec(ctx, "INSERT INTO releases(id,generation,bundle,created_at,state,targets) VALUES('release',1,?,?,'ready','[]')", encode(bundle), database.Now()); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "INSERT INTO deployments(id,release_id,target,generation,state) VALUES('deployment','release','test',1,'succeeded')"); e != nil {
		t.Fatal(e)
	}
	state, _, _ := s.state(ctx)
	return s, map[string]any{"siteId": state.String("site_id"), "epoch": state.String("epoch"), "events": []any{map[string]any{"schemaVersion": 1, "eventId": database.MustID(), "eventType": "pageview", "pagePath": "/%E6%96%87%E7%AB%A0", "occurredAt": database.Now(), "sessionId": database.MustID(), "visitorToken": database.MustID()}}}
}
func TestCollectAggregatePrivacyAndBackup(t *testing.T) {
	s, batch := setup(t)
	ctx := context.Background()
	out, e := s.Collect(ctx, batch)
	if e != nil || out["accepted"] != 1 {
		t.Fatal(out, e)
	}
	out, e = s.Collect(ctx, batch)
	if e != nil || out["accepted"] != 0 {
		t.Fatal(out, e)
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM analytics_events")
	if e != nil || len(rows) != 1 {
		t.Fatal(rows, e)
	}
	event := obj(arr(batch["events"])[0])
	state, _, _ := s.state(ctx)
	want := hash(state.String("secret"), state.String("epoch")+"|"+day(time.Now())+"|visitor|"+str(event, "visitorToken"))
	if rows[0].String("visitor_key") != want || rows[0].String("path") != "/文章" {
		t.Fatal(rows)
	}
	n, e := s.Aggregate(ctx, 500)
	if e != nil || n != 1 {
		t.Fatal(n, e)
	}
	n, e = s.Aggregate(ctx, 500)
	if e != nil || n != 0 {
		t.Fatal(n, e)
	}
	routes, e := s.PublicRoutes(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := routes["/tags/Go~20~开发"]; !ok {
		t.Fatal(routes)
	}
	if e = s.PrepareBackup(ctx, s.DB.Path, true); !errors.Is(e, errLiveSnapshot) {
		t.Fatal("live scrub accepted", e)
	}
	oldEpoch := state.String("epoch")
	if e = s.ResetAfterRestore(ctx); e != nil {
		t.Fatal(e)
	}
	state, _, _ = s.state(ctx)
	if state.String("epoch") == oldEpoch {
		t.Fatal("epoch unchanged")
	}
	r, e := s.DB.One(ctx, "SELECT count(*) n FROM analytics_events")
	if e != nil || r.Int("n") != 0 {
		t.Fatal(r, e)
	}
	r, e = s.DB.One(ctx, "SELECT sum(count) n FROM analytics_audience_history WHERE kind='visitor'")
	if e != nil || r.Int("n") != 1 {
		t.Fatal(r, e)
	}
	r, e = s.DB.One(ctx, "SELECT sum(count) n FROM analytics_daily")
	if e != nil || r.Int("n") != 1 {
		t.Fatal(r, e)
	}
}
func TestCollectDoesNotQueueBehindWriter(t *testing.T) {
	s, batch := setup(t)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.DB.Tx(context.Background(), func(context.Context) error { close(entered); <-release; return nil })
	}()
	<-entered
	start := time.Now()
	_, e := s.Collect(context.Background(), batch)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var public *apierr.Error
	if !errors.As(e, &public) || public.Code != "ANALYTICS_BUSY" || time.Since(start) > time.Second {
		t.Fatal(e, time.Since(start))
	}
}
func TestCollectionRejectionAndSearchScrubbing(t *testing.T) {
	s, batch := setup(t)
	ctx := context.Background()
	event := obj(arr(batch["events"])[0])
	event["pagePath"] = "/missing"
	if _, e := s.Collect(ctx, batch); e == nil {
		t.Fatal("unpublished route accepted")
	}
	event["pagePath"] = "/search"
	event["eventType"] = "search"
	event["properties"] = map[string]any{"resultCount": 0, "duration": "fast", "term": "reader@example.com"}
	if _, e := s.Collect(ctx, batch); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Aggregate(ctx, 500); e != nil {
		t.Fatal(e)
	}
	r, e := s.DB.One(ctx, "SELECT term,count FROM analytics_search_daily")
	if e != nil || r.String("term") != "" || r.Int("count") != 1 {
		t.Fatal(r, e)
	}
	event["eventId"] = database.MustID()
	event["occurredAt"] = time.Now().UTC().Add(-11 * time.Minute).Format(time.RFC3339Nano)
	if _, e = s.Collect(ctx, batch); e == nil {
		t.Fatal("stale event accepted")
	}
}

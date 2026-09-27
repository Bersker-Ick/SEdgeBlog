package extensions

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/notifications"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func fixture(t *testing.T) (*Service, *security.Principal) {
	t.Helper()
	ctx := context.Background()
	db, e := database.Open(filepath.Join(t.TempDir(), "extensions.db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	if _, e = db.Exec(ctx, "INSERT INTO admins VALUES('owner','disabled-synthetic-password')"); e != nil {
		t.Fatal(e)
	}
	sec, e := security.Register(http.NewServeMux(), db, security.Options{})
	if e != nil {
		t.Fatal(e)
	}
	owner, e := sec.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	s := &Service{DB: db, Security: sec, Content: &content.Service{DB: db, Parse: contracts.ParseObject}, Mailer: &notifications.Service{DB: db, Options: notifications.Options{Host: "smtp.example.org", Port: 465, Secure: true, From: "sender@example.org"}}, Options: Options{AIAPIKey: "synthetic-key"}}
	return s, owner
}
func enable(t *testing.T, s *Service, id string, settings map[string]any) {
	t.Helper()
	if settings == nil {
		settings = map[string]any{}
	}
	p, e := s.Plugin(context.Background(), id)
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.UpdatePlugin(context.Background(), id, map[string]any{"baseRevision": p.Revision, "enabled": true, "settings": settings})
	if e != nil {
		t.Fatal(e)
	}
}
func TestFeedWorkerRechecksSourceAndIdentity(t *testing.T) {
	ctx := context.Background()
	s, actor := fixture(t)
	enable(t, s, "feeds", nil)
	feed, e := s.SaveFeed(ctx, map[string]any{"title": "Friend", "url": "https://example.org/feed", "enabled": true}, "")
	if e != nil {
		t.Fatal(e)
	}
	job, e := s.QueueFeed(ctx, feed.String("id"), Identity{Actor: actor})
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	s.Options.Request = func(ctx context.Context, input string, o RequestOptions) (*Response, error) {
		calls++
		if _, e := s.SaveFeed(ctx, map[string]any{"baseRevision": feed.Int("revision"), "title": "Changed", "url": "https://example.org/new", "enabled": true}, feed.String("id")); e != nil {
			t.Fatal(e)
		}
		return &Response{Status: 200, URL: input, Body: `<rss><channel><item><title>Hello</title><link>/post</link></item></channel></rss>`}, nil
	}
	ran, e := s.RunOne(ctx, "worker", nil)
	if e != nil || !ran || calls != 1 {
		t.Fatal(ran, e, calls)
	}
	r, e := s.JobDetail(ctx, job["jobId"])
	if e != nil || r.String("state") != "failed" {
		t.Fatal(r, e)
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM feed_entries")
	if e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	s.Options.Request = func(ctx context.Context, input string, o RequestOptions) (*Response, error) {
		calls++
		return &Response{Status: 200, URL: input, Body: `<feed><entry><id>item</id><title>Title</title><link href="/post"/></entry></feed>`}, nil
	}
	job, e = s.QueueFeed(ctx, feed.String("id"), Identity{Actor: actor})
	if e != nil {
		t.Fatal(e)
	}
	ran, e = s.RunOne(ctx, "worker", nil)
	if e != nil || !ran {
		t.Fatal(ran, e)
	}
	r, e = s.JobDetail(ctx, job["jobId"])
	if e != nil || r.String("state") != "succeeded" {
		t.Fatal(r, e)
	}
	frozen, e := s.Freeze(ctx)
	if e != nil || len(arr(frozen["feeds"])) != 1 {
		t.Fatal(frozen, e)
	}
}
func TestExpiredExtensionLeaseBlocksStaleResult(t *testing.T) {
	ctx := context.Background()
	s, actor := fixture(t)
	enable(t, s, "feeds", nil)
	feed, err := s.SaveFeed(ctx, map[string]any{"title": "Friend", "url": "https://example.org/feed", "enabled": true}, "")
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.QueueFeed(ctx, feed.String("id"), Identity{Actor: actor})
	if err != nil {
		t.Fatal(err)
	}
	s.Options.Request = func(ctx context.Context, input string, _ RequestOptions) (*Response, error) {
		if _, err := s.DB.Exec(ctx, "UPDATE extension_jobs SET lease_until=0 WHERE id=?", job["jobId"]); err != nil {
			return nil, err
		}
		return &Response{Status: 200, URL: input, Body: `<rss><channel><item><title>Hello</title><link>/post</link></item></channel></rss>`}, nil
	}
	ran, err := s.RunOne(ctx, "worker", nil)
	if err != nil || !ran {
		t.Fatal(ran, err)
	}
	detail, err := s.JobDetail(ctx, job["jobId"])
	if err != nil || detail.String("state") != "running" {
		t.Fatal(detail, err)
	}
	rows, err := s.DB.Query(ctx, "SELECT * FROM feed_entries")
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestSummaryConflictRetainsResultAndAvoidsDuplicateProviderCall(t *testing.T) {
	ctx := context.Background()
	s, actor := fixture(t)
	enable(t, s, "ai", map[string]any{"endpoint": "https://example.org/chat", "model": "example"})
	c, e := s.Content.Save(ctx, map[string]any{"title": "Title", "path": "/post", "body": "Original"}, "", actor.AccountID)
	if e != nil {
		t.Fatal(e)
	}
	job, e := s.QueueSummary(ctx, c.ID, c.Revision, actor)
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	s.Options.Request = func(ctx context.Context, input string, o RequestOptions) (*Response, error) {
		calls++
		if o.Method != "POST" || o.Headers.Get("Authorization") != "Bearer synthetic-key" {
			t.Fatal(o.Method)
		}
		_, e := s.Content.Save(ctx, map[string]any{"title": "Title", "path": "/post", "body": "Changed", "baseRevision": c.Revision}, c.ID, actor.AccountID)
		if e != nil {
			t.Fatal(e)
		}
		return &Response{Status: 200, Body: `{"choices":[{"message":{"content":"Generated summary"}}]}`}, nil
	}
	ran, e := s.RunOne(ctx, "worker", nil)
	if e != nil || !ran {
		t.Fatal(ran, e)
	}
	r, e := s.JobDetail(ctx, job["jobId"])
	if e != nil || r.String("state") != "failed" || str(obj(r["result"]), "summary") != "Generated summary" {
		t.Fatal(r, e)
	}
	if _, e = s.Retry(ctx, job["jobId"], actor); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RunOne(ctx, "worker", nil); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatal("provider repeated", calls)
	}
}
func TestSubscriptionIdempotencyTokenAndUnknownDelivery(t *testing.T) {
	ctx := context.Background()
	s, actor := fixture(t)
	enable(t, s, "mail", map[string]any{"from": "sender@example.org"})
	input := map[string]any{"email": "Reader@example.org", "operationId": database.MustID(), "attribution": map[string]any{"arbitrary": true}}
	if _, e := s.Subscribe(ctx, input); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Subscribe(ctx, input); e != nil {
		t.Fatal(e)
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM extension_jobs")
	if e != nil || len(rows) != 1 {
		t.Fatal(rows, e)
	}
	payload := decode(rows[0].String("payload"))
	parts := strings.Split(str(payload, "text"), "\n")
	u, e := url.Parse(parts[1])
	if e != nil {
		t.Fatal(e)
	}
	token := u.Query().Get("token")
	if len(token) != 43 {
		t.Fatal("invalid generated token")
	}
	calls := 0
	s.Mailer.SendMail = func(context.Context, notifications.Message) error { calls++; return errors.New("lost receipt") }
	ran, e := s.RunOne(ctx, "worker", nil)
	if e != nil || !ran {
		t.Fatal(ran, e)
	}
	r, e := s.JobDetail(ctx, rows[0].String("id"))
	if e != nil || r.String("state") != "unknown" {
		t.Fatal(r, e)
	}
	if _, e = s.Retry(ctx, r.String("id"), actor); e == nil {
		t.Fatal("unknown mail retried")
	}
	if _, e = s.RunOne(ctx, "worker", nil); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	if _, e = s.ConsumeToken(ctx, token, "confirm"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ConsumeToken(ctx, token, "confirm"); e == nil {
		t.Fatal("token reused")
	}
	subscribers, e := s.ListSubscribers(ctx)
	if e != nil || len(subscribers) != 1 || subscribers[0].String("maskedEmail") != "r***@example.org" || subscribers[0]["email"] != nil {
		t.Fatal(subscribers, e)
	}
	if e = s.ResetAfterRestore(ctx); e != nil {
		t.Fatal(e)
	}
	r, e = s.DB.One(ctx, "SELECT count(*) n FROM subscription_tokens")
	if e != nil || r.Int("n") != 0 {
		t.Fatal(r, e)
	}
}
func TestExpiredMailLeaseBecomesUnknownAndTaskActorRevoked(t *testing.T) {
	ctx := context.Background()
	s, actor := fixture(t)
	enable(t, s, "feeds", nil)
	feed, e := s.SaveFeed(ctx, map[string]any{"title": "Friend", "url": "https://example.org/feed", "enabled": true}, "")
	if e != nil {
		t.Fatal(e)
	}
	job, e := s.QueueFeed(ctx, feed.String("id"), Identity{Actor: actor})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?", actor.AccountID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.validate(ctx, job["jobId"], "feed-scheduler"); e == nil {
		t.Fatal("stale actor accepted")
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO extension_jobs(id,plugin_id,kind,idempotency_key,payload,created_at,state,lease_owner,lease_until) VALUES('crashed','mail','mail.confirm','crashed','{}',?,'running','old',?)", database.Now(), time.Now().Add(-time.Minute).UnixMilli()); e != nil {
		t.Fatal(e)
	}
	s.Options.Request = func(context.Context, string, RequestOptions) (*Response, error) { return nil, networkError() }
	if _, e = s.RunOne(ctx, "new", nil); e != nil {
		t.Fatal(e)
	}
	r, e := s.JobDetail(ctx, "crashed")
	if e != nil || r.String("state") != "unknown" {
		t.Fatal(r, e)
	}
}

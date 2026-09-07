package httpapi

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDisconnectedHTTPPreviewPersistsImmediateCleanup(t *testing.T) {
	app, token, csrf := themeHTTPFixture(t)
	received := make(chan struct{}, 1)
	release := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, e := io.Copy(io.Discard, r.Body); e != nil {
			return
		}
		received <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
		w.WriteHeader(503)
	}))
	defer receiver.Close()
	defer close(release)
	client, e := executor.New(executor.Options{URL: receiver.URL, InstanceID: "preview-test", Token: strings.Repeat("t", 32)})
	if e != nil {
		t.Fatal(e)
	}
	app.options.Executors = &executor.Manager{DB: app.DB, Root: t.TempDir(), Bindings: map[string]executor.TemplateBinding{"render": {Client: client, ExecutorDigest: strings.Repeat("a", 64), ResourceRevision: strings.Repeat("b", 64), MaxInputBytes: 1 << 20, MaxOutputBytes: 1 << 20}}}
	core := httptest.NewServer(app.Handler())
	defer core.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, e := http.NewRequestWithContext(ctx, "POST", core.URL+"/api/admin/preview", strings.NewReader(`{"body":"# private input","format":"markdown"}`))
	if e != nil {
		t.Fatal(e)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", csrf)
	request.AddCookie(&http.Cookie{Name: "sedge_session", Value: token})
	finished := make(chan error, 1)
	go func() {
		response, e := http.DefaultClient.Do(request)
		if response != nil {
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}
		finished <- e
	}()
	select {
	case <-received:
	case e := <-finished:
		t.Fatal("preview returned before executor input", e)
	case <-time.After(3 * time.Second):
		t.Fatal("preview input timeout")
	}
	before, e := app.DB.One(context.Background(), "SELECT eligible_after FROM go_executor_disposals")
	if e != nil || before == nil || before.Int("eligible_after") <= time.Now().UnixMilli() {
		t.Fatal("live request lacked recovery deadline", before, e)
	}
	cancel()
	select {
	case e := <-finished:
		if e == nil {
			t.Fatal("cancelled HTTP request succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP request did not cancel")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		row, e := app.DB.One(context.Background(), "SELECT eligible_after FROM go_executor_disposals")
		if e != nil {
			t.Fatal(e)
		}
		if row != nil && row.Int("eligible_after") <= time.Now().UnixMilli() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("disconnected preview retained only the original long deadline")
}

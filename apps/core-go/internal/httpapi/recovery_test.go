package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHandlerPanicBecomesStructuredInternalError(t *testing.T) {
	app := limitsApp(t, Options{})
	app.mux.HandleFunc("GET /api/panic-probe", func(w http.ResponseWriter, r *http.Request) {
		panic("synthetic handler failure with secret-token-value")
	})
	recorder := httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/api/panic-probe", nil))
	if recorder.Code != 500 {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if !strings.Contains(body, `"code":"INTERNAL"`) || !strings.Contains(body, `"error"`) {
		t.Fatal("panic did not use the shared error envelope", body)
	}
	if strings.Contains(body, "secret-token-value") || strings.Contains(body, "goroutine") {
		t.Fatal("panic detail leaked to the client", body)
	}
	if recorder.Header().Get("X-Request-Id") == "" {
		t.Fatal("missing request id for log correlation")
	}
	// The process stays usable: the next request is served normally.
	recorder = httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/health", nil))
	if recorder.Code != 200 {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
}

func TestAllowedOriginsCacheFailsClosedAndFollowsSettingsWrites(t *testing.T) {
	app := limitsApp(t, Options{AllowedOrigins: []string{"http://localhost", "", "null"}})
	ctx := context.Background()
	allowed := app.allowedOrigins(ctx)
	if !allowed["http://localhost"] || !allowed["http://localhost:4321"] || len(allowed) != 2 {
		t.Fatal("configured and site origins missing", allowed)
	}
	if _, e := app.DB.Exec(ctx, "UPDATE settings SET value=? WHERE id=1", `{"title":"t","description":"d","author":"a","siteUrl":"https://moved.example","apiUrl":"https://api.moved.example","accent":"#236957","avatar":"","navigation":[],"footer":"f","pageSize":10}`); e != nil {
		t.Fatal(e)
	}
	if again := app.allowedOrigins(ctx); !again["http://localhost:4321"] {
		t.Fatal("cache did not hold its window", again)
	}
	app.invalidateAllowedOrigins()
	after := app.allowedOrigins(ctx)
	if !after["https://moved.example"] || after["http://localhost:4321"] {
		t.Fatal("settings write did not refresh allowed origins", after)
	}
	if _, e := app.DB.Exec(ctx, "UPDATE settings SET value=? WHERE id=1", "not-json"); e != nil {
		t.Fatal(e)
	}
	app.invalidateAllowedOrigins()
	broken := app.allowedOrigins(ctx)
	if len(broken) != 1 || !broken["http://localhost"] {
		t.Fatal("unreadable settings must not allow a derived origin", broken)
	}
	app.originMu.Lock()
	until := app.allowedCachedUntil
	app.originMu.Unlock()
	if !until.After(time.Now()) {
		t.Fatal("cache window missing")
	}
}

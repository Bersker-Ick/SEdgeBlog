package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func TestAdminHEADRetainsGETAuthorizationAndDownloadMetadata(t *testing.T) {
	app, token, _ := themeHTTPFixture(t)
	backup := []byte("synthetic backup contents")
	path := filepath.Join(t.TempDir(), "backup.sqlite")
	if e := os.WriteFile(path, backup, 0600); e != nil {
		t.Fatal(e)
	}
	id := database.MustID()
	if _, e := app.DB.Exec(context.Background(), "INSERT INTO backups VALUES(?,?,?,?)", id, path, database.Now(), len(backup)); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	for _, route := range []string{"/api/admin/writing/settings", "/api/admin/backups/" + id} {
		var getLength int64
		for _, method := range []string{"GET", "HEAD"} {
			r, _ := http.NewRequest(method, server.URL+route, nil)
			r.AddCookie(&http.Cookie{Name: "sedge_session", Value: token})
			response, e := server.Client().Do(r)
			if e != nil {
				t.Fatal(e)
			}
			body, e := io.ReadAll(response.Body)
			response.Body.Close()
			if e != nil {
				t.Fatal(e)
			}
			if response.StatusCode != 200 {
				t.Fatalf("%s %s: %d %s", method, route, response.StatusCode, body)
			}
			if method == "GET" {
				getLength = response.ContentLength
			} else if len(body) != 0 {
				t.Fatal("HEAD returned a body")
			}
			if strings.Contains(route, "backups") && (response.ContentLength != int64(len(backup)) || response.Header.Get("Content-Disposition") == "") {
				t.Fatal("download metadata lost", response.Header)
			}
			if method == "HEAD" && response.ContentLength != getLength {
				t.Fatal("HEAD length differs from GET", response.ContentLength, getLength)
			}
		}
	}
	if w := themeCall(app, "", "", "HEAD", "/api/admin/backups/"+id, nil); w.Code != 401 {
		t.Fatal("HEAD bypassed authentication", w.Code)
	}
	if _, e := app.DB.Exec(context.Background(), "UPDATE account_profiles SET role='author'"); e != nil {
		t.Fatal(e)
	}
	if w := themeCall(app, token, "", "HEAD", "/api/admin/backups/"+id, nil); w.Code != 403 {
		t.Fatal("HEAD bypassed GET permission", w.Code, w.Body.String())
	}
}

func TestWritingPluginSummaryIsAvailableToAuthorsWithoutSettingsAccess(t *testing.T) {
	app, token, _ := themeHTTPFixture(t)
	ctx := context.Background()
	if _, e := app.DB.Exec(ctx, "UPDATE account_profiles SET role='author'; UPDATE plugins SET enabled=1 WHERE id='moments'"); e != nil {
		t.Fatal(e)
	}
	if w := themeCall(app, "", "", "GET", "/api/admin/writing/plugins", nil); w.Code != 401 {
		t.Fatal("anonymous summary", w.Code)
	}
	if w := themeCall(app, token, "", "GET", "/api/admin/plugins", nil); w.Code != 403 {
		t.Fatal("author entered plugin settings", w.Code)
	}
	w := themeCall(app, token, "", "GET", "/api/admin/writing/plugins", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var response struct {
		Data []map[string]any `json:"data"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &response); e != nil {
		t.Fatal(e)
	}
	if len(response.Data) == 0 {
		t.Fatal("missing writing plugins")
	}
	found := false
	for _, plugin := range response.Data {
		if len(plugin) != 3 {
			t.Fatal("summary leaked settings or omitted fields", plugin)
		}
		if _, ok := plugin["enabled"].(bool); !ok {
			t.Fatal("enabled must be boolean")
		}
		if _, ok := plugin["configured"].(bool); !ok {
			t.Fatal("configured must be boolean")
		}
		if plugin["id"] == "moments" {
			found = true
			if plugin["enabled"] != true {
				t.Fatal("summary ignored enabled state")
			}
		}
	}
	if !found {
		t.Fatal("moments missing")
	}
}

func TestSubscriptionFormsAcceptOnlyMatchingOriginAndConsumeTokens(t *testing.T) {
	app, _, _ := themeHTTPFixture(t)
	ctx := context.Background()
	if _, e := app.DB.Exec(ctx, "UPDATE plugins SET enabled=1 WHERE id='mail'"); e != nil {
		t.Fatal(e)
	}
	for _, purpose := range []string{"confirm", "unsubscribe"} {
		t.Run(purpose, func(t *testing.T) {
			id, token := database.MustID(), strings.Repeat("a", 43)
			if purpose == "unsubscribe" {
				token = strings.Repeat("b", 43)
			}
			if _, e := app.DB.Exec(ctx, "INSERT INTO subscribers VALUES(?,?,'pending',?,NULL)", id, id+"@example.test", database.Now()); e != nil {
				t.Fatal(e)
			}
			if _, e := app.DB.Exec(ctx, "INSERT INTO subscription_tokens VALUES(?,?,?,?)", cryptox.SHA256(token), id, purpose, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)); e != nil {
				t.Fatal(e)
			}
			path := "https://api.example.test/api/public/subscriptions/" + purpose
			get := httptest.NewRequest("GET", path+"?token="+token, nil)
			w := httptest.NewRecorder()
			app.Handler().ServeHTTP(w, get)
			if w.Code != 200 || !strings.Contains(w.Body.String(), `<form method="post">`) {
				t.Fatal("confirmation form missing", w.Code, w.Body.String())
			}
			for _, origin := range []string{"https://evil.example.test", "http://api.example.test", "https://api.example.test:8443", "http://example.preview.localhost:4372"} {
				r := httptest.NewRequest("POST", path, strings.NewReader(url.Values{"token": {token}}.Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.Header.Set("Origin", origin)
				w := httptest.NewRecorder()
				app.Handler().ServeHTTP(w, r)
				if w.Code != 403 || !strings.Contains(w.Body.String(), "ORIGIN_DENIED") {
					t.Fatal("foreign origin accepted", origin, w.Code, w.Body.String())
				}
			}
			r := httptest.NewRequest("POST", path, strings.NewReader(url.Values{"token": {token}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "https://api.example.test")
			w = httptest.NewRecorder()
			app.Handler().ServeHTTP(w, r)
			if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
				t.Fatal("same-origin form failed", w.Code, w.Body.String())
			}
			row, e := app.DB.One(ctx, "SELECT state FROM subscribers WHERE id=?", id)
			if e != nil {
				t.Fatal(e)
			}
			expected := "confirmed"
			if purpose == "unsubscribe" {
				expected = "unsubscribed"
			}
			if row.String("state") != expected {
				t.Fatal("token action did not commit", row)
			}
			row, e = app.DB.One(ctx, "SELECT count(*) n FROM subscription_tokens WHERE subscriber_id=?", id)
			if e != nil || row.Int("n") != 0 {
				t.Fatal("token not consumed", row, e)
			}
		})
	}
	// The same-origin exception must not weaken unrelated state-changing routes.
	r := httptest.NewRequest("POST", "https://api.example.test/api/admin/writing/save", strings.NewReader("{}"))
	r.Header.Set("Origin", "https://api.example.test")
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "ORIGIN_DENIED") {
		t.Fatal("subscription exception escaped its route", w.Code, w.Body.String())
	}
}

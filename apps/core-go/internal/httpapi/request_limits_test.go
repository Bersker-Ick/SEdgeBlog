package httpapi

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func limitsApp(t *testing.T, options Options) *App {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "test.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	app, e := New(db, options)
	if e != nil {
		t.Fatal(e)
	}
	return app
}
func TestRequestAdmissionDoesNotBufferStreamingResponses(t *testing.T) {
	app := limitsApp(t, Options{MaxRequests: 1, RequestTimeout: 5 * time.Second})
	release := make(chan struct{})
	app.mux.HandleFunc("GET /stream-test", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "last\n")
	})
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	res, e := http.Get(server.URL + "/stream-test")
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	first := make([]byte, 6)
	if _, e = io.ReadFull(res.Body, first); e != nil || string(first) != "first\n" {
		t.Fatal(e, string(first))
	}
	busy, e := http.Get(server.URL + "/health")
	if e != nil {
		t.Fatal(e)
	}
	bytes, _ := io.ReadAll(busy.Body)
	busy.Body.Close()
	if busy.StatusCode != 503 || busy.Header.Get("Retry-After") != "1" || !strings.Contains(string(bytes), "SERVER_BUSY") {
		t.Fatal(busy.StatusCode, string(bytes))
	}
	close(release)
	bytes, e = io.ReadAll(res.Body)
	if e != nil || string(bytes) != "last\n" {
		t.Fatal(e, string(bytes))
	}
	if app.metrics.rejected.Load() != 1 {
		t.Fatal("missing admission metric")
	}
}
func TestRequestDeadlineCancelsHandlerAndReleasesAdmission(t *testing.T) {
	app := limitsApp(t, Options{MaxRequests: 1, RequestTimeout: 30 * time.Millisecond})
	app.route("GET /deadline-test", false, func(r *http.Request) (response, error) { <-r.Context().Done(); return response{}, r.Context().Err() })
	recorder := httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/deadline-test", nil))
	if recorder.Code != 504 || !strings.Contains(recorder.Body.String(), "REQUEST_TIMEOUT") {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
	if app.metrics.active.Load() != 0 || app.metrics.timedOut.Load() != 1 || len(app.requestSlots) != 0 {
		t.Fatal("request quota was not released")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder = httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/health", nil).WithContext(ctx))
	if len(app.requestSlots) != 0 {
		t.Fatal("cancelled request leaked quota")
	}
}
func TestMetricsRequiresAnAdministrativeSession(t *testing.T) {
	app := limitsApp(t, Options{})
	recorder := httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/api/admin/metrics", nil))
	if recorder.Code != 401 {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
}

func TestSocketDeadlineSurvivesUnreadBodyDrainAndBusyResponse(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprint(busy), func(t *testing.T) {
			app := limitsApp(t, Options{MaxRequests: 1, RequestTimeout: 50 * time.Millisecond})
			if busy {
				app.requestSlots <- struct{}{}
				defer func() { <-app.requestSlots }()
			}
			server := httptest.NewServer(app.Handler())
			defer server.Close()
			connection, e := net.Dial("tcp", server.Listener.Addr().String())
			if e != nil {
				t.Fatal(e)
			}
			defer connection.Close()
			connection.SetDeadline(time.Now().Add(time.Second))
			if _, e = io.WriteString(connection, "GET /health HTTP/1.1\r\nHost: localhost\r\nContent-Length: 10\r\n\r\nx"); e != nil {
				t.Fatal(e)
			}
			reply, e := http.ReadResponse(bufio.NewReader(connection), nil)
			if e != nil {
				t.Fatal("handler returned but unread body drain outlived socket deadline", e)
			}
			defer reply.Body.Close()
			expected := 200
			if busy {
				expected = 503
			}
			if reply.StatusCode != expected {
				t.Fatal(reply.StatusCode)
			}
		})
	}
}

package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/interactions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func readInput(r *http.Request) (any, error) {
	raw, e := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024+1))
	if e != nil {
		return nil, e
	}
	if len(raw) > 2*1024*1024 {
		return nil, apierr.New(413, "TOO_LARGE", "请求内容过大")
	}
	return contracts.DecodeJSON(raw)
}
func clientIP(r *http.Request) string {
	host, _, e := net.SplitHostPort(r.RemoteAddr)
	if e != nil {
		return r.RemoteAddr
	}
	return host
}
func (s *Service) rate(ctx context.Context, key string, limit, seconds int64) error {
	return (&interactions.Service{DB: s.DB}).RateLimit(ctx, key, limit, seconds)
}
func (s *Service) RegisterRoutes(register func(string, bool, func(*http.Request) (any, int, error))) {
	// Existing route capability checks happen in the parent HTTP layer; mutation
	// authorization is repeated under the writer to close revoke/write races.
	add := func(pattern string, fn func(*http.Request) (any, int, error)) {
		register(pattern, true, func(r *http.Request) (any, int, error) {
			if strings.HasPrefix(pattern, "GET ") {
				return fn(r)
			}
			// Finish bounded request-body IO before acquiring the shared writer.
			if r.Body != nil {
				body, e := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024+1))
				if e != nil {
					return nil, 0, e
				}
				if len(body) > 2*1024*1024 {
					return nil, 0, apierr.New(413, "TOO_LARGE", "请求内容过大")
				}
				r.Body = io.NopCloser(strings.NewReader(string(body)))
			}
			var out any
			status := 200
			e := s.DB.Tx(r.Context(), func(ctx context.Context) error {
				if _, e := s.Security.Authorize(ctx, security.FromContext(r.Context()), "settings.manage", security.Resource{}); e != nil {
					return e
				}
				var e error
				out, status, e = fn(r.WithContext(ctx))
				return e
			})
			return out, status, e
		})
	}
	add("GET /api/admin/plugins", func(r *http.Request) (any, int, error) { v, e := s.ListPlugins(r.Context()); return v, 200, e })
	add("PUT /api/admin/plugins/{id}", func(r *http.Request) (any, int, error) {
		v, e := readInput(r)
		if e != nil {
			return nil, 0, e
		}
		out, e := s.UpdatePlugin(r.Context(), r.PathValue("id"), v)
		return out, 200, e
	})
	add("GET /api/admin/feeds", func(r *http.Request) (any, int, error) { v, e := s.ListFeeds(r.Context()); return v, 200, e })
	for _, method := range []string{"POST", "PUT"} {
		pattern := method + " /api/admin/feeds"
		if method == "PUT" {
			pattern += "/{id}"
		}
		add(pattern, func(r *http.Request) (any, int, error) {
			v, e := readInput(r)
			if e != nil {
				return nil, 0, e
			}
			out, e := s.SaveFeed(r.Context(), v, r.PathValue("id"))
			status := 200
			if r.Method == "POST" {
				status = 201
			}
			return out, status, e
		})
	}
	add("DELETE /api/admin/feeds/{id}", func(r *http.Request) (any, int, error) {
		e := s.DeleteFeed(r.Context(), r.PathValue("id"))
		return map[string]bool{"ok": true}, 200, e
	})
	add("POST /api/admin/feeds/{id}/refresh", func(r *http.Request) (any, int, error) {
		out, e := s.QueueFeed(r.Context(), r.PathValue("id"), Identity{Actor: security.FromContext(r.Context())})
		return out, 202, e
	})
	add("GET /api/admin/extension-jobs", func(r *http.Request) (any, int, error) { out, e := s.ListJobs(r.Context()); return out, 200, e })
	add("GET /api/admin/extension-jobs/{id}", func(r *http.Request) (any, int, error) {
		out, e := s.JobDetail(r.Context(), r.PathValue("id"))
		return out, 200, e
	})
	add("POST /api/admin/extension-jobs/{id}/retry", func(r *http.Request) (any, int, error) {
		out, e := s.Retry(r.Context(), r.PathValue("id"), security.FromContext(r.Context()))
		return out, 202, e
	})
	add("POST /api/admin/contents/{id}/summarize", func(r *http.Request) (any, int, error) {
		v, e := readInput(r)
		if e != nil {
			return nil, 0, e
		}
		input, e := parse("SummaryInputSchema", v)
		if e != nil {
			return nil, 0, e
		}
		out, e := s.QueueSummary(r.Context(), r.PathValue("id"), number(input["revision"]), security.FromContext(r.Context()))
		return out, 202, e
	})
	add("GET /api/admin/subscribers", func(r *http.Request) (any, int, error) { out, e := s.ListSubscribers(r.Context()); return out, 200, e })
	register("POST /api/public/subscriptions", false, func(r *http.Request) (any, int, error) {
		if e := s.rate(r.Context(), "subscribe-ip:"+digest(clientIP(r)), 20, 3600); e != nil {
			return nil, 0, e
		}
		raw, e := readInput(r)
		if e != nil {
			return nil, 0, e
		}
		if email, ok := contracts.Get(raw, "email").(string); ok {
			if e = s.rate(r.Context(), "subscribe-email:"+digest(strings.ToLower(strings.TrimSpace(email))), 5, 86400); e != nil {
				return nil, 0, e
			}
		}
		out, e := s.Subscribe(r.Context(), raw)
		return out, 202, e
	})
}

var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func documentError(w http.ResponseWriter, e error) {
	status, code, message := 500, "INTERNAL", "请求未完成，请稍后重试"
	var public interface {
		HTTPStatus() int
		ErrorCode() string
		Error() string
	}
	if errors.As(e, &public) {
		status, code, message = public.HTTPStatus(), public.ErrorCode(), public.Error()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func (s *Service) RegisterDocuments(mux *http.ServeMux) {
	for _, purpose := range []string{"confirm", "unsubscribe"} {
		path := "/api/public/subscriptions/" + purpose
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			token := r.URL.Query().Get("token")
			if !tokenPattern.MatchString(token) {
				documentError(w, apierr.New(400, "VALIDATION", "链接无效"))
				return
			}
			label := "确认订阅"
			if purpose == "unsubscribe" {
				label = "确认退订"
			}
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title><body style="font:18px system-ui;max-width:36rem;margin:4rem auto;padding:1rem"><h1>%s</h1><form method="post"><input type="hidden" name="token" value="%s"><button type="submit">%s</button></form></body></html>`, label, label, html.EscapeString(token), label)
		})
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Cache-Control", "no-store")
			if e := s.rate(r.Context(), "subscription-token:"+digest(clientIP(r)), 60, 3600); e != nil {
				documentError(w, e)
				return
			}
			jsonBody := strings.Contains(r.Header.Get("Content-Type"), "application/json")
			token := ""
			if jsonBody {
				v, e := readInput(r)
				if e != nil {
					documentError(w, e)
					return
				}
				token, _ = contracts.Get(v, "token").(string)
			} else {
				r.Body = http.MaxBytesReader(w, r.Body, 8192)
				if e := r.ParseForm(); e != nil {
					documentError(w, apierr.New(400, "VALIDATION", "链接无效"))
					return
				}
				token = r.PostForm.Get("token")
			}
			if !tokenPattern.MatchString(token) {
				documentError(w, apierr.New(400, "VALIDATION", "链接无效"))
				return
			}
			out, e := s.ConsumeToken(r.Context(), token, purpose)
			if e != nil {
				documentError(w, e)
				return
			}
			if jsonBody {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
			} else {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>订阅设置</title><body><p>%s</p></body></html>`, html.EscapeString(out["message"]))
			}
		})
	}
}

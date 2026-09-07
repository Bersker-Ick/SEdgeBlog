package httpapi

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
)

type requestMetrics struct {
	total    atomic.Int64
	active   atomic.Int64
	rejected atomic.Int64
	timedOut atomic.Int64
}

// Bound admission without buffering responses or spawning uncancellable handlers.
// Database and executor operations observe the request deadline; socket deadlines
// also bound clients that stop reading or writing a streaming body.
func (a *App) requestBounds(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), a.options.RequestTimeout)
		defer cancel()
		deadline, _ := ctx.Deadline()
		control := http.NewResponseController(w)
		_ = control.SetReadDeadline(deadline)
		_ = control.SetWriteDeadline(deadline.Add(time.Second))
		a.metrics.total.Add(1)
		select {
		case a.requestSlots <- struct{}{}:
		default:
			a.metrics.rejected.Add(1)
			w.Header().Set("Retry-After", "1")
			writeError(w, apierr.New(503, "SERVER_BUSY", "服务器正在处理其他请求，请稍后重试"))
			return
		}
		a.metrics.active.Add(1)
		defer func() { <-a.requestSlots; a.metrics.active.Add(-1) }()

		defer func() {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				a.metrics.timedOut.Add(1)
			}
		}()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *App) registerMetrics() {
	a.route("GET /api/admin/metrics", true, func(r *http.Request) (response, error) {
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		return response{Data: map[string]any{
			"requestsTotal":    a.metrics.total.Load(),
			"requestsActive":   a.metrics.active.Load(),
			"requestsRejected": a.metrics.rejected.Load(),
			"requestsTimedOut": a.metrics.timedOut.Load(),
			"goHeapBytes":      memory.HeapAlloc,
			"goGoroutines":     runtime.NumGoroutine(),
		}}, nil
	})
}

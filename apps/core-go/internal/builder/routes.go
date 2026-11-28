package builder

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

const maxBuilderJSON = 64 << 10

// Handler mounts the device-facing channel. It deliberately bypasses the admin
// session middleware: a device authenticates with a bearer token only and can
// never reach a management route.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/builder/v1/pair", s.handlePair)
	mux.HandleFunc("POST /api/builder/v1/heartbeat", s.handleHeartbeat)
	mux.HandleFunc("POST /api/builder/v1/tasks/claim", s.handleClaim)
	mux.HandleFunc("GET /api/builder/v1/tasks/{id}/input/{name}", s.handleInput)
	mux.HandleFunc("POST /api/builder/v1/tasks/{id}/result", s.handleResult)
	mux.HandleFunc("POST /api/builder/v1/tasks/{id}/fail", s.handleFail)
	mux.HandleFunc("POST /api/builder/v1/tasks/{id}/extend", s.handleExtend)
	return mux
}

// Register takes the shared admin route registration callback so capability
// checks, CSRF and step-up stay in one place.
type Register func(pattern string, admin bool, h func(*http.Request) (any, int, error))

func (s *Service) RegisterAdmin(register Register) {
	register("POST /api/admin/builder/pairing-codes", true, s.adminPairingCode)
	register("GET /api/admin/builder/devices", true, s.adminDevices)
	register("DELETE /api/admin/builder/devices/{id}", true, s.adminRevoke)
	register("GET /api/admin/builder/tasks", true, s.adminTasks)
}

func (s *Service) adminPairingCode(r *http.Request) (any, int, error) {
	actor := security.FromContext(r.Context())
	if actor == nil {
		return nil, 0, apierr.New(401, "AUTH_REQUIRED", "请先登录")
	}
	code, expires, e := s.CreatePairingCode(r.Context(), actor.AccountID)
	if e != nil {
		return nil, 0, e
	}
	return map[string]any{"code": code, "expiresAt": expires}, 200, nil
}

func (s *Service) adminDevices(r *http.Request) (any, int, error) {
	devices, e := s.Devices(r.Context())
	if e != nil {
		return nil, 0, e
	}
	return map[string]any{"devices": devices}, 200, nil
}

func (s *Service) adminRevoke(r *http.Request) (any, int, error) {
	actor := security.FromContext(r.Context())
	if actor == nil {
		return nil, 0, apierr.New(401, "AUTH_REQUIRED", "请先登录")
	}
	id := r.PathValue("id")
	if id == "" || len(id) > 100 {
		return nil, 0, apierr.New(400, "VALIDATION", "设备身份无效")
	}
	if e := s.Revoke(r.Context(), actor.AccountID, id); e != nil {
		return nil, 0, e
	}
	return map[string]any{"state": DeviceRevoked}, 200, nil
}

func bearer(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if len(header) < 8 || !strings.EqualFold(header[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(header[7:])
}

func (s *Service) handlePair(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if host == "" {
		host = r.RemoteAddr
	}
	if !s.Allow("pair:"+host, 10) {
		w.Header().Set("Retry-After", "60")
		writeError(w, apierr.New(429, "BUILDER_RATE_LIMITED", "配对请求过于频繁，请稍后重试"))
		return
	}
	var in PairInput
	if e := decode(r, "BuilderPairRequestSchema", &in); e != nil {
		writeError(w, e)
		return
	}
	result, e := s.Pair(r.Context(), in)
	if e != nil {
		writeError(w, e)
		return
	}
	writeData(w, 200, result)
}

func (s *Service) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	device, e := s.Device(r.Context(), bearer(r))
	if e != nil {
		writeError(w, e)
		return
	}
	if !s.Allow("heartbeat:"+device.String("id"), 60) {
		w.Header().Set("Retry-After", "60")
		writeError(w, apierr.New(429, "BUILDER_RATE_LIMITED", "心跳过于频繁"))
		return
	}
	var in HeartbeatInput
	if e = decode(r, "BuilderHeartbeatSchema", &in); e != nil {
		writeError(w, e)
		return
	}
	result, e := s.Heartbeat(r.Context(), device, in)
	if e != nil {
		writeError(w, e)
		return
	}
	writeData(w, 200, result)
}

// decode bounds the body, validates it against the shared generated schema and
// only then fills the typed input, so unknown fields are rejected before any
// identity or lease change.
func decode(r *http.Request, schema string, out any) error {
	return decodeBody(r, schema, out, maxBuilderJSON)
}

func decodeBody(r *http.Request, schema string, out any, limit int64) error {
	raw, e := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if e != nil {
		return e
	}
	if int64(len(raw)) > limit {
		return apierr.New(413, "TOO_LARGE", "请求内容过大")
	}
	value, e := contracts.DecodeJSON(raw)
	if e != nil {
		return apierr.New(400, "INVALID_JSON", "请求格式无效")
	}
	if _, e = contracts.Parse(schema, value); e != nil {
		return e
	}
	if e = json.Unmarshal(raw, out); e != nil {
		return apierr.New(400, "INVALID_JSON", "请求格式无效")
	}
	return nil
}

func writeData(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func writeError(w http.ResponseWriter, err error) {
	status, code, message := 500, "INTERNAL", "服务暂时不可用，请稍后重试"
	var public interface {
		error
		HTTPStatus() int
		ErrorCode() string
	}
	var validation *contracts.ValidationError
	if errors.As(err, &public) {
		status, code, message = public.HTTPStatus(), public.ErrorCode(), public.Error()
	} else if errors.As(err, &validation) {
		status, code, message = 400, "VALIDATION", "请检查输入内容"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": message}})
}

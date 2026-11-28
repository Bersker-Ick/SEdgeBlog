package builder

import (
	"io"
	"net/http"
	"os"
	"strconv"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func (s *Service) device(r *http.Request) (database.Row, error) {
	return s.Device(r.Context(), bearer(r))
}

func (s *Service) rateLimited(w http.ResponseWriter, key string, perMinute int) bool {
	if s.Allow(key, perMinute) {
		return false
	}
	w.Header().Set("Retry-After", "60")
	writeError(w, apierr.New(429, "BUILDER_RATE_LIMITED", "请求过于频繁，请稍后重试"))
	return true
}

func (s *Service) handleClaim(w http.ResponseWriter, r *http.Request) {
	device, e := s.device(r)
	if e != nil {
		writeError(w, e)
		return
	}
	if s.rateLimited(w, "claim:"+device.String("id"), 30) {
		return
	}
	var in struct {
		WaitSeconds int `json:"waitSeconds"`
	}
	if e = decodeLimit(r, "BuilderClaimSchema", &in, maxBuilderJSON); e != nil {
		writeError(w, e)
		return
	}
	view, e := s.Claim(r.Context(), device, in.WaitSeconds)
	if e != nil {
		writeError(w, e)
		return
	}
	if view == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeData(w, 200, map[string]any{"task": view})
}

func (s *Service) handleInput(w http.ResponseWriter, r *http.Request) {
	device, e := s.device(r)
	if e != nil {
		writeError(w, e)
		return
	}
	path, file, e := s.InputFile(r.Context(), device, r.PathValue("id"), r.PathValue("name"))
	if e != nil {
		writeError(w, e)
		return
	}
	f, e := os.Open(path)
	if e != nil {
		writeError(w, e)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.Header().Set("X-Content-SHA256", file.SHA256)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_, _ = io.Copy(w, io.LimitReader(f, file.Size))
}

func (s *Service) handleResult(w http.ResponseWriter, r *http.Request) {
	device, e := s.device(r)
	if e != nil {
		writeError(w, e)
		return
	}
	if s.rateLimited(w, "result:"+device.String("id"), 6) {
		return
	}
	state, e := s.Store(r.Context(), device, r.PathValue("id"), r.Body, r.Header.Get("X-Content-SHA256"))
	if e != nil {
		writeError(w, e)
		return
	}
	writeData(w, 200, map[string]any{"state": state})
}

func (s *Service) handleFail(w http.ResponseWriter, r *http.Request) {
	device, e := s.device(r)
	if e != nil {
		writeError(w, e)
		return
	}
	if s.rateLimited(w, "fail:"+device.String("id"), 12) {
		return
	}
	var in struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Log     string `json:"log"`
	}
	if e = decodeLimit(r, "BuilderFailSchema", &in, maxBuilderJSON+maxFailLog); e != nil {
		writeError(w, e)
		return
	}
	state, e := s.Fail(r.Context(), device, r.PathValue("id"), in.Code, in.Message, in.Log)
	if e != nil {
		writeError(w, e)
		return
	}
	writeData(w, 200, map[string]any{"state": state})
}

func (s *Service) handleExtend(w http.ResponseWriter, r *http.Request) {
	device, e := s.device(r)
	if e != nil {
		writeError(w, e)
		return
	}
	if s.rateLimited(w, "extend:"+device.String("id"), 30) {
		return
	}
	expires, e := s.Renew(r.Context(), device, r.PathValue("id"))
	if e != nil {
		writeError(w, e)
		return
	}
	writeData(w, 200, map[string]any{"leaseExpiresAt": expires})
}

func (s *Service) adminTasks(r *http.Request) (any, int, error) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	tasks, e := s.TaskSummaries(r.Context(), r.URL.Query().Get("state"), limit)
	if e != nil {
		return nil, 0, e
	}
	return map[string]any{"tasks": tasks, "nextCursor": ""}, 200, nil
}

// decodeLimit is decode with an explicit body bound; the fail endpoint accepts
// a bounded build log on top of the JSON envelope.
func decodeLimit(r *http.Request, schema string, out any, limit int64) error {
	return decodeBody(r, schema, out, limit)
}

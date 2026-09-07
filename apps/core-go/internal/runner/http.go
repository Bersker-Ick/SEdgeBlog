package runner

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

func (c *Controller) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v2/runtime", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		type capability struct {
			Kind                string               `json:"kind"`
			ExecutorDigest      string               `json:"executorDigest"`
			Image               string               `json:"image"`
			Limits              resources.Executor   `json:"limits"`
			HistoricalExecutors []HistoricalExecutor `json:"historicalExecutors,omitempty"`
		}
		kinds := make([]string, 0, len(c.cfg.Templates))
		for kind := range c.cfg.Templates {
			if kind == "scan" && !c.cfg.ScanEnabled {
				continue
			}
			if c.cfg.Resources.Executors[kind].Placement != "local" {
				continue
			}
			kinds = append(kinds, kind)
		}
		sort.Strings(kinds)
		list := make([]capability, 0, len(kinds))
		scan := false
		for _, kind := range kinds {
			v := c.cfg.Templates[kind]
			list = append(list, capability{kind, v.ExecutorDigest, v.Image, c.cfg.Resources.Executors[kind], v.HistoricalExecutors})
			if kind == "scan" {
				scan = true
			}
		}
		policies := []map[string]any{}
		refs := []string{}
		for ref := range c.cfg.UploadPolicies {
			refs = append(refs, ref)
		}
		sort.Strings(refs)
		for _, ref := range refs {
			p := c.cfg.UploadPolicies[ref]
			for _, id := range p.InstanceIDs {
				if id == r.Header.Get("X-Sedge-Instance") {
					policies = append(policies, map[string]any{"ref": ref, "hosts": p.Hosts})
					break
				}
			}
		}
		respond(w, 200, map[string]any{"data": map[string]any{"schemaVersion": 2, "resourceRevision": c.cfg.Resources.Revision(), "compatibleResourceRevisions": c.compatibleRevisionsLocked(), "executors": list, "scanAvailable": scan, "uploadPolicies": policies}})
	})
	m.HandleFunc("PUT /v2/tasks/{key}/secrets", c.secretsHTTP)
	m.HandleFunc("GET /v2/health", func(w http.ResponseWriter, r *http.Request) {
		respond(w, 200, map[string]any{"data": map[string]any{"schemaVersion": 2, "resourceRevision": c.ResourceRevision()}})
	})
	m.HandleFunc("POST /v2/instances/{instance}/epochs", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("instance") != r.Header.Get("X-Sedge-Instance") {
			writeError(w, fail(403, "INSTANCE_MISMATCH"))
			return
		}
		var v struct {
			ExecutionEpoch string `json:"executionEpoch"`
			PreviousEpoch  string `json:"previousEpoch"`
		}
		if e := decode(w, r, &v); e != nil {
			writeError(w, e)
			return
		}
		if e := c.RegisterEpoch(r.PathValue("instance"), v.ExecutionEpoch, v.PreviousEpoch); e != nil {
			writeError(w, e)
			return
		}
		respond(w, 200, map[string]any{"data": v})
	})
	m.HandleFunc("PUT /v2/instances/{instance}/blobs/{digest}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("instance") != r.Header.Get("X-Sedge-Instance") {
			writeError(w, fail(403, "INSTANCE_MISMATCH"))
			return
		}
		size := r.ContentLength
		if v := r.Header.Get("X-Blob-Size"); v != "" {
			n, e := strconv.ParseInt(v, 10, 64)
			if e != nil || n < 0 || (size >= 0 && size != n) {
				writeError(w, fail(400, "INVALID_BLOB_SIZE"))
				return
			}
			size = n
		}
		if size < 0 {
			writeError(w, fail(411, "BLOB_SIZE_REQUIRED"))
			return
		}
		if e := c.PutBlob(r.PathValue("instance"), r.PathValue("digest"), size, r.Body); e != nil {
			writeError(w, e)
			return
		}
		respond(w, 201, map[string]any{"data": map[string]any{"sha256": r.PathValue("digest"), "size": size}})
	})
	m.HandleFunc("POST /v2/tasks", func(w http.ResponseWriter, r *http.Request) {
		var v Request
		if e := decode(w, r, &v); e != nil {
			writeError(w, e)
			return
		}
		if v.InstanceID != r.Header.Get("X-Sedge-Instance") {
			writeError(w, fail(403, "INSTANCE_MISMATCH"))
			return
		}
		record, e := c.Submit(v)
		if e != nil {
			writeError(w, e)
			return
		}
		respond(w, 202, map[string]any{"data": record})
	})
	m.HandleFunc("GET /v2/tasks/{key}", func(w http.ResponseWriter, r *http.Request) {
		record, e := c.Get(r.Header.Get("X-Sedge-Instance"), r.PathValue("key"))
		if e != nil {
			writeError(w, e)
			return
		}
		respond(w, 200, map[string]any{"data": record})
	})
	m.HandleFunc("POST /v2/tasks/{key}/cancel", func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			ExecutionEpoch string `json:"executionEpoch"`
			Fence          uint64 `json:"fence"`
		}
		if e := decode(w, r, &v); e != nil {
			writeError(w, e)
			return
		}
		record, e := c.Cancel(r.Context(), r.Header.Get("X-Sedge-Instance"), r.PathValue("key"), v.ExecutionEpoch, v.Fence)
		if e != nil {
			writeError(w, e)
			return
		}
		respond(w, 200, map[string]any{"data": record})
	})
	m.HandleFunc("GET /v2/tasks/{key}/output", func(w http.ResponseWriter, r *http.Request) {
		f, record, e := c.Output(r.Header.Get("X-Sedge-Instance"), r.PathValue("key"))
		if e != nil {
			writeError(w, e)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(record.OutputSize, 10))
		w.Header().Set("X-Content-SHA256", record.OutputDigest)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.Copy(w, f)
	})
	m.HandleFunc("POST /v2/tasks/{key}/acknowledge", func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			ExecutionEpoch string `json:"executionEpoch"`
			Fence          uint64 `json:"fence"`
			OutputDigest   string `json:"outputDigest"`
		}
		if e := decode(w, r, &v); e != nil {
			writeError(w, e)
			return
		}
		record, e := c.Acknowledge(r.Header.Get("X-Sedge-Instance"), r.PathValue("key"), v.ExecutionEpoch, v.Fence, v.OutputDigest)
		if e != nil {
			writeError(w, e)
			return
		}
		respond(w, 200, map[string]any{"data": record})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id := r.Header.Get("X-Sedge-Instance")
		if c.cfg.RequireClientCertificate {
			if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
				writeError(w, fail(401, "CLIENT_CERTIFICATE_REQUIRED"))
				return
			}
			h := sha256.Sum256(r.TLS.PeerCertificates[0].RawSubjectPublicKeyInfo)
			if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(h[:])), []byte(c.cfg.ClientCertificateSPKI[id])) != 1 {
				writeError(w, fail(403, "INSTANCE_CERTIFICATE_MISMATCH"))
				return
			}
		}
		expected, ok := c.cfg.Tokens[id]
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || r.Header.Get("Authorization") != "Bearer "+token || subtle.ConstantTimeCompare([]byte(expected), []byte(token)) != 1 {
			writeError(w, fail(401, "RUNNER_AUTH_REQUIRED"))
			return
		}
		m.ServeHTTP(w, r)
	})
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	if strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/json" {
		return fail(415, "JSON_REQUIRED")
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return fail(400, "INVALID_JSON")
	}
	if e := d.Decode(new(any)); e != io.EOF {
		return fail(400, "INVALID_JSON")
	}
	return nil
}
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, err error) {
	status, code := publicError(err)
	respond(w, status, map[string]any{"error": map[string]string{"code": code, "message": code}})
}

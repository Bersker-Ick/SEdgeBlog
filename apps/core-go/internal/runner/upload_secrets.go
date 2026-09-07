package runner

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

type SecretRequest struct {
	ExecutionEpoch string          `json:"executionEpoch"`
	Fence          uint64          `json:"fence"`
	SecretRef      string          `json:"secretRef"`
	ExpiresAt      time.Time       `json:"expiresAt"`
	Credentials    json.RawMessage `json:"credentials"`
}
type uploadSecret struct {
	data    []byte
	expires time.Time
	fence   uint64
	ref     string
}

func (c *Controller) PutSecrets(instance, key string, v SecretRequest) error {
	defer clear(v.Credentials)
	if len(v.Credentials) == 0 || len(v.Credentials) > 65536 || len(bytes.TrimSpace(v.Credentials)) == 0 || bytes.TrimSpace(v.Credentials)[0] != '{' || !json.Valid(v.Credentials) {
		return fail(400, "INVALID_UPLOAD_CREDENTIALS")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r, e := c.getLocked(instance, key)
	if e != nil {
		return e
	}
	if c.closed {
		return fail(503, "RUNNER_CLOSED")
	}
	if r.Request.Kind != "upload" || r.State.terminal() || r.CancelRequested {
		return fail(409, "UPLOAD_SECRETS_NOT_ACCEPTED")
	}
	if c.epochs[instance] != v.ExecutionEpoch || r.Request.ExecutionEpoch != v.ExecutionEpoch {
		return fail(409, "EXECUTION_EPOCH_MISMATCH")
	}
	if r.Request.Fence != v.Fence {
		return fail(409, "STALE_FENCE")
	}
	if r.Request.SecretRef != v.SecretRef {
		return fail(409, "SECRET_REFERENCE_MISMATCH")
	}
	if !v.ExpiresAt.After(time.Now()) || v.ExpiresAt.After(time.Now().Add(15*time.Minute)) {
		return fail(400, "INVALID_SECRET_EXPIRY")
	}
	budget := int64(c.cfg.Resources.Resources.ControllerMemory) / 8
	if budget > 8<<20 {
		budget = 8 << 20
	}
	used := int64(len(v.Credentials))
	for existingKey, secret := range c.secrets {
		if existingKey != key {
			used += int64(len(secret.data))
		}
	}
	if used > budget {
		return fail(507, "UPLOAD_SECRET_MEMORY_LIMIT")
	}
	if old := c.secrets[key]; old != nil {
		if old.ref != v.SecretRef || !bytes.Equal(old.data, v.Credentials) {
			return fail(409, "SECRET_REPLACEMENT_FORBIDDEN")
		}
		clear(old.data)
	}
	c.secrets[key] = &uploadSecret{data: append([]byte{}, v.Credentials...), expires: v.ExpiresAt, fence: v.Fence, ref: v.SecretRef}
	return nil
}
func (c *Controller) secretReadyLocked(key string) bool {
	s := c.secrets[key]
	r := c.records[key]
	return s != nil && s.expires.After(time.Now()) && s.fence == r.Request.Fence && s.ref == r.Request.SecretRef
}
func (c *Controller) expireSecretsLocked() {
	for k, s := range c.secrets {
		if !s.expires.After(time.Now()) {
			clear(s.data)
			delete(c.secrets, k)
		}
	}
}
func (c *Controller) clearUploadLocked(key string) {
	if s := c.secrets[key]; s != nil {
		clear(s.data)
		delete(c.secrets, key)
	}
	if b := c.bridges[key]; b != nil {
		b.close()
		delete(c.bridges, key)
	}
}
func (c *Controller) clearAllUploadsLocked() {
	for k := range c.secrets {
		c.clearUploadLocked(k)
	}
	for k := range c.bridges {
		c.clearUploadLocked(k)
	}
}
func (c *Controller) secretsHTTP(w http.ResponseWriter, r *http.Request) {
	var v SecretRequest
	if e := decodeLimit(w, r, &v, 70<<10); e != nil {
		clear(v.Credentials)
		writeError(w, e)
		return
	}
	if e := c.PutSecrets(r.Header.Get("X-Sedge-Instance"), r.PathValue("key"), v); e != nil {
		writeError(w, e)
		return
	}
	respond(w, 200, map[string]any{"data": map[string]bool{"accepted": true}})
}
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, max int64) error {
	if r.Header.Get("Content-Type") != "application/json" {
		return fail(415, "JSON_REQUIRED")
	}
	r.Body = http.MaxBytesReader(w, r.Body, max)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return fail(400, "INVALID_JSON")
	}
	return nil
}

type UploadPart struct {
	PartNumber int    `json:"partNumber"`
	ETag       string `json:"etag"`
}
type UploadCheckpoint struct {
	SchemaVersion int          `json:"schemaVersion"`
	InputDigest   string       `json:"inputDigest"`
	Identity      string       `json:"identity"`
	Digest        string       `json:"digest"`
	ObjectKey     string       `json:"objectKey"`
	UploadID      string       `json:"uploadId"`
	Parts         []UploadPart `json:"parts"`
}

func validateCheckpoint(r Record, v UploadCheckpoint) error {
	if v.SchemaVersion != 1 || v.InputDigest != r.Request.InputDigest || !digestPattern.MatchString(v.Digest) || len(v.Identity) < 1 || len(v.Identity) > 512 || len(v.ObjectKey) < 1 || len(v.ObjectKey) > 2048 || len(v.UploadID) < 1 || len(v.UploadID) > 2048 || len(v.Parts) > 1000 {
		return fail(400, "INVALID_UPLOAD_CHECKPOINT")
	}
	previous := 0
	for _, p := range v.Parts {
		if p.PartNumber <= previous || p.PartNumber > 10000 || len(p.ETag) < 1 || len(p.ETag) > 256 {
			return fail(400, "INVALID_UPLOAD_CHECKPOINT")
		}
		previous = p.PartNumber
	}
	b, e := json.Marshal(v)
	if e != nil || len(b) > 65536 {
		return fail(413, "UPLOAD_CHECKPOINT_TOO_LARGE")
	}
	return nil
}
func (c *Controller) saveCheckpoint(key string, v UploadCheckpoint) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.records[key]
	if !ok || r.State.terminal() || r.CancelRequested || r.Request.Kind != "upload" {
		return fail(409, "UPLOAD_NOT_ACTIVE")
	}
	if e := validateCheckpoint(r, v); e != nil {
		return e
	}
	if old := r.UploadCheckpoint; old != nil {
		if old.InputDigest != v.InputDigest || old.Identity != v.Identity || old.Digest != v.Digest || old.ObjectKey != v.ObjectKey || old.UploadID != v.UploadID || len(v.Parts) < len(old.Parts) {
			return fail(409, "UPLOAD_CHECKPOINT_CONFLICT")
		}
		for i, p := range old.Parts {
			if v.Parts[i] != p {
				return fail(409, "UPLOAD_CHECKPOINT_CONFLICT")
			}
		}
	}
	r.UploadCheckpoint = &v
	return c.saveLocked(r)
}

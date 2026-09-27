package assets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"io"
	"net/http"
	"os"
)

func (s *Service) UploadImageRequest(r *http.Request, p *security.Principal) (map[string]any, error) {
	if e := s.authorize(r.Context(), p, "media.write"); e != nil {
		return nil, e
	}
	// A bounded multipart parser spills file bodies to private temporary files.
	r.Body = http.MaxBytesReader(nil, r.Body, (15<<20)+(128<<10))
	if e := r.ParseMultipartForm(64 << 10); e != nil {
		return nil, fail(400, "INVALID_FILE", "请选择 15 MB 以内的图片")
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	f, h, e := r.FormFile("file")
	if e != nil {
		return nil, fail(400, "INVALID_FILE", "请选择图片")
	}
	defer f.Close()
	if h.Size <= 0 || h.Size > 15<<20 {
		return nil, fail(413, "ASSET_SIZE", "请选择 15 MB 以内的非空图片")
	}
	op := r.FormValue("operationId")
	if op == "" {
		var e error
		op, e = database.NewID()
		if e != nil {
			return nil, e
		}
	} else if !uuidPattern.MatchString(op) {
		return nil, fail(400, "VALIDATION_ERROR", "上传编号格式无效")
	}
	hash := sha256.New()
	n, e := io.Copy(hash, io.LimitReader(f, (15<<20)+1))
	if e != nil {
		return nil, e
	}
	if n != h.Size {
		return nil, fail(400, "INVALID_FILE", "图片读取不完整")
	}
	if _, e = f.Seek(0, 0); e != nil {
		return nil, e
	}
	input := map[string]any{"operationId": op, "name": h.Filename, "mime": h.Header.Get("Content-Type"), "size": n, "sha256": hex.EncodeToString(hash.Sum(nil)), "alt": r.FormValue("alt"), "group": r.FormValue("group")}
	if policy := r.FormValue("storagePolicyId"); policy != "" {
		input["storagePolicyId"] = policy
	}
	legacy, e := s.DB.One(r.Context(), "SELECT account_id FROM media_upload_operations WHERE operation_id=?", op)
	if e != nil {
		return nil, e
	}
	if legacy != nil {
		if legacy.String("account_id") != p.AccountID {
			return nil, fail(404, "UPLOAD_NOT_FOUND", "上传记录不存在")
		}
		return s.replayLegacyImage(r.Context(), p, op, f, n, input["sha256"].(string))
	}
	return s.UploadImage(r.Context(), p, f, input)
}
func (s *Service) UploadImage(ctx context.Context, p *security.Principal, file io.ReadSeeker, input map[string]any) (map[string]any, error) {
	receipt, e := s.CreateUpload(ctx, p, input)
	if e != nil {
		return nil, e
	}
	op := input["operationId"].(string)
	if receipt["state"] == "receiving" {
		parts := int64(0)
		switch x := receipt["partCount"].(type) {
		case int64:
			parts = x
		case int:
			parts = int64(x)
		}
		for part := int64(0); part < parts; part++ {
			if _, e = file.Seek(part*(5<<20), 0); e != nil {
				return nil, e
			}
			h := sha256.New()
			n, e := io.Copy(h, io.LimitReader(file, 5<<20))
			if e != nil {
				return nil, e
			}
			if _, e = file.Seek(part*(5<<20), 0); e != nil {
				return nil, e
			}
			if _, e = s.ReceivePart(ctx, p, op, part, hex.EncodeToString(h.Sum(nil)), io.NopCloser(io.LimitReader(file, n))); e != nil {
				return nil, e
			}
		}
		receipt, e = s.CompleteUpload(ctx, p, op)
		if e != nil {
			return nil, e
		}
	}
	if jobID, ok := receipt["jobId"].(string); ok && receipt["state"] != "ready" {
		job, e := s.Job(ctx, p, jobID)
		if e != nil {
			return nil, e
		}
		if job["canReconcile"] == true {
			_, e = s.RetryJob(ctx, p, jobID, true)
		} else if job["canRetry"] == true {
			_, e = s.RetryJob(ctx, p, jobID, false)
		}
		if e != nil {
			return nil, e
		}
		if _, e = s.RunJob(ctx, jobID); e != nil {
			return nil, e
		}
		receipt, e = s.UploadReceipt(ctx, p, op)
		if e != nil {
			return nil, e
		}
	}
	if receipt["state"] == "ready" {
		return s.uploadMedia(ctx, p, receipt["jobId"].(string))
	}
	code, status := "UPLOAD_IN_PROGRESS", 409
	if receipt["state"] == "unknown" {
		code, status = "UPLOAD_UNKNOWN", 502
	}
	message := "图片仍在处理，请稍后刷新上传记录"
	if x, ok := receipt["error"].(string); ok && x != "" {
		message = x
	}
	return nil, fail(status, code, message)
}
func (s *Service) uploadMedia(ctx context.Context, p *security.Principal, job string) (map[string]any, error) {
	r, e := s.DB.One(ctx, "SELECT v.media_id FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE j.id=?", job)
	if e != nil {
		return nil, e
	}
	if _, e = s.Security.Authorize(ctx, p, "media.read", security.Resource{MediaID: r.String("media_id")}); e != nil {
		return nil, e
	}
	return s.Media(ctx, r.String("media_id"))
}
func (s *Service) ImageUploadReceipt(ctx context.Context, p *security.Principal, id string) (map[string]any, error) {
	row, e := s.DB.One(ctx, "SELECT id FROM asset_uploads WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return s.legacyImageReceipt(ctx, p, id)
	}
	r, e := s.UploadReceipt(ctx, p, id)
	if e != nil {
		return nil, e
	}
	state := "uploading"
	switch r["state"] {
	case "ready":
		state = "succeeded"
	case "unknown":
		state = "unknown"
	case "failed", "cancelled":
		state = "failed"
	case "receiving":
		state = "pending"
	}
	out := map[string]any{"operationId": id, "state": state, "updatedAt": s.now()}
	if state == "succeeded" {
		out["media"], e = s.uploadMedia(ctx, p, r["jobId"].(string))
		if e != nil {
			return nil, e
		}
	}
	if r["error"] != nil && fmt.Sprint(r["error"]) != "" {
		out["error"] = r["error"]
	}
	return out, nil
}
func privateImage(file io.Reader) (string, error) {
	f, e := os.CreateTemp("", "sedge-legacy-image-*")
	if e != nil {
		return "", e
	}
	name := f.Name()
	if _, e = io.Copy(f, io.LimitReader(file, (15<<20)+1)); e != nil {
		f.Close()
		os.Remove(name)
		return "", e
	}
	if e = f.Close(); e != nil {
		os.Remove(name)
		return "", e
	}
	return name, nil
}

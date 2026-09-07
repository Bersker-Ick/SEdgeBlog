package uploads

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploadtask"
	"sync"
	"time"
)

func (s *Service) AssetDelivery(store *storage.Service) assets.DeliverObject {
	return func(ctx context.Context, r assets.DeliveryRequest, save func(json.RawMessage) error) (assets.DeliveryResult, error) {
		out := assets.DeliveryResult{}
		config, e := store.Config(ctx, r.Binding)
		if e != nil {
			return out, e
		}
		credentials, e := store.Credentials(ctx, config.CredentialRef)
		if e != nil {
			return out, e
		}
		current := append(json.RawMessage{}, r.Checkpoint...)
		if len(current) == 0 {
			current = json.RawMessage("null")
		}
		var cp *storage.Checkpoint
		if e = json.Unmarshal(current, &cp); e != nil {
			return out, e
		}
		var mu sync.Mutex
		guard := func(ctx context.Context) error {
			if e := ctx.Err(); e != nil {
				return e
			}
			mu.Lock()
			defer mu.Unlock()
			return save(current)
		}
		receive := func(ctx context.Context, receipt *runner.UploadCheckpoint) error {
			if receipt.Identity != r.Binding.Identity || receipt.ObjectKey != r.ObjectKey || receipt.Digest != r.Expected.SHA256 {
				return errors.New("upload checkpoint ownership mismatch")
			}
			value := storage.Checkpoint{Version: 1, Identity: receipt.Identity, Key: receipt.ObjectKey, SHA256: receipt.Digest, Size: r.Expected.Size, UploadID: receipt.UploadID, Parts: []storage.Part{}}
			for _, part := range receipt.Parts {
				value.Parts = append(value.Parts, storage.Part{Number: part.PartNumber, ETag: part.ETag})
			}
			raw, e := json.Marshal(value)
			if e != nil {
				return e
			}
			mu.Lock()
			defer mu.Unlock()
			if e = save(raw); e != nil {
				return e
			}
			current = raw
			return nil
		}
		plan := uploadtask.Plan{SchemaVersion: 1, Operation: "storage-object", Storage: &uploadtask.StoragePlan{Driver: r.Binding.Driver, Config: config, Identity: r.Binding.Identity, Key: r.ObjectKey, URL: r.URL, Expected: r.Expected, Checkpoint: cp, ReconcileOnly: r.ReconcileOnly, VerifyDelivery: r.VerifyDelivery, Download: r.Download}}
		kind := "asset"
		if r.Legacy {
			kind = "legacy-media"
		}
		result, e := s.Execute(ctx, Request{Key: kind + ":" + r.AssetJobID + ":" + r.FileID, Plan: plan, Source: r.SourcePath, Secrets: uploadtask.Secrets{Storage: credentials}, Expires: time.Now().Add(24 * time.Hour), Guard: guard, Checkpoint: receive})
		mu.Lock()
		out.Checkpoint = append(json.RawMessage{}, current...)
		mu.Unlock()
		out.Verified = result.Verified
		if e != nil {
			if result.ErrorCode == "OBJECT_MISMATCH" {
				return out, &storage.ObjectMismatch{Message: "远端对象与素材版本不一致，请核对后重试"}
			}
			var public *apierr.Error
			if errors.As(e, &public) {
				switch public.ErrorCode() {
				case "UPLOAD_UNKNOWN", "UPLOAD_FAILED", "UPLOAD_VERIFICATION_PENDING", "EXECUTOR_UNKNOWN":
					return out, errors.New("远端结果尚未确认，请先核对再决定重试")
				}
			}
		}
		return out, e
	}
}

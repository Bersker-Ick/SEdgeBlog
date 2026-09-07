package assets

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

// DeliveryRequest is internal host-to-adapter input. SourcePath is a host-owned
// path, never a caller supplied path or part of the public HTTP request. The
// executor adapter transmits bytes under fixed roles and secrets separately.
// The callback must verify the complete object and required delivery headers.
type DeliveryRequest struct {
	Legacy         bool
	AssetJobID     string
	FileID         string
	Binding        storage.Binding
	ObjectKey      string
	URL            string
	SourcePath     string
	Expected       storage.Object
	Checkpoint     json.RawMessage
	ReconcileOnly  bool
	VerifyDelivery bool
	Download       bool
}
type DeliveryResult struct {
	Verified   bool
	Checkpoint json.RawMessage
}
type DeliverObject func(context.Context, DeliveryRequest, func(json.RawMessage) error) (DeliveryResult, error)

// DirectDelivery is an explicit adapter for local SDK protocol tests and
// operator tools. Production core wiring uses the isolated upload executor.
func (s *Service) DirectDelivery(ctx context.Context, request DeliveryRequest, onCheckpoint func(json.RawMessage) error) (DeliveryResult, error) {
	adapter, e := s.Storage.Adapter(ctx, request.Binding, false)
	if e != nil {
		return DeliveryResult{}, e
	}
	present, e := adapter.Inspect(ctx, request.ObjectKey, request.Expected)
	if e != nil {
		return DeliveryResult{}, e
	}
	checkpoint := request.Checkpoint
	if !present {
		if request.ReconcileOnly {
			return DeliveryResult{}, &storage.ObjectMismatch{Message: "尚未找到完整的远端版本，可以重试补齐"}
		}
		if e = adapter.Write(ctx, request.ObjectKey, request.SourcePath, request.Expected, checkpoint, func(c storage.Checkpoint) error {
			checkpoint = json.RawMessage(jsonText(c))
			return onCheckpoint(checkpoint)
		}); e != nil {
			return DeliveryResult{Checkpoint: checkpoint}, e
		}
		present, e = adapter.Inspect(ctx, request.ObjectKey, request.Expected)
		if e != nil {
			return DeliveryResult{Checkpoint: checkpoint}, e
		}
		if !present {
			return DeliveryResult{Checkpoint: checkpoint}, errors.New("remote verification pending")
		}
	}
	if request.VerifyDelivery {
		if e = adapter.VerifyDelivery(ctx, request.URL, request.Expected, request.Download); e != nil {
			return DeliveryResult{Checkpoint: checkpoint}, e
		}
	}
	return DeliveryResult{Verified: true, Checkpoint: checkpoint}, nil
}

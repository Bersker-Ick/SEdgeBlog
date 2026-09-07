// Package uploadtask is the dedicated Go uploader. It has no business database
// and receives credentials only from its task-scoped Unix bridge.
package uploadtask

import (
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

type StoragePlan struct {
	Driver         string              `json:"driver"`
	Config         storage.Config      `json:"config"`
	Identity       string              `json:"identity"`
	Key            string              `json:"key"`
	URL            string              `json:"url"`
	Expected       storage.Object      `json:"expected"`
	Checkpoint     *storage.Checkpoint `json:"checkpoint,omitempty"`
	ReconcileOnly  bool                `json:"reconcileOnly"`
	VerifyDelivery bool                `json:"verifyDelivery"`
	Download       bool                `json:"download"`
}
type Plan struct {
	SchemaVersion int                     `json:"schemaVersion"`
	Operation     string                  `json:"operation"`
	Provider      *providers.TransferPlan `json:"provider,omitempty"`
	Storage       *StoragePlan            `json:"storage,omitempty"`
}
type Secrets struct {
	Provider providers.TransferSecrets `json:"provider"`
	Storage  storage.Credentials       `json:"storage"`
}
type Result struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Verified      bool                `json:"verified"`
	Manifest      map[string]string   `json:"manifest,omitempty"`
	Checkpoint    *storage.Checkpoint `json:"checkpoint,omitempty"`
	ErrorCode     string              `json:"errorCode,omitempty"`
}
type BridgeCheckpoint struct {
	SchemaVersion int          `json:"schemaVersion"`
	InputDigest   string       `json:"inputDigest"`
	Identity      string       `json:"identity"`
	Digest        string       `json:"digest"`
	ObjectKey     string       `json:"objectKey"`
	UploadID      string       `json:"uploadId"`
	Parts         []BridgePart `json:"parts"`
}
type BridgePart struct {
	PartNumber int    `json:"partNumber"`
	ETag       string `json:"etag"`
}

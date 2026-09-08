package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)
var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var imagePattern = regexp.MustCompile(`^(sha256:[a-f0-9]{64}|[A-Za-z0-9][A-Za-z0-9./:_-]*@sha256:[a-f0-9]{64})$`)

type Request struct {
	SchemaVersion    int    `json:"schemaVersion"`
	InstanceID       string `json:"instanceId"`
	ExecutionEpoch   string `json:"executionEpoch"`
	JobID            string `json:"jobId"`
	Attempt          uint32 `json:"attempt"`
	Fence            uint64 `json:"fence"`
	Kind             string `json:"kind"`
	InputDigest      string `json:"inputDigest"`
	ExecutorDigest   string `json:"executorDigest"`
	ResourceRevision string `json:"resourceRevision"`
	UploadPolicyRef  string `json:"uploadPolicyRef,omitempty"`
	SecretRef        string `json:"secretRef,omitempty"`
}

func (r Request) Validate() error {
	if r.SchemaVersion != 2 || !identifier.MatchString(r.InstanceID) || !identifier.MatchString(r.ExecutionEpoch) || !identifier.MatchString(r.JobID) || r.Attempt == 0 || r.Fence == 0 || r.Fence > 9007199254740991 || !identifier.MatchString(r.Kind) || !digestPattern.MatchString(r.InputDigest) || !digestPattern.MatchString(r.ExecutorDigest) || !digestPattern.MatchString(r.ResourceRevision) {
		return fail(400, "INVALID_TASK")
	}
	if r.Kind == "upload" {
		if !identifier.MatchString(r.UploadPolicyRef) || !identifier.MatchString(r.SecretRef) {
			return fail(400, "UPLOAD_REFERENCES_REQUIRED")
		}
	} else if r.UploadPolicyRef != "" || r.SecretRef != "" {
		return fail(400, "UPLOAD_REFERENCES_FORBIDDEN")
	}
	return nil
}
func (r Request) Key() string {
	b, _ := json.Marshal([]any{r.InstanceID, r.ExecutionEpoch, r.JobID, r.Attempt})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (r Request) same(other Request) bool { r.Fence = 0; other.Fence = 0; return r == other }

type State string

const (
	Queued    State = "queued"
	Creating  State = "creating"
	Running   State = "running"
	Succeeded State = "succeeded"
	Failed    State = "failed"
	Cancelled State = "cancelled"
	Unknown   State = "unknown"
)

func (s State) terminal() bool { return s == Succeeded || s == Failed || s == Cancelled }

// Record is a durable execution receipt, not proof of business acceptance.
// The core must validate the kind-specific output and atomically apply its fence.
type Record struct {
	SchemaVersion        int                 `json:"schemaVersion"`
	Key                  string              `json:"key"`
	Request              Request             `json:"request"`
	State                State               `json:"state"`
	Image                string              `json:"image"`
	Network              string              `json:"network"`
	Limits               resources.Executor  `json:"limits"`
	Container            string              `json:"container"`
	CreatedAt            time.Time           `json:"createdAt"`
	StartedAt            *time.Time          `json:"startedAt,omitempty"`
	FinishedAt           *time.Time          `json:"finishedAt,omitempty"`
	CancelRequested      bool                `json:"cancelRequested,omitempty"`
	ErrorCode            string              `json:"errorCode,omitempty"`
	OutputDigest         string              `json:"outputDigest,omitempty"`
	OutputSize           int64               `json:"outputSize,omitempty"`
	ContainerRemoved     bool                `json:"containerRemoved,omitempty"`
	ArtifactsReleased    bool                `json:"artifactsReleased,omitempty"`
	DiskSlot             string              `json:"diskSlot,omitempty"`
	HostWorkPath         string              `json:"hostWorkPath,omitempty"`
	WarmSlot             string              `json:"warmSlot,omitempty"`
	UploadPolicy         *FrozenUploadPolicy `json:"uploadPolicy,omitempty"`
	UploadCheckpoint     *UploadCheckpoint   `json:"uploadCheckpoint,omitempty"`
	UploadBytesUsed      int64               `json:"uploadBytesUsed,omitempty"`
	UploadBridgeHostPath string              `json:"uploadBridgeHostPath,omitempty"`
	NextCheckAt          time.Time           `json:"nextCheckAt,omitempty"`
}
type OutputHeader struct {
	SchemaVersion int    `json:"schemaVersion"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
}
type Template struct {
	Image          string `json:"image"`
	ExecutorDigest string `json:"executorDigest"`
	// Network may only be empty or none; uploads use a scoped Unix bridge.
	Network             string               `json:"network,omitempty"`
	WarmProtocol        string               `json:"warmProtocol,omitempty"`
	HistoricalExecutors []HistoricalExecutor `json:"historicalExecutors,omitempty"`
}

// HistoricalExecutor is an explicitly retained implementation. Media and build
// may select one using the digest frozen in an asset recipe or theme runtime.
type HistoricalExecutor struct {
	ExecutorDigest string `json:"executorDigest"`
	Image          string `json:"image"`
}
type Config struct {
	UploadPolicies       map[string]UploadPolicy
	UploadBridgeRoot     string
	UploadBridgeHostRoot string
	Root                 string
	Resources            resources.Config
	Templates            map[string]Template
	ScanEnabled          bool
	MaxRetainedBytes     int64
	MinFreeBytes         int64
	MaxRecords           int
	// Tokens bind a secret to an instance, never a shared cross-instance bearer.
	Tokens                   map[string]string
	DiskSlots                []DiskSlot
	RequireClientCertificate bool
	ClientCertificateSPKI    map[string]string
}
type Container struct {
	Exists     bool
	Status     string
	ExitCode   int
	OOMKilled  bool
	StartedAt  time.Time
	FinishedAt time.Time
	Labels     map[string]string
}
type Engine interface {
	Create(context.Context, Record) error
	Inspect(context.Context, string) (Container, error)
	Start(context.Context, Record, io.Reader, io.Writer) error
	Wait(context.Context, string) error
	Output(context.Context, string, io.Writer, int64) error
	Remove(context.Context, string) error
}

type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string           { return e.Code }
func fail(status int, code string) error { return &Error{status, code} }
func publicError(err error) (int, string) {
	var e *Error
	if errors.As(err, &e) {
		return e.Status, e.Code
	}
	return 500, "RUNNER_IO_FAILED"
}
func Labels(r Record) map[string]string {
	return map[string]string{"org.sedge.controller": "v2", "org.sedge.instance": r.Request.InstanceID, "org.sedge.epoch": r.Request.ExecutionEpoch, "org.sedge.execution": r.Key}
}
func owned(c Container, r Record) bool {
	if r.WarmSlot != "" {
		return c.Labels["org.sedge.warm-slot"] == r.WarmSlot && c.Labels["org.sedge.instance"] == r.Request.InstanceID && c.Labels["org.sedge.executor-digest"] == r.Request.ExecutorDigest
	}
	for k, v := range Labels(r) {
		if c.Labels[k] != v {
			return false
		}
	}
	return true
}
func safeRootError(err error) error {
	if err != nil {
		return fmt.Errorf("runner state operation failed: %w", err)
	}
	return nil
}

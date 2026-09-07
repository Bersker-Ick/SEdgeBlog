package executor

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

type Descriptor struct {
	SchemaVersion               int      `json:"schemaVersion"`
	ResourceRevision            string   `json:"resourceRevision"`
	CompatibleResourceRevisions []string `json:"compatibleResourceRevisions"`
	Executors                   []struct {
		Kind                string             `json:"kind"`
		ExecutorDigest      string             `json:"executorDigest"`
		Image               string             `json:"image"`
		Limits              resources.Executor `json:"limits"`
		HistoricalExecutors []struct {
			ExecutorDigest string `json:"executorDigest"`
			Image          string `json:"image"`
		} `json:"historicalExecutors"`
	} `json:"executors"`
	UploadPolicies []struct {
		Ref   string   `json:"ref"`
		Hosts []string `json:"hosts"`
	} `json:"uploadPolicies"`
	ScanAvailable bool `json:"scanAvailable"`
}

func (c *Client) Runtime(ctx context.Context) (*Descriptor, error) {
	var out Descriptor
	e := c.json(ctx, "GET", "/v2/runtime", nil, &out)
	return &out, e
}
func (c *Client) Acknowledge(ctx context.Context, key, epoch string, fence uint64, digest string) error {
	return c.json(ctx, "POST", "/v2/tasks/"+key+"/acknowledge", map[string]any{"executionEpoch": epoch, "fence": fence, "outputDigest": digest}, nil)
}

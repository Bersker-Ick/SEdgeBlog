package providers

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
)

// TransferPlan contains only immutable task inputs. Credentials travel through
// the controller's independent in-memory secret channel, never in this JSON.
type TransferPlan struct {
	Operation string       `json:"operation"`
	Files     []build.File `json:"files"`
	Bucket    string       `json:"bucket,omitempty"`
	Region    string       `json:"region,omitempty"`
	Prefix    string       `json:"prefix,omitempty"`
	Directory string       `json:"-"`
}
type TransferSecrets struct {
	JWT             string `json:"jwt,omitempty"`
	AccessKeyID     string `json:"accessKeyId,omitempty"`
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
	SessionToken    string `json:"sessionToken,omitempty"`
}
type TransferReceipt struct {
	Manifest map[string]string `json:"manifest,omitempty"`
	Verified bool              `json:"verified"`
}
type Transfer func(context.Context, TransferPlan, TransferSecrets) (TransferReceipt, error)

// DirectTransfer runs only in the dedicated upload binary, or explicit protocol
// tests. The resident core injects a durable isolated executor adapter instead.
func (c *Client) DirectTransfer(ctx context.Context, plan TransferPlan, secrets TransferSecrets) (TransferReceipt, error) {
	switch plan.Operation {
	case "cloudflare-assets":
		manifest, e := c.transferCF(ctx, plan, secrets.JWT)
		return TransferReceipt{Manifest: manifest, Verified: e == nil}, e
	case "edgeone-assets":
		e := c.transferEO(ctx, plan, secrets)
		return TransferReceipt{Verified: e == nil}, e
	}
	return TransferReceipt{}, failure("UPLOAD_PLAN_INVALID", "上传任务类型无效", false)
}

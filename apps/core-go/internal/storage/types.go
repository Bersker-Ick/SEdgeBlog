// Package storage owns immutable storage bindings, encrypted credential references
// and guarded cloud object transport. It never changes provider configuration.
package storage

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Config struct {
	Bucket         string `json:"bucket"`
	Region         string `json:"region"`
	Endpoint       string `json:"endpoint"`
	PublicBaseURL  string `json:"publicBaseUrl"`
	Prefix         string `json:"prefix"`
	ForcePathStyle bool   `json:"forcePathStyle"`
	CredentialRef  string `json:"credentialRef"`
}
type Binding struct {
	PolicyID       string `json:"policyId"`
	PolicyRevision int64  `json:"policyRevision"`
	Driver         string `json:"driver"`
	Identity       string `json:"identity"`
}
type Credentials struct {
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
	SessionToken    string `json:"sessionToken,omitempty"`
	sessionTokenSet bool
}
type Object struct {
	Owner  string `json:"owner"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	MIME   string `json:"mime"`
}
type Part struct {
	Number int    `json:"number"`
	ETag   string `json:"etag"`
}
type Checkpoint struct {
	Version  int    `json:"version"`
	Identity string `json:"identity"`
	Key      string `json:"key"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	UploadID string `json:"uploadId"`
	Parts    []Part `json:"parts"`
}
type ObjectDriver interface {
	Head(context.Context, string) (*Object, error)
	Get(context.Context, string) (io.ReadCloser, error)
	Initiate(context.Context, string, Object) (string, error)
	Part(context.Context, string, string, int, io.ReadSeeker, int64) (string, error)
	Complete(context.Context, string, string, []Part) error
	Remove(context.Context, string) error
	Abort(context.Context, string, string) error
	Check(context.Context) error
}
type Options struct {
	AdminOrigin, SecretsFile, AssetRoot, PrivateCIDRs string
	Keyring                                           func(context.Context) (security.Keyring, error)
	CredentialEnv                                     func(string) string
	Now                                               func() time.Time
	// DriverFactory supplies an isolated transport for protocol tests; production
	// leaves it nil and uses the official cloud SDKs with pinned DNS transport.
	DriverFactory func(string, Config, Credentials) (ObjectDriver, error)
}
type Service struct {
	probeSlots chan struct{}
	DB         *database.Store
	Security   *security.Service
	options    Options
}

func New(db *database.Store, auth *security.Service, options Options) *Service {
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Service{DB: db, Security: auth, options: options, probeSlots: make(chan struct{}, 1)}
}
func fail(status int, code, message string) error { return apierr.New(status, code, message) }
func (s *Service) now() string                    { return s.options.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
func jsonText(v any) string                       { b, _ := json.Marshal(v); return string(b) }
func parse(name string, raw any, dst any) (cryptox.OrderedObject, error) {
	o, e := contracts.ParseObject(name, raw)
	if e != nil {
		return nil, e
	}
	b, e := cryptox.EncodeLegacyJSON(o)
	if e != nil {
		return nil, e
	}
	if dst != nil {
		e = json.Unmarshal(b, dst)
	}
	return o, e
}
func readJSON(r *http.Request) (any, error) {
	b, e := io.ReadAll(io.LimitReader(r.Body, 2_100_001))
	if e != nil {
		return nil, e
	}
	if len(b) > 2_100_000 {
		return nil, fail(413, "BODY_TOO_LARGE", "请求内容过大")
	}
	v, e := contracts.DecodeJSON(b)
	if e != nil {
		return nil, fail(400, "INVALID_JSON", "请求格式无效")
	}
	return v, nil
}
func (s *Service) authorize(ctx context.Context, p *security.Principal, capability string) error {
	_, e := s.Security.Authorize(ctx, p, capability, security.Resource{})
	return e
}
func Identity(driver string, c Config) string {
	var values []any
	if driver == "oss" {
		values = []any{c.Bucket, c.Endpoint, c.Prefix, c.PublicBaseURL}
	} else {
		values = []any{driver, c.Bucket, c.Region, c.Endpoint, c.Prefix, c.PublicBaseURL, c.ForcePathStyle}
	}
	h, _ := cryptox.LegacyJSONHash(values)
	return h
}

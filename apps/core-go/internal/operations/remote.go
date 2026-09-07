package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	osscred "github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/credentials"
)

var bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
var prefixPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9/_-]{0,120}$`)

type RemoteOptions struct {
	AccessKeyID, AccessKeySecret, Region, Bucket, Endpoint, Prefix, MediaBucket string
	HTTPClient                                                                  *http.Client
}
type remoteMismatch struct{}

func (remoteMismatch) Error() string {
	return "backup ownership or private storage verification failed"
}

type ossRemote struct {
	client   *oss.Client
	options  RemoteOptions
	identity string
}

func NewBackupRemote(options RemoteOptions) (BackupRemote, error) {
	u, e := url.Parse(options.Endpoint)
	if options.Prefix == "" {
		options.Prefix = "sedge-backups"
	}
	options.Prefix = strings.TrimSuffix(options.Prefix, "/")
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || !bucketPattern.MatchString(options.Bucket) || options.Bucket == options.MediaBucket || options.AccessKeyID == "" || options.AccessKeySecret == "" || (!safeRelative(options.Prefix) || !prefixPattern.MatchString(options.Prefix)) {
		return nil, apierr.New(409, "BACKUP_REMOTE_CONFIG", "异地备份必须使用独立私有桶和 HTTPS 地址")
	}
	options.Endpoint = u.Scheme + "://" + u.Host
	if options.Region == "" {
		options.Region = "cn-hangzhou"
	}
	client := options.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	cfg := oss.NewConfig().WithRegion(options.Region).WithEndpoint(options.Endpoint).WithCredentialsProvider(osscred.NewStaticCredentialsProvider(options.AccessKeyID, options.AccessKeySecret)).WithHttpClient(client).WithRetryMaxAttempts(1).WithEnabledRedirect(false).WithProxyFromEnvironment(false)
	identity, _ := json.Marshal(struct {
		Bucket   string `json:"bucket"`
		Endpoint string `json:"endpoint"`
		Prefix   string `json:"prefix"`
	}{options.Bucket, options.Endpoint, options.Prefix})
	return &ossRemote{oss.NewClient(cfg), options, string(identity)}, nil
}
func (r *ossRemote) Identity() string { return r.identity }
func (r *ossRemote) Prefix() string   { return r.options.Prefix }
func remoteCode(err error, code string) bool {
	var e *oss.ServiceError
	return errors.As(err, &e) && e.Code == code
}
func missingObject(err error) bool {
	var e *oss.ServiceError
	if !errors.As(err, &e) {
		return false
	}
	// HEAD has no response body; the OSS v2 SDK reports a bodyless 404 as
	// BadErrorResponse when no encoded error header is provided.
	return e.Code == "NoSuchKey" || (e.StatusCode == http.StatusNotFound && e.Code == "BadErrorResponse")
}
func (r *ossRemote) AssertPrivate(ctx context.Context) error {
	acl, e := r.client.GetBucketAcl(ctx, &oss.GetBucketAclRequest{Bucket: oss.Ptr(r.options.Bucket)})
	if e != nil {
		return e
	}
	if oss.ToString(acl.ACL) != "private" {
		return remoteMismatch{}
	}
	policy, e := r.client.GetBucketPolicy(ctx, &oss.GetBucketPolicyRequest{Bucket: oss.Ptr(r.options.Bucket)})
	if remoteCode(e, "NoSuchBucketPolicy") {
		return nil
	}
	if e != nil {
		return e
	}
	var p struct {
		Statement []struct {
			Effect    string
			Principal any
		}
	}
	if json.Unmarshal([]byte(policy.Body), &p) != nil {
		return remoteMismatch{}
	}
	for _, s := range p.Statement {
		b, _ := json.Marshal(s.Principal)
		if strings.EqualFold(s.Effect, "allow") && strings.Contains(string(b), "*") {
			return remoteMismatch{}
		}
	}
	return nil
}
func (r *ossRemote) Inspect(ctx context.Context, key string, want Expected) (bool, error) {
	h, e := r.client.HeadObject(ctx, &oss.HeadObjectRequest{Bucket: oss.Ptr(r.options.Bucket), Key: oss.Ptr(key)})
	if missingObject(e) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if h.ContentLength != want.Size || h.Metadata["owner"] != want.Owner || h.Metadata["sha256"] != want.SHA256 {
		return false, remoteMismatch{}
	}
	acl, e := r.client.GetObjectAcl(ctx, &oss.GetObjectAclRequest{Bucket: oss.Ptr(r.options.Bucket), Key: oss.Ptr(key)})
	if e != nil {
		return false, e
	}
	if oss.ToString(acl.ACL) != "private" {
		return false, remoteMismatch{}
	}
	result, e := r.client.GetObject(ctx, &oss.GetObjectRequest{Bucket: oss.Ptr(r.options.Bucket), Key: oss.Ptr(key)})
	if e != nil {
		return false, e
	}
	defer result.Body.Close()
	hash := sha256.New()
	n, e := io.Copy(hash, io.LimitReader(result.Body, want.Size+1))
	if e != nil {
		return false, e
	}
	if n != want.Size || hex.EncodeToString(hash.Sum(nil)) != want.SHA256 {
		return false, remoteMismatch{}
	}
	return true, nil
}
func (r *ossRemote) Put(ctx context.Context, key, path string, want Expected) error {
	digest, e := fileDigest(path)
	if e != nil {
		return e
	}
	if digest.Size != want.Size || digest.SHA256 != want.SHA256 {
		return remoteMismatch{}
	}
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	_, e = r.client.PutObject(ctx, &oss.PutObjectRequest{Bucket: oss.Ptr(r.options.Bucket), Key: oss.Ptr(key), Body: f, ContentLength: oss.Ptr(want.Size), Acl: oss.ObjectACLPrivate, ForbidOverwrite: oss.Ptr("true"), CacheControl: oss.Ptr("no-store"), Metadata: map[string]string{"owner": want.Owner, "sha256": want.SHA256}})
	return e
}

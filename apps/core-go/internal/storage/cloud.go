package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	osscred "github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/credentials"
	"github.com/aws/aws-sdk-go-v2/aws"
	awscred "github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	cos "github.com/tencentyun/cos-go-sdk-v5"
)

func ptr[T any](v T) *T { return &v }
func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
func absent(e error) bool {
	if e == nil {
		return false
	}
	var status interface{ HTTPStatusCode() int }
	if errors.As(e, &status) && status.HTTPStatusCode() == 404 {
		return true
	}
	var oe *oss.ServiceError
	if errors.As(e, &oe) && oe.StatusCode == 404 {
		return true
	}
	var ce *cos.ErrorResponse
	if errors.As(e, &ce) && ce.Response != nil && ce.Response.StatusCode == 404 {
		return true
	}
	var code interface{ ErrorCode() string }
	if errors.As(e, &code) {
		switch code.ErrorCode() {
		case "NoSuchKey", "NotFound", "NoSuchObject", "NoSuchUpload":
			return true
		}
	}
	return false
}
func disposition(mime string) string {
	if mime == "application/pdf" {
		return `attachment; filename="document.pdf"`
	}
	return ""
}
func CloudDriver(driver string, c Config, credentials Credentials, httpClient *http.Client) (ObjectDriver, error) {
	if httpClient == nil {
		return nil, errors.New("guarded storage HTTP client required")
	}
	switch driver {
	case "oss":
		config := oss.NewConfig().WithRegion(c.Region).WithEndpoint(c.Endpoint).WithCredentialsProvider(osscred.NewStaticCredentialsProvider(credentials.AccessKeyID, credentials.SecretAccessKey, credentials.SessionToken)).WithHttpClient(httpClient).WithRetryMaxAttempts(1).WithEnabledRedirect(false).WithProxyFromEnvironment(false)
		// The legacy accelerated endpoint often has no region. V1 is the same
		// supported signature used by the existing ali-oss writer for that binding.
		if c.Region == "" {
			config = config.WithSignatureVersion(oss.SignatureVersionV1)
		}
		return &ossDriver{oss.NewClient(config), c.Bucket}, nil
	case "cos":
		endpoint, e := url.Parse(c.Endpoint)
		if e != nil {
			return nil, e
		}
		transport := &cos.AuthorizationTransport{SecretID: credentials.AccessKeyID, SecretKey: credentials.SecretAccessKey, SessionToken: credentials.SessionToken, Transport: httpClient.Transport}
		client := *httpClient
		client.Transport = transport
		api := cos.NewClient(&cos.BaseURL{BucketURL: endpoint}, &client)
		api.Conf.RetryOpt = cos.RetryOptions{Count: 0}
		return &cosDriver{api}, nil
	case "s3":
		region := c.Region
		if region == "" {
			region = "us-east-1"
		}
		client := s3.New(s3.Options{Region: region, BaseEndpoint: &c.Endpoint, UsePathStyle: c.ForcePathStyle, Credentials: awscred.NewStaticCredentialsProvider(credentials.AccessKeyID, credentials.SecretAccessKey, credentials.SessionToken), HTTPClient: httpClient, RetryMaxAttempts: 1, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
		return &s3Driver{client, c.Bucket}, nil
	default:
		return nil, fail(400, "STORAGE_DRIVER", "存储驱动不可用")
	}
}

type ossDriver struct {
	client *oss.Client
	bucket string
}

func (d *ossDriver) Head(ctx context.Context, key string) (*Object, error) {
	r, e := d.client.HeadObject(ctx, &oss.HeadObjectRequest{Bucket: &d.bucket, Key: &key})
	if absent(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return &Object{r.Metadata["sedgeblog"], r.Metadata["sha256"], r.ContentLength, str(r.ContentType)}, nil
}
func (d *ossDriver) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	r, e := d.client.GetObject(ctx, &oss.GetObjectRequest{Bucket: &d.bucket, Key: &key})
	if e != nil {
		return nil, e
	}
	return r.Body, nil
}
func (d *ossDriver) Check(ctx context.Context) error {
	r, e := d.client.GetBucketVersioning(ctx, &oss.GetBucketVersioningRequest{Bucket: &d.bucket})
	if e != nil {
		return e
	}
	if v := str(r.VersionStatus); v != "" && v != "Disabled" {
		return mismatch("此 OSS 存储桶已开启或暂停版本控制，不能保证防覆盖，请选择未启用版本控制的存储桶")
	}
	return nil
}
func (d *ossDriver) Initiate(ctx context.Context, key string, o Object) (string, error) {
	r, e := d.client.InitiateMultipartUpload(ctx, &oss.InitiateMultipartUploadRequest{Bucket: &d.bucket, Key: &key, ContentType: &o.MIME, CacheControl: ptr("public, max-age=31536000, immutable"), ForbidOverwrite: ptr("true"), ContentDisposition: ptr(disposition(o.MIME)), Metadata: map[string]string{"sedgeblog": o.Owner, "sha256": o.SHA256}, RequestCommon: oss.RequestCommon{Headers: map[string]string{"X-Content-Type-Options": "nosniff"}}})
	if e != nil {
		return "", e
	}
	return str(r.UploadId), nil
}
func (d *ossDriver) Part(ctx context.Context, key, id string, number int, body io.ReadSeeker, size int64) (string, error) {
	r, e := d.client.UploadPart(ctx, &oss.UploadPartRequest{Bucket: &d.bucket, Key: &key, UploadId: &id, PartNumber: int32(number), Body: body, ContentLength: &size})
	if e != nil {
		return "", e
	}
	return str(r.ETag), nil
}
func (d *ossDriver) Complete(ctx context.Context, key, id string, parts []Part) error {
	p := make([]oss.UploadPart, 0, len(parts))
	for _, v := range parts {
		p = append(p, oss.UploadPart{PartNumber: int32(v.Number), ETag: ptr(v.ETag)})
	}
	_, e := d.client.CompleteMultipartUpload(ctx, &oss.CompleteMultipartUploadRequest{Bucket: &d.bucket, Key: &key, UploadId: &id, ForbidOverwrite: ptr("true"), CompleteMultipartUpload: &oss.CompleteMultipartUpload{Parts: p}})
	return e
}
func (d *ossDriver) Remove(ctx context.Context, key string) error {
	_, e := d.client.DeleteObject(ctx, &oss.DeleteObjectRequest{Bucket: &d.bucket, Key: &key})
	return e
}
func (d *ossDriver) Abort(ctx context.Context, key, id string) error {
	_, e := d.client.AbortMultipartUpload(ctx, &oss.AbortMultipartUploadRequest{Bucket: &d.bucket, Key: &key, UploadId: &id})
	if absent(e) {
		return nil
	}
	return e
}

type cosDriver struct{ client *cos.Client }

func (d *cosDriver) Head(ctx context.Context, key string) (*Object, error) {
	r, e := d.client.Object.Head(ctx, key, nil)
	if absent(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	size, _ := strconv.ParseInt(r.Header.Get("Content-Length"), 10, 64)
	return &Object{r.Header.Get("x-cos-meta-sedgeblog"), r.Header.Get("x-cos-meta-sha256"), size, r.Header.Get("Content-Type")}, nil
}
func (d *cosDriver) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	r, e := d.client.Object.Get(ctx, key, nil)
	if e != nil {
		return nil, e
	}
	return r.Body, nil
}
func (d *cosDriver) Check(ctx context.Context) error {
	r, _, e := d.client.Bucket.GetVersioning(ctx)
	if e != nil {
		return e
	}
	if r.Status != "" {
		return mismatch("此 COS 存储桶已开启或暂停版本控制，不能保证防覆盖，请选择未启用版本控制的存储桶")
	}
	return nil
}
func (d *cosDriver) Initiate(ctx context.Context, key string, o Object) (string, error) {
	h := http.Header{}
	h.Set("x-cos-forbid-overwrite", "true")
	h.Set("x-content-type-options", "nosniff")
	h.Set("x-cos-meta-sedgeblog", o.Owner)
	h.Set("x-cos-meta-sha256", o.SHA256)
	r, _, e := d.client.Object.InitiateMultipartUpload(ctx, key, &cos.InitiateMultipartUploadOptions{ObjectPutHeaderOptions: &cos.ObjectPutHeaderOptions{ContentType: o.MIME, CacheControl: "public, max-age=31536000, immutable", ContentDisposition: disposition(o.MIME), XOptionHeader: &h}})
	if e != nil {
		return "", e
	}
	return r.UploadID, nil
}
func (d *cosDriver) Part(ctx context.Context, key, id string, number int, body io.ReadSeeker, size int64) (string, error) {
	r, e := d.client.Object.UploadPart(ctx, key, id, number, body, &cos.ObjectUploadPartOptions{ContentLength: size})
	if e != nil {
		return "", e
	}
	return r.Header.Get("ETag"), nil
}
func (d *cosDriver) Complete(ctx context.Context, key, id string, parts []Part) error {
	p := make([]cos.Object, 0, len(parts))
	for _, v := range parts {
		p = append(p, cos.Object{PartNumber: v.Number, ETag: v.ETag})
	}
	h := http.Header{}
	h.Set("x-cos-forbid-overwrite", "true")
	_, _, e := d.client.Object.CompleteMultipartUpload(ctx, key, id, &cos.CompleteMultipartUploadOptions{Parts: p, XOptionHeader: &h})
	return e
}
func (d *cosDriver) Remove(ctx context.Context, key string) error {
	_, e := d.client.Object.Delete(ctx, key)
	return e
}
func (d *cosDriver) Abort(ctx context.Context, key, id string) error {
	_, e := d.client.Object.AbortMultipartUpload(ctx, key, id)
	if absent(e) {
		return nil
	}
	return e
}

type s3Driver struct {
	client *s3.Client
	bucket string
}

func (d *s3Driver) Head(ctx context.Context, key string) (*Object, error) {
	r, e := d.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &d.bucket, Key: &key})
	if absent(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	size := int64(0)
	if r.ContentLength != nil {
		size = *r.ContentLength
	}
	return &Object{r.Metadata["sedgeblog"], r.Metadata["sha256"], size, str(r.ContentType)}, nil
}
func (d *s3Driver) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	r, e := d.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &d.bucket, Key: &key})
	if e != nil {
		return nil, e
	}
	return r.Body, nil
}
func (d *s3Driver) Check(ctx context.Context) error {
	_, e := d.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &d.bucket})
	return e
}
func (d *s3Driver) Initiate(ctx context.Context, key string, o Object) (string, error) {
	r, e := d.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &d.bucket, Key: &key, ContentType: &o.MIME, CacheControl: ptr("public, max-age=31536000, immutable"), ContentDisposition: ptr(disposition(o.MIME)), Metadata: map[string]string{"sedgeblog": o.Owner, "sha256": o.SHA256}})
	if e != nil {
		return "", e
	}
	if str(r.UploadId) == "" {
		return "", errors.New("upload identifier absent")
	}
	return *r.UploadId, nil
}
func (d *s3Driver) Part(ctx context.Context, key, id string, number int, body io.ReadSeeker, size int64) (string, error) {
	r, e := d.client.UploadPart(ctx, &s3.UploadPartInput{Bucket: &d.bucket, Key: &key, UploadId: &id, PartNumber: ptr(int32(number)), Body: body, ContentLength: &size})
	if e != nil {
		return "", e
	}
	return str(r.ETag), nil
}
func (d *s3Driver) Complete(ctx context.Context, key, id string, parts []Part) error {
	p := make([]s3types.CompletedPart, 0, len(parts))
	for _, v := range parts {
		p = append(p, s3types.CompletedPart{PartNumber: ptr(int32(v.Number)), ETag: ptr(v.ETag)})
	}
	_, e := d.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: &d.bucket, Key: &key, UploadId: &id, MultipartUpload: &s3types.CompletedMultipartUpload{Parts: p}, IfNoneMatch: ptr("*")})
	if e != nil {
		var status interface{ HTTPStatusCode() int }
		var code interface{ ErrorCode() string }
		if (errors.As(e, &status) && status.HTTPStatusCode() == 412) || (errors.As(e, &code) && code.ErrorCode() == "PreconditionFailed") {
			return &WriteConflict{ObjectMismatch{"远端已存在同名对象，条件写入已拒绝覆盖"}}
		}
	}
	return e
}
func (d *s3Driver) Remove(ctx context.Context, key string) error {
	_, e := d.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &d.bucket, Key: &key})
	return e
}
func (d *s3Driver) Abort(ctx context.Context, key, id string) error {
	_, e := d.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &d.bucket, Key: &key, UploadId: &id})
	if absent(e) {
		return nil
	}
	return e
}

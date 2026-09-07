package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

type ObjectMismatch struct{ Message string }

func (e *ObjectMismatch) Error() string { return e.Message }

type WriteConflict struct{ ObjectMismatch }
type DeliveryError struct{ Message string }

func (e *DeliveryError) Error() string { return e.Message }
func mismatch(s string) error          { return &ObjectMismatch{s} }

const PartBytes int64 = 5 * 1024 * 1024

type ManagedStorage struct {
	Identity, Prefix, PublicURL string
	Driver                      ObjectDriver
	DeliveryClient              *http.Client
}

func (s *Service) Adapter(ctx context.Context, b Binding, forProbe bool) (*ManagedStorage, error) {
	c, e := s.Config(ctx, b)
	if e != nil {
		return nil, e
	}
	if !forProbe {
		if e = s.AssertWriteCapability(ctx, b); e != nil {
			return nil, e
		}
	}
	if b.Driver == "local-bundle" {
		return nil, fail(409, "LOCAL_DELIVERY", "本地素材由站点构建交付")
	}
	if b.Driver == "oss" && !strings.Contains(c.Endpoint, "://") {
		c.Endpoint = "https://" + c.Endpoint
	}
	if _, e = ValidateURL(c.Endpoint, b.Driver == "s3", false, s.options.PrivateCIDRs); e != nil {
		return nil, e
	}
	credentials, e := s.Credentials(ctx, c.CredentialRef)
	if e != nil {
		return nil, e
	}
	var driver ObjectDriver
	if s.options.DriverFactory != nil {
		driver, e = s.options.DriverFactory(b.Driver, c, credentials)
	} else {
		driver, e = CloudDriver(b.Driver, c, credentials, HTTPClient(b.Driver == "s3", s.options.PrivateCIDRs))
	}
	if e != nil {
		return nil, e
	}
	return &ManagedStorage{b.Identity, c.Prefix, c.PublicBaseURL, driver, HTTPClient(false, s.options.PrivateCIDRs)}, nil
}
func (m *ManagedStorage) guardKey(key string) error {
	if !strings.HasPrefix(key, m.Prefix+"/") || strings.ContainsAny(key, "\\?#") {
		return mismatch("对象路径不属于此存储位置")
	}
	for _, r := range key {
		if r < 32 {
			return mismatch("对象路径不属于此存储位置")
		}
	}
	for _, s := range strings.Split(key, "/") {
		if s == "" || s == "." || s == ".." {
			return mismatch("对象路径不属于此存储位置")
		}
	}
	return nil
}
func (m *ManagedStorage) Check(ctx context.Context) error {
	e := m.Driver.Check(ctx)
	if e == nil {
		return nil
	}
	var wrong *ObjectMismatch
	if errors.As(e, &wrong) {
		return e
	}
	return errors.New("存储读取或防覆盖检查未完成，请核对服务端权限")
}
func (m *ManagedStorage) Inspect(ctx context.Context, key string, expected Object) (bool, error) {
	if e := m.guardKey(key); e != nil {
		return false, e
	}
	head, e := m.Driver.Head(ctx, key)
	if e != nil {
		return false, errors.New("素材状态暂时无法核对")
	}
	if head == nil {
		return false, nil
	}
	if head.Owner != expected.Owner || head.SHA256 != expected.SHA256 || head.Size != expected.Size || strings.Split(head.MIME, ";")[0] != expected.MIME {
		return false, mismatch("远端素材归属、大小或类型不一致，不能覆盖")
	}
	body, e := m.Driver.Get(ctx, key)
	if e != nil {
		return false, errors.New("素材内容暂时无法核对")
	}
	defer body.Close()
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(body, expected.Size+1))
	if e != nil {
		return false, errors.New("素材内容暂时无法核对")
	}
	if n != expected.Size || hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
		return false, mismatch("远端素材摘要不一致")
	}
	return true, nil
}
func (m *ManagedStorage) NormalizeCheckpoint(raw json.RawMessage, key string, expected Object) (*Checkpoint, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var c Checkpoint
	if json.Unmarshal(raw, &c) != nil {
		return nil, mismatch("续传记录与素材绑定不一致")
	}
	if c.Version == 0 {
		var old struct {
			UploadID  string `json:"uploadId"`
			Name      string `json:"name"`
			FileSize  int64  `json:"fileSize"`
			PartSize  int64  `json:"partSize"`
			DoneParts []Part `json:"doneParts"`
		}
		if json.Unmarshal(raw, &old) != nil || old.UploadID == "" || old.Name != key || old.FileSize != expected.Size || old.PartSize != PartBytes {
			return nil, mismatch("原续传记录与素材绑定不一致")
		}
		c = Checkpoint{1, m.Identity, key, expected.SHA256, expected.Size, old.UploadID, old.DoneParts}
		for i := 0; i < len(c.Parts); i++ {
			for j := i + 1; j < len(c.Parts); j++ {
				if c.Parts[j].Number < c.Parts[i].Number {
					c.Parts[i], c.Parts[j] = c.Parts[j], c.Parts[i]
				}
			}
		}
	}
	if c.Version != 1 || c.Identity != m.Identity || c.Key != key || c.SHA256 != expected.SHA256 || c.Size != expected.Size || c.UploadID == "" || c.Parts == nil || int64(len(c.Parts)) > (expected.Size+PartBytes-1)/PartBytes {
		return nil, mismatch("续传记录与素材绑定不一致")
	}
	for i, p := range c.Parts {
		if p.Number != i+1 || p.ETag == "" {
			return nil, mismatch("续传记录与素材绑定不一致")
		}
	}
	return &c, nil
}
func (m *ManagedStorage) Write(ctx context.Context, key, path string, expected Object, raw json.RawMessage, save func(Checkpoint) error) error {
	if e := m.guardKey(key); e != nil {
		return e
	}
	c, e := m.NormalizeCheckpoint(raw, key, expected)
	if e != nil {
		return e
	}
	if e = m.Check(ctx); e != nil {
		return e
	}
	if c == nil {
		id, e := m.Driver.Initiate(ctx, key, expected)
		if e != nil {
			return errors.New("素材传输未完成，请核对后重试")
		}
		if id == "" {
			return errors.New("素材传输未完成，请核对后重试")
		}
		c = &Checkpoint{1, m.Identity, key, expected.SHA256, expected.Size, id, []Part{}}
		if e = save(*c); e != nil {
			return e
		}
	} else {
		if e = save(*c); e != nil {
			return e
		}
	}
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	stat, e := f.Stat()
	if e != nil || !stat.Mode().IsRegular() || stat.Size() != expected.Size {
		return mismatch("本地素材与传输绑定不一致")
	}
	for i := len(c.Parts); int64(i)*PartBytes < expected.Size; i++ {
		start := int64(i) * PartBytes
		size := min(PartBytes, expected.Size-start)
		body := io.NewSectionReader(f, start, size)
		etag, e := m.Driver.Part(ctx, key, c.UploadID, i+1, body, size)
		if e != nil || etag == "" {
			return errors.New("素材传输未完成，请核对后重试")
		}
		c.Parts = append(c.Parts, Part{i + 1, etag})
		if e = save(*c); e != nil {
			return e
		}
	}
	if e = m.Driver.Complete(ctx, key, c.UploadID, c.Parts); e != nil {
		var wrong *ObjectMismatch
		var conflict *WriteConflict
		if errors.As(e, &wrong) || errors.As(e, &conflict) {
			return e
		}
		return errors.New("素材传输未完成，请核对后重试")
	}
	return nil
}
func (m *ManagedStorage) AbortOwnedUpload(ctx context.Context, key string, expected Object, raw json.RawMessage) error {
	if e := m.guardKey(key); e != nil {
		return e
	}
	c, e := m.NormalizeCheckpoint(raw, key, expected)
	if e != nil {
		return e
	}
	if c == nil {
		return nil
	}
	if e = m.Driver.Abort(ctx, key, c.UploadID); e != nil {
		return errors.New("探针分片清理未完成")
	}
	return nil
}
func (m *ManagedStorage) RemoveOwned(ctx context.Context, key string, expected Object) error {
	exists, e := m.Inspect(ctx, key, expected)
	if e != nil {
		return e
	}
	if exists {
		if e = m.Driver.Remove(ctx, key); e != nil {
			return errors.New("探针清理未完成，请稍后核对")
		}
	}
	return nil
}
func (m *ManagedStorage) VerifyDelivery(ctx context.Context, url string, expected Object, download bool) error {
	invalid := func() error {
		return &DeliveryError{"媒体来源的类型、下载或分段响应未通过检查，请管理员核对交付设置"}
	}
	if !strings.HasPrefix(url, m.PublicURL+"/") {
		return &DeliveryError{"素材地址不属于当前存储位置"}
	}
	if _, e := ValidateURL(url, false, true, ""); e != nil {
		return invalid()
	}
	client := m.DeliveryClient
	if client == nil {
		client = HTTPClient(false, "")
	}
	request := func(method string, rangeHeader string) (*http.Response, int64, error) {
		r, e := http.NewRequestWithContext(ctx, method, url, nil)
		if e != nil {
			return nil, 0, e
		}
		r.Header.Set("Accept-Encoding", "identity")
		if rangeHeader != "" {
			r.Header.Set("Range", rangeHeader)
		}
		res, e := client.Do(r)
		if e != nil {
			return nil, 0, e
		}
		defer res.Body.Close()
		n, e := io.Copy(io.Discard, io.LimitReader(res.Body, 1025))
		if n > 1024 {
			return nil, n, errors.New("response too large")
		}
		return res, n, e
	}
	r, _, e := request("HEAD", "")
	if e != nil {
		return invalid()
	}
	if r.StatusCode != 200 || strings.Split(r.Header.Get("Content-Type"), ";")[0] != expected.MIME || r.ContentLength != expected.Size || strings.ToLower(r.Header.Get("X-Content-Type-Options")) != "nosniff" || (download && !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Disposition")), "attachment")) {
		return invalid()
	}
	if strings.HasPrefix(expected.MIME, "audio/") || strings.HasPrefix(expected.MIME, "video/") {
		r, n, e := request("GET", "bytes=0-0")
		if e != nil || r.StatusCode != 206 || n != 1 || r.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-0/%d", expected.Size) {
			return invalid()
		}
	}
	return nil
}

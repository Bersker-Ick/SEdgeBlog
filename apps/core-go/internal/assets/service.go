// Package assets owns authoring uploads, immutable media versions and durable
// asset jobs. Heavy inspection, image decoding and scanning run in executors.
package assets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"golang.org/x/sys/unix"
)

type Executor interface {
	Enqueue(context.Context, string, string) (string, error)
	Await(context.Context, string) (string, error)
}
type Options struct {
	DeliverObject         DeliverObject
	Root                  string
	StorageMaxBytes       int64
	ImageProcessorVersion string
	Executors             Executor
	Available             func(string) bool
	AVIF                  bool
	Now                   func() time.Time
	LegacyExecutors       map[string]Executor
	LegacyProcessor       func(context.Context, string, string, protocol.ImageRecipe) (string, error)
	BodyMediaReferences   func(context.Context, string, string) ([]string, error)
}
type Service struct {
	DB       *database.Store
	Security *security.Service
	Storage  *storage.Service
	options  Options
}

func New(db *database.Store, auth *security.Service, store *storage.Service, options Options) *Service {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.StorageMaxBytes <= 0 {
		options.StorageMaxBytes = 10 << 30
	}
	if options.Root == "" {
		options.Root = filepath.Join(filepath.Dir(db.Path), "assets")
	}
	options.Root, _ = filepath.Abs(options.Root)
	return &Service{db, auth, store, options}
}
func (s *Service) Root() string                   { return s.options.Root }
func (s *Service) now() string                    { return s.options.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
func (s *Service) stamp(t time.Time) string       { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
func fail(status int, code, message string) error { return apierr.New(status, code, message) }
func jsonText(v any) string                       { b, _ := json.Marshal(v); return string(b) }
func parse(schema string, raw, dst any) (cryptox.OrderedObject, error) {
	o, e := contracts.ParseObject(schema, raw)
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
	b, e := io.ReadAll(io.LimitReader(r.Body, (2<<20)+1))
	if e != nil {
		return nil, e
	}
	if len(b) > 2<<20 {
		return nil, fail(413, "TOO_LARGE", "请求内容过大")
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
func (s *Service) Source(ctx context.Context, id string) (database.Row, error) {
	r, e := s.DB.One(ctx, "SELECT * FROM asset_sources WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, fail(404, "ASSET_MISSING", "素材不存在")
	}
	return r, nil
}
func (s *Service) AuthorizeAsset(ctx context.Context, p *security.Principal, id string, write bool) (database.Row, error) {
	capability := "media.read"
	if write {
		capability = "media.write"
	}
	fresh, e := s.Security.Authorize(ctx, p, capability, security.Resource{})
	if e != nil {
		return nil, e
	}
	source, e := s.Source(ctx, id)
	if e != nil {
		return nil, e
	}
	if fresh.Role != "owner" && fresh.Role != "admin" && source.String("account_id") != fresh.AccountID && !(source.Bool("shared") && !write) {
		return nil, fail(404, "ASSET_MISSING", "素材不存在或无权访问")
	}
	return source, nil
}
func (s *Service) Binding(ctx context.Context, entity, id string) (storage.Binding, error) {
	r, e := s.DB.One(ctx, "SELECT binding FROM asset_storage_bindings WHERE entity_type=? AND entity_id=?", entity, id)
	if e != nil {
		return storage.Binding{}, e
	}
	if r == nil {
		return s.Storage.LegacyBinding(ctx)
	}
	var b storage.Binding
	e = json.Unmarshal([]byte(r.String("binding")), &b)
	return b, e
}
func (s *Service) bindStorage(ctx context.Context, entity, id string, b storage.Binding) error {
	_, e := s.DB.Exec(ctx, "INSERT INTO asset_storage_bindings VALUES(?,?,?)", entity, id, jsonText(b))
	return e
}
func (s *Service) storageFields(ctx context.Context, versionID string) (map[string]any, error) {
	b, e := s.Binding(ctx, "version", versionID)
	if e != nil {
		return nil, e
	}
	p, e := s.DB.One(ctx, "SELECT name FROM storage_policies WHERE id=?", b.PolicyID)
	if e != nil {
		return nil, e
	}
	name := p.String("name")
	if name == "" {
		name = "原存储"
	}
	delivery := "external"
	if b.Driver == "local-bundle" {
		delivery = "bundled"
	}
	return map[string]any{"storagePolicyId": b.PolicyID, "storageName": name, "deliveryMode": delivery}, nil
}

var assetPath = regexp.MustCompile(`^(sources|versions|uploads)/[a-f0-9-]{36}/[a-zA-Z0-9_.-]+$`)

func FilePath(root, path string) (string, error) {
	if !assetPath.MatchString(path) {
		return "", errors.New("asset path invalid")
	}
	root, e := filepath.Abs(root)
	if e != nil {
		return "", e
	}
	target := filepath.Join(root, filepath.FromSlash(path))
	if !strings.HasPrefix(target, root+string(filepath.Separator)) {
		return "", errors.New("asset path escapes root")
	}
	// Reject existing symlink components, including the configured root. Missing
	// descendants are permitted so the same function is safe for new uploads.
	for check := target; ; check = filepath.Dir(check) {
		info, err := os.Lstat(check)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("asset path contains symlink")
		}
		if check == root {
			break
		}
	}
	return target, nil
}
func (s *Service) path(path string) (string, error) { return FilePath(s.options.Root, path) }
func DigestFile(path string) (size int64, digest string, err error) {
	info, e := os.Lstat(path)
	if e != nil {
		return 0, "", e
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return 0, "", errors.New("asset file is not regular")
	}
	f, e := os.Open(path)
	if e != nil {
		return 0, "", e
	}
	defer f.Close()
	actual, e := f.Stat()
	if e != nil || !os.SameFile(info, actual) {
		return 0, "", errors.New("asset file changed")
	}
	h := sha256.New()
	n, e := io.Copy(h, f)
	if e != nil {
		return 0, "", e
	}
	if n != actual.Size() {
		return 0, "", errors.New("asset file changed")
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
func linkVerified(source, target string, size int64, digest string) error {
	if e := os.Link(source, target); e != nil && !errors.Is(e, os.ErrExist) {
		return e
	}
	n, hash, e := DigestFile(target)
	if e != nil {
		return e
	}
	if n != size || hash != digest {
		return &storage.ObjectMismatch{Message: "版本文件与处理结果不同，不能覆盖"}
	}
	return nil
}
func (s *Service) quota(ctx context.Context, additional int64) error {
	r, e := s.DB.One(ctx, "SELECT (SELECT COALESCE(sum(size),0) FROM asset_sources)+(SELECT COALESCE(sum(size),0) FROM asset_files) used,(SELECT COALESCE(sum(size),0) FROM asset_uploads WHERE state IN ('receiving','validating') AND expires_at>?) reserved", s.now())
	if e != nil {
		return e
	}
	if r.Int("used")+r.Int("reserved")+additional > s.options.StorageMaxBytes {
		return fail(507, "ASSET_QUOTA", "素材存储空间已达上限，请联系管理员扩容")
	}
	return nil
}
func (s *Service) space(ctx context.Context, additional int64) error {
	if e := os.MkdirAll(s.options.Root, 0700); e != nil {
		return e
	}
	var disk unix.Statfs_t
	if e := unix.Statfs(s.options.Root, &disk); e != nil {
		return e
	}
	free := int64(disk.Bavail) * int64(disk.Bsize)
	if free-additional < 512<<20 {
		return fail(507, "ASSET_DISK_FULL", "磁盘空间不足，请联系管理员清理后再上传")
	}
	return s.quota(ctx, additional)
}
func declared(name, mime string, size int64) (protocol.AssetType, error) {
	t, e := protocol.DeclaredType(name, mime, size)
	if e != nil {
		if e.Error() == "size" {
			return t, fail(413, "ASSET_SIZE", "文件超过该类型的大小限制")
		}
		return t, fail(400, "ASSET_TYPE", "文件名与类型不匹配，请选择 PNG、JPEG、GIF、WebP、MP3、M4A、OGG、MP4、WebM 或 PDF")
	}
	return t, nil
}
func validateType(path, name, mime string, size int64) error {
	t, e := declared(name, mime, size)
	if e != nil {
		return e
	}
	f, e := os.Open(path)
	if e != nil {
		return fail(400, "ASSET_FILE", "上传文件不完整，请重新选择")
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() != size {
		return fail(400, "ASSET_FILE", "上传文件不完整，请重新选择")
	}
	head := make([]byte, 4096)
	n, _ := io.ReadFull(f, head)
	found, _ := protocol.Signature(head[:n])
	if found != t.Canonical {
		return fail(400, "ASSET_SIGNATURE", "文件内容与名称或声明类型不符，请重新导出文件")
	}
	return nil
}
func (s *Service) audit(ctx context.Context, action, id string) error {
	auditID, e := database.NewID()
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, action, id, s.now())
	return e
}
func (s *Service) available(kind string) bool {
	return s.options.Executors != nil && s.options.Available != nil && s.options.Available(kind)
}
func cloneMap(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}
func merge(out map[string]any, values map[string]any) {
	for k, v := range values {
		out[k] = v
	}
}

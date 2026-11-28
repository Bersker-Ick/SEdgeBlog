// Package build schedules the fixed Astro executor and commits checked static
// artifacts. The resident core never starts Node or executes theme source.
package build

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/archiveio"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

type Object = cryptox.OrderedObject
type File struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type ThemeIdentity struct {
	PackageDigest string `json:"packageDigest"`
	RuntimeDigest string `json:"runtimeDigest"`
}
type Manifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	ReleaseID     string          `json:"releaseId"`
	Generation    int64           `json:"generation"`
	BundleSHA256  string          `json:"bundleSha256"`
	Files         []File          `json:"files"`
	SHA256        string          `json:"sha256"`
	Theme         *ThemeIdentity  `json:"theme,omitempty"`
	BuiltBy       json.RawMessage `json:"builtBy,omitempty"`
}
type Artifact struct {
	Directory string   `json:"directory"`
	Manifest  Manifest `json:"manifest"`
}
type Service struct {
	DB           *database.Store
	Executors    *executor.Manager
	AssetRoot    string
	ThemeArchive func(context.Context, string) (string, error)
	// Builder runs the same build on a paired device when Placement selects it.
	Builder BuilderSource
	// Placement resolves the frozen setting; nil keeps the local executor path.
	Placement func(context.Context) (string, error)
	// BuilderAwait bounds one device wait so the release worker can requeue and
	// serve other work instead of blocking for the whole lease.
	BuilderAwait time.Duration
	locks        [64]sync.Mutex
}

func field(k string, v any) cryptox.Field { return cryptox.Field{Name: k, Value: v} }
func value(o Object, k string) any {
	for _, f := range o {
		if f.Name == k {
			return f.Value
		}
	}
	return nil
}
func text(o Object, k string) string { s, _ := value(o, k).(string); return s }
func integer(v any) int64 {
	switch n := v.(type) {
	case float64:
		if n == float64(int64(n)) {
			return int64(n)
		}
	case int:
		return int64(n)
	case int64:
		return n
	case json.Number:
		parsed, e := n.Int64()
		if e == nil {
			return parsed
		}
	}
	return -1
}
func encode(v any) ([]byte, error)      { return cryptox.EncodeLegacyJSON(v) }
func hash(b []byte) string              { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func failed(code, message string) error { return apierr.New(409, code, message) }

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var privatePath = regexp.MustCompile(`(?i)(^|/)(?:\.git|node_modules)(?:/|$)|(^|/)(?:\.env(?:\..*)?|.*\.(?:sqlite|db|pem|key))$`)

func FilesJSON(files []File) ([]byte, error) {
	rows := make([]any, len(files))
	for i, f := range files {
		rows[i] = Object{field("path", f.Path), field("bytes", f.Bytes), field("sha256", f.SHA256)}
	}
	return encode(rows)
}
func Inventory(directory string) ([]File, error) {
	info, e := os.Lstat(directory)
	if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, failed("UNSAFE_ARTIFACT", "产物目录无效")
	}
	files := []File{}
	folded := map[string]bool{}
	total := int64(0)
	e = filepath.WalkDir(directory, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if path == directory {
			return nil
		}
		name, e := filepath.Rel(directory, path)
		if e != nil {
			return e
		}
		name = filepath.ToSlash(name)
		if e = archiveio.SafePath(name, true); e != nil {
			return failed("UNSAFE_ARTIFACT", "产物路径无效")
		}
		if folded[strings.ToLower(name)] {
			return failed("UNSAFE_ARTIFACT", "产物路径存在大小写冲突")
		}
		folded[strings.ToLower(name)] = true
		info, e := d.Info()
		if e != nil {
			return e
		}
		if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return failed("UNSAFE_ARTIFACT", "产物不能包含链接或特殊文件")
		}
		if info.IsDir() {
			return nil
		}
		if privatePath.MatchString(name) {
			return failed("PRIVATE_ARTIFACT", "产物包含不允许发布的文件")
		}
		if info.Size() > archiveio.ArtifactLimits.File || total+info.Size() > archiveio.ArtifactLimits.Expanded || len(files) >= archiveio.ArtifactLimits.Count {
			return failed("ARTIFACT_SIZE", "最终站点超过当前部署包处理预算，请减少随站素材或转存到对象存储")
		}
		total += info.Size()
		f, e := os.Open(path)
		if e != nil {
			return e
		}
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(f, info.Size()+1))
		f.Close()
		if e != nil || n != info.Size() {
			return failed("ARTIFACT_CHANGED", "产物读取期间发生变化")
		}
		files = append(files, File{name, n, hex.EncodeToString(h.Sum(nil))})
		return nil
	})
	if e != nil {
		return nil, e
	}
	order := collate.New(language.English)
	sort.Slice(files, func(i, j int) bool { return order.CompareString(files[i].Path, files[j].Path) < 0 })
	return files, nil
}
func readManifest(path string) (Manifest, error) {
	var m Manifest
	f, e := os.Open(path)
	if e != nil {
		return m, e
	}
	defer f.Close()
	decoder := json.NewDecoder(io.LimitReader(f, 8<<20+1))
	e = decoder.Decode(&m)
	if e != nil {
		return m, e
	}
	if m.SchemaVersion != 1 || !idPattern.MatchString(m.ReleaseID) || m.Generation < 0 || !digestPattern.MatchString(m.BundleSHA256) || !digestPattern.MatchString(m.SHA256) {
		return m, failed("ARTIFACT_CHANGED", "冻结产物清单格式无效")
	}
	return m, nil
}
func verifyManifest(directory string, m Manifest) error {
	actual, e := Inventory(directory)
	if e != nil {
		return e
	}
	if len(actual) != len(m.Files) {
		return failed("ARTIFACT_CHANGED", "冻结产物文件数量不匹配")
	}
	byPath := map[string]File{}
	for _, f := range actual {
		byPath[f.Path] = f
	}
	seen := map[string]bool{}
	for _, f := range m.Files {
		if seen[f.Path] || byPath[f.Path] != f {
			return failed("ARTIFACT_CHANGED", "冻结产物摘要不匹配")
		}
		seen[f.Path] = true
	}
	encoded, e := FilesJSON(m.Files)
	if e != nil {
		return e
	}
	if hash(encoded) != m.SHA256 {
		return failed("ARTIFACT_CHANGED", "冻结产物清单摘要不匹配")
	}
	return nil
}
func VerifyArtifact(directory, releaseID string) (*Artifact, error) {
	m, e := readManifest(directory + ".manifest.json")
	if e != nil {
		return nil, e
	}
	if m.ReleaseID != releaseID {
		return nil, failed("RELEASE_MISMATCH", "产物发布身份不匹配")
	}
	if e = verifyManifest(directory, m); e != nil {
		return nil, e
	}
	return &Artifact{directory, m}, nil
}
func PublicBundle(bundle Object) Object {
	out := append(Object{}, bundle...)
	for i, f := range out {
		if f.Name != "localAssets" {
			continue
		}
		files, _ := f.Value.([]any)
		public := make([]any, len(files))
		for j, v := range files {
			file, _ := v.(Object)
			copy := Object{}
			for _, field := range file {
				if field.Name != "sourcePath" {
					copy = append(copy, field)
				}
			}
			public[j] = copy
		}
		out[i].Value = public
	}
	return out
}
func writeFile(path string, b []byte) error {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	closeError := f.Close()
	if e != nil {
		return e
	}
	return closeError
}
func syncDir(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func (s *Service) Build(ctx context.Context, bundle Object, outputDirectory string) (*Artifact, error) {
	source, e := encode(bundle)
	if e != nil {
		return nil, e
	}
	sourceHash := hash(source)
	releaseID := text(bundle, "releaseId")
	if !idPattern.MatchString(releaseID) {
		return nil, failed("INVALID_RELEASE", "发布身份格式错误")
	}
	directory, e := filepath.Abs(outputDirectory)
	if e != nil {
		return nil, e
	}
	key := sha256.Sum256([]byte(directory))
	lock := &s.locks[int(key[0])%len(s.locks)]
	lock.Lock()
	defer lock.Unlock()
	pending := directory + ".manifest.pending.json"
	if _, e = os.Lstat(directory); e == nil {
		stored, e := readManifest(directory + ".manifest.json")
		if os.IsNotExist(e) {
			stored, e = readManifest(pending)
			if e != nil {
				return nil, e
			}
			if stored.BundleSHA256 != sourceHash || stored.ReleaseID != releaseID {
				return nil, failed("ARTIFACT_EXISTS", "既有产物不属于当前冻结包")
			}
			if e = verifyManifest(directory, stored); e != nil {
				return nil, e
			}
			if e = os.Rename(pending, directory+".manifest.json"); e != nil {
				return nil, e
			}
			if e = syncDir(filepath.Dir(directory)); e != nil {
				return nil, e
			}
		} else if e != nil {
			return nil, e
		}
		if stored.BundleSHA256 != sourceHash {
			return nil, failed("ARTIFACT_EXISTS", "既有产物不属于当前冻结包")
		}
		return VerifyArtifact(directory, releaseID)
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	for _, sidecar := range []string{directory + ".manifest.json", pending} {
		stored, e := readManifest(sidecar)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if stored.BundleSHA256 != sourceHash || stored.ReleaseID != releaseID {
			return nil, failed("ARTIFACT_EXISTS", "输出位置已有其他冻结包的记录")
		}
		if e = os.Remove(sidecar); e != nil {
			return nil, e
		}
	}
	if integer(value(bundle, "schemaVersion")) != 2 {
		return nil, failed("LEGACY_RUNTIME_REQUIRED", "旧版发布只能复用已保存且校验通过的产物；精确重建需要恢复原版本构建环境")
	}
	theme, ok := value(bundle, "theme").(Object)
	if !ok {
		return nil, failed("THEME_BUILD_INPUT", "主题构建输入缺少冻结外观")
	}
	if _, e = contracts.Parse("ThemeSnapshotSchema", theme); e != nil {
		return nil, e
	}
	if s.ThemeArchive == nil || s.DB == nil {
		return nil, apierr.New(503, "EXECUTOR_UNAVAILABLE", "网站构建服务尚未配置")
	}
	if e = os.MkdirAll(filepath.Dir(directory), 0700); e != nil {
		return nil, e
	}
	work, e := os.MkdirTemp(filepath.Dir(directory), ".build-")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(work)
	placement := "local"
	if s.Placement != nil {
		if placement, e = s.Placement(ctx); e != nil {
			return nil, e
		}
	}
	row, e := s.DB.One(ctx, "SELECT * FROM go_artifact_builds WHERE output_dir=?", directory)
	if e != nil {
		return nil, e
	}
	task, builderTask := "", ""
	if row != nil {
		if row.String("bundle_sha256") != sourceHash || row.String("release_id") != releaseID {
			return nil, failed("ARTIFACT_EXISTS", "构建位置已绑定其他冻结包")
		}
		task = row.String("executor_task_id")
		builderTask = row.String("builder_task_id")
	}
	var archive string
	var builtBy json.RawMessage
	if placement == "builder" {
		if s.Builder == nil {
			return nil, apierr.New(503, "BUILDER_UNAVAILABLE", "本机构建服务尚未配置")
		}
		if builderTask == "" {
			themeArchive, e := s.ThemeArchive(ctx, text(theme, "packageDigest"))
			if e != nil {
				return nil, e
			}
			public, e := encode(PublicBundle(bundle))
			if e != nil {
				return nil, e
			}
			builderTask, e = s.Builder.EnqueueBuild(ctx, BuilderRequest{ReleaseID: releaseID, Generation: integer(value(bundle, "generation")), BundleJSON: public, BundleSHA256: sourceHash, ThemeArchivePath: themeArchive, ThemePackageDigest: text(theme, "packageDigest"), RuntimeDigest: text(theme, "runtimeDigest")})
			if e != nil {
				return nil, e
			}
			if row == nil {
				_, e = s.DB.Exec(ctx, "INSERT INTO go_artifact_builds(output_dir,bundle_sha256,release_id,executor_task_id,builder_task_id,built_by,created_at) VALUES(?,?,?,NULL,?,'',?)", directory, sourceHash, releaseID, builderTask, database.Now())
			} else {
				_, e = s.DB.Exec(ctx, "UPDATE go_artifact_builds SET builder_task_id=? WHERE output_dir=?", builderTask, directory)
			}
			if e != nil {
				return nil, e
			}
		}
		archive, builtBy, e = s.waitForDevice(ctx, builderTask)
		if e != nil {
			return nil, e
		}
		if len(builtBy) > 0 {
			if _, e = s.DB.Exec(ctx, "UPDATE go_artifact_builds SET built_by=? WHERE output_dir=?", string(builtBy), directory); e != nil {
				return nil, e
			}
		}
	} else {
		if s.Executors == nil {
			return nil, apierr.New(503, "EXECUTOR_UNAVAILABLE", "网站构建服务尚未配置")
		}
		if task == "" {
			themeArchive, e := s.ThemeArchive(ctx, text(theme, "packageDigest"))
			if e != nil {
				return nil, e
			}
			public, e := encode(PublicBundle(bundle))
			if e != nil {
				return nil, e
			}
			bundlePath := filepath.Join(work, "bundle.json")
			if e = writeFile(bundlePath, public); e != nil {
				return nil, e
			}
			input := filepath.Join(work, "input")
			if e = executor.CreateInput(input, "build", map[string]string{"bundle.json": bundlePath, "theme.zip": themeArchive}); e != nil {
				return nil, e
			}
			task, e = s.Executors.EnqueueBuildLinked(ctx, text(theme, "runtimeDigest"), input, func(ctx context.Context, task string) error {
				_, err := s.DB.Exec(ctx, "INSERT INTO go_artifact_builds(output_dir,bundle_sha256,release_id,executor_task_id,built_by,created_at) VALUES(?,?,?,?,'',?)", directory, sourceHash, releaseID, task, database.Now())
				return err
			})
			if e != nil {
				return nil, e
			}
		}
		archive, e = s.Executors.Await(ctx, task)
		if e != nil {
			return nil, e
		}
	}
	dist := filepath.Join(work, "output")
	files, e := archiveio.ExtractZip(archive, dist, archiveio.ArtifactLimits, true)
	if e != nil {
		return nil, failed("THEME_OUTPUT_INVALID", "主题产物归档无效或超过处理限制")
	}
	for _, f := range files {
		lower := strings.ToLower(f.Path)
		if lower == "_media" || strings.HasPrefix(lower, "_media/") || lower == "_headers" || lower == "_redirects" || lower == "_worker.js" || lower == "_routes.json" || lower == "edgeone.json" {
			return nil, failed("THEME_OUTPUT_RESERVED", "主题产物占用平台保留的素材路径或响应头配置")
		}
	}
	if e = MergeBundledAssets(dist, value(bundle, "localAssets"), s.AssetRoot); e != nil {
		return nil, e
	}
	if e = WriteDeliveryHeaders(dist); e != nil {
		return nil, e
	}
	release, e := encode(Object{field("schemaVersion", 1), field("releaseId", releaseID), field("generation", value(bundle, "generation"))})
	if e != nil {
		return nil, e
	}
	if e = writeFile(filepath.Join(dist, "release.json"), release); e != nil {
		return nil, e
	}
	inventory, e := Inventory(dist)
	if e != nil {
		return nil, e
	}
	encoded, e := FilesJSON(inventory)
	if e != nil {
		return nil, e
	}
	manifest := Manifest{SchemaVersion: 1, ReleaseID: releaseID, Generation: integer(value(bundle, "generation")), BundleSHA256: sourceHash, Files: inventory, SHA256: hash(encoded), Theme: &ThemeIdentity{text(theme, "packageDigest"), text(theme, "runtimeDigest")}, BuiltBy: builtBy}
	manifestJSON, e := json.MarshalIndent(manifest, "", "  ")
	if e != nil {
		return nil, e
	}
	if e = writeFile(pending, manifestJSON); e != nil {
		return nil, e
	}
	if e = os.Rename(dist, directory); e != nil {
		return nil, e
	}
	if e = syncDir(filepath.Dir(directory)); e != nil {
		return nil, e
	}
	if e = os.Rename(pending, directory+".manifest.json"); e != nil {
		return nil, e
	}
	if e = syncDir(filepath.Dir(directory)); e != nil {
		return nil, e
	}
	if task != "" {
		_ = s.Executors.Release(ctx, task)
	}
	return &Artifact{directory, manifest}, nil
}

// Retry is an explicit business action. Unknown/live executions remain bound
// to their original task until reconciliation determines a terminal result.
func (s *Service) Retry(ctx context.Context, outputDirectory string) error {
	if s.DB == nil || s.Executors == nil {
		return apierr.New(503, "EXECUTOR_UNAVAILABLE", "网站构建服务尚未配置")
	}
	directory, e := filepath.Abs(outputDirectory)
	if e != nil {
		return e
	}
	key := sha256.Sum256([]byte(directory))
	lock := &s.locks[int(key[0])%len(s.locks)]
	lock.Lock()
	defer lock.Unlock()
	var task string
	e = s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT b.executor_task_id,t.state FROM go_artifact_builds b JOIN go_executor_tasks t ON t.id=b.executor_task_id WHERE b.output_dir=?", directory)
		if e != nil {
			return e
		}
		if row == nil {
			return apierr.New(409, "BUILD_RETRY_UNAVAILABLE", "此构建没有可重试的失败记录")
		}
		if row.String("state") != "failed" && row.String("state") != "cancelled" {
			return apierr.New(409, "BUILD_RESULT_PENDING", "构建仍在执行或核对结果，请稍后重试")
		}
		task = row.String("executor_task_id")
		if !idPattern.MatchString(task) {
			return failed("BUILD_RETRY_UNAVAILABLE", "构建任务身份无效")
		}
		if _, e = s.DB.Exec(ctx, "DELETE FROM go_artifact_builds WHERE output_dir=? AND executor_task_id=?", directory, task); e != nil {
			return e
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "build.retry", task, database.Now())
		return e
	})
	if e != nil {
		return e
	}
	// Keep the failed database/runner receipts for audit. Only this task's copied
	// input/output files are released; the next Build freezes a new execution.
	return os.RemoveAll(filepath.Join(s.Executors.Root, task))
}

// waitForDevice bounds one device wait. A pending result is not a failure: the
// release worker requeues the job and calls Build again, which reuses the same
// frozen builder task instead of enqueueing a second build.
func (s *Service) waitForDevice(ctx context.Context, task string) (string, json.RawMessage, error) {
	wait := s.BuilderAwait
	if wait <= 0 {
		wait = 25 * time.Second
	}
	attempt, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	archive, identity, e := s.Builder.AwaitBuild(attempt, task)
	if e == nil {
		return archive, identity, nil
	}
	if errors.Is(e, context.DeadlineExceeded) && ctx.Err() == nil {
		return "", nil, apierr.New(409, "BUILDER_PENDING", "等待本机构建器上传产物")
	}
	return "", nil, e
}

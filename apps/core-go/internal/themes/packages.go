package themes

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/archiveio"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

type Package struct {
	Digest    string
	Directory string
	Manifest  Object
	Settings  Object
}
type packageFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func packageFilesJSON(files []packageFile) []byte {
	values := make([]any, 0, len(files))
	for _, f := range files {
		values = append(values, Object{structField("path", f.Path), structField("bytes", f.Bytes), structField("sha256", f.SHA256)})
	}
	return raw(values)
}
func permitted(name string) bool {
	if in(name, "theme.json", "settings.schema.json", "theme-files.json", "LICENSE", "LICENSE.md", "LICENSE.txt", "README.md") {
		return true
	}
	if strings.HasPrefix(name, "screenshot.") && in(filepath.Ext(name), ".png", ".jpg", ".jpeg", ".webp") {
		return true
	}
	if strings.HasPrefix(name, "src/") && in(filepath.Ext(name), ".astro", ".ts", ".js", ".mjs", ".css", ".json") {
		return true
	}
	return strings.HasPrefix(name, "public/") && in(strings.ToLower(filepath.Ext(name)), ".png", ".jpg", ".jpeg", ".webp", ".gif", ".avif", ".svg", ".ico", ".woff", ".woff2", ".ttf", ".otf", ".mp4", ".webm", ".mp3", ".ogg", ".txt", ".json")
}
func packageInventory(root string, development bool) ([]packageFile, error) {
	info, e := os.Lstat(root)
	if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errorCode("THEME_DIRECTORY_INVALID", "主题目录不存在或不是普通目录")
	}
	files := []packageFile{}
	seen := map[string]bool{}
	total := int64(0)
	e = filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if full == root {
			return nil
		}
		name, e := filepath.Rel(root, full)
		if e != nil {
			return e
		}
		name = filepath.ToSlash(name)
		if development && ((entry.IsDir() && in(entry.Name(), "node_modules", ".git", ".sedge", ".sedge-toolchain", "dist", ".astro")) || (filepath.Dir(full) == root && (in(entry.Name(), "package.json", "package-lock.json", "theme-options.json", "theme-content.json", "tsconfig.json", ".gitignore") || strings.HasSuffix(entry.Name(), ".sedge-theme.zip")))) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if e = archiveio.SafePath(name, false); e != nil {
			return errorCode("THEME_ARCHIVE_PATH", "归档包含不安全或不受支持的文件路径")
		}
		folded := strings.ToLower(name)
		if seen[folded] {
			return errorCode("THEME_ARCHIVE_DUPLICATE", "主题目录存在大小写冲突")
		}
		seen[folded] = true
		info, e := entry.Info()
		if e != nil {
			return e
		}
		if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return errorCode("THEME_ARCHIVE_LINK", "主题不能包含链接或特殊文件")
		}
		if info.IsDir() {
			return nil
		}
		if !permitted(name) {
			return errorCode("THEME_FILE_TYPE", "主题包包含不支持的文件")
		}
		if info.Size() > archiveio.ThemeLimits.File || total+info.Size() > archiveio.ThemeLimits.Expanded || len(files) >= archiveio.ThemeLimits.Count {
			return errorCode("THEME_ARCHIVE_SIZE", "主题文件大小或数量超过限制")
		}
		total += info.Size()
		f, e := os.Open(full)
		if e != nil {
			return e
		}
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(f, info.Size()+1))
		f.Close()
		if e != nil || n != info.Size() {
			return errorCode("THEME_FILES_CHANGED", "主题文件在读取期间发生改变")
		}
		if name != "theme-files.json" {
			files = append(files, packageFile{name, n, hex.EncodeToString(h.Sum(nil))})
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	order := collate.New(language.English)
	sort.Slice(files, func(i, j int) bool { return order.CompareString(files[i].Path, files[j].Path) < 0 })
	return files, nil
}
func readSmallJSON(path string) (Object, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 128<<10+1))
	if e != nil {
		return nil, e
	}
	if len(b) > 128<<10 {
		return nil, errorCode("THEME_MANIFEST_INVALID", "主题清单或配置文件缺失、过大")
	}
	return decode(b)
}
func inspectLocal(root string) (*Package, error) {
	files, e := packageInventory(root, false)
	if e != nil {
		return nil, e
	}
	supplied, e := readSmallJSON(filepath.Join(root, "theme-files.json"))
	if e == nil {
		if integer(value(supplied, "schemaVersion")) != 1 || string(raw(value(supplied, "files"))) != string(packageFilesJSON(files)) {
			return nil, errorCode("THEME_FILES_CHANGED", "主题文件清单与实际文件不一致")
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	manifestRaw, e := readSmallJSON(filepath.Join(root, "theme.json"))
	if e != nil {
		return nil, e
	}
	manifest, e := contracts.ParseObject("ThemeManifestSchema", manifestRaw)
	if e != nil {
		return nil, errorCode("THEME_MANIFEST_INVALID", "theme.json 不符合主题清单格式")
	}
	settingsPath := strings.TrimPrefix(text(manifest, "settings"), "./")
	if e = archiveio.SafePath(settingsPath, false); e != nil {
		return nil, e
	}
	settings, e := readSmallJSON(filepath.Join(root, settingsPath))
	if e != nil {
		return nil, e
	}
	if e = InspectSettingsSchema(settings); e != nil {
		return nil, e
	}
	return &Package{hash(packageFilesJSON(files)), root, manifest, settings}, nil
}
func (s *Service) ArchivePath(digest string) (string, error) {
	if _, e := contracts.Parse("ThemeDigestSchema", digest); e != nil {
		return "", errorCode("THEME_DIGEST_INVALID", "主题摘要格式无效")
	}
	return filepath.Join(s.Root, digest+".sedge-theme.zip"), nil
}
func (s *Service) ReadPackage(ctx context.Context, digest string) (*Package, error) {
	archive, e := s.ArchivePath(digest)
	if e != nil {
		return nil, e
	}
	directory := filepath.Join(s.Root, digest)
	pkg, e := inspectLocal(directory)
	if e != nil {
		return nil, e
	}
	if pkg.Digest != digest {
		return nil, errorCode("THEME_FILES_CHANGED", "主题包与冻结摘要不一致")
	}
	// Compare the original ZIP's checked members to disk without trusting a cached
	// descriptor. Extraction is bounded and private; content is never executed.
	verify, e := database.NewID()
	if e != nil {
		return nil, e
	}
	work := filepath.Join(s.Root, ".verify-"+verify)
	var members []archiveio.File
	members, e = archiveio.ExtractZip(archive, work, archiveio.ThemeLimits, false)
	if e != nil {
		return nil, errorCode("THEME_PACKAGE_MISSING", "主题包或原归档缺失，请从备份恢复")
	}
	defer os.RemoveAll(work)
	archived, e := inspectLocal(work)
	if e != nil {
		return nil, e
	}
	if archived.Digest != digest {
		return nil, errorCode("THEME_FILES_CHANGED", "主题原归档与冻结摘要不一致")
	}
	if e = archiveio.VerifyFiles(directory, members, archiveio.ThemeLimits); e != nil {
		return nil, errorCode("THEME_FILES_CHANGED", "主题包文件与原归档不一致")
	}
	return pkg, nil
}
func (s *Service) packBuiltin(source, output string) error {
	files, e := packageInventory(source, true)
	if e != nil {
		return e
	}
	f, e := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	writer := zip.NewWriter(f)
	closeWith := func(err error) error { writer.Close(); f.Close(); return err }
	for _, file := range files {
		w, e := writer.Create(file.Path)
		if e != nil {
			return closeWith(e)
		}
		r, e := os.Open(filepath.Join(source, file.Path))
		if e != nil {
			return closeWith(e)
		}
		_, e = io.Copy(w, r)
		r.Close()
		if e != nil {
			return closeWith(e)
		}
	}
	w, e := writer.Create("theme-files.json")
	if e != nil {
		return closeWith(e)
	}
	manifest := Object{structField("schemaVersion", 1), structField("files", mustDecodeArray(packageFilesJSON(files)))}
	if _, e = w.Write(raw(manifest)); e != nil {
		return closeWith(e)
	}
	if e = writer.Close(); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	info, e := os.Stat(output)
	if e != nil {
		return e
	}
	if info.Size() > archiveio.ThemeLimits.Archive {
		return errorCode("THEME_ARCHIVE_SIZE", "主题归档超过24MiB")
	}
	return nil
}
func mustDecodeArray(b []byte) []any {
	v, e := contracts.DecodeJSON(b)
	if e != nil {
		return nil
	}
	a, _ := v.([]any)
	return a
}
func (s *Service) inspectArchive(ctx context.Context, path string) (*Package, string, error) {
	if s.Executors == nil {
		return nil, "", apierr.New(503, "EXECUTOR_UNAVAILABLE", "主题检查服务尚未配置")
	}
	work, e := os.MkdirTemp(s.Root, ".inspect-")
	if e != nil {
		return nil, "", e
	}
	defer os.RemoveAll(work)
	input := filepath.Join(work, "input")
	if e = executor.CreateInput(input, "theme-inspect", map[string]string{"theme.zip": path}); e != nil {
		return nil, "", e
	}
	task, e := s.Executors.Enqueue(ctx, "build", input)
	if e != nil {
		return nil, "", e
	}
	output, e := s.Executors.Await(ctx, task)
	if e != nil {
		return nil, task, e
	}
	f, e := os.Open(output)
	if e != nil {
		return nil, task, e
	}
	b, e := io.ReadAll(io.LimitReader(f, 256<<10+1))
	f.Close()
	if e != nil || len(b) > 256<<10 {
		return nil, task, errorCode("THEME_INSPECTION_INVALID", "主题检查结果无效")
	}
	descriptor, e := decode(b)
	if e != nil {
		return nil, task, e
	}
	manifest, mok := object(value(descriptor, "manifest"))
	settings, sok := object(value(descriptor, "settingsSchema"))
	if integer(value(descriptor, "schemaVersion")) != 1 || !mok || !sok || text(descriptor, "runtimeDigest") != s.RuntimeDigest {
		return nil, task, errorCode("THEME_INSPECTION_INVALID", "主题检查环境或结果不匹配")
	}
	if _, e = contracts.Parse("ThemeDigestSchema", text(descriptor, "packageDigest")); e != nil {
		return nil, task, e
	}
	manifest, e = contracts.ParseObject("ThemeManifestSchema", manifest)
	if e != nil {
		return nil, task, e
	}
	if e = InspectSettingsSchema(settings); e != nil {
		return nil, task, e
	}
	return &Package{Digest: text(descriptor, "packageDigest"), Manifest: manifest, Settings: settings}, task, nil
}
func (s *Service) storeArchive(ctx context.Context, path string, inspect bool) (*Package, error) {
	return s.storeArchiveExpected(ctx, path, inspect, "")
}
func (s *Service) storeArchiveExpected(ctx context.Context, path string, inspect bool, expectedDigest string) (*Package, error) {
	if e := os.MkdirAll(s.Root, 0700); e != nil {
		return nil, e
	}
	install, e := database.NewID()
	if e != nil {
		return nil, e
	}
	temporary := filepath.Join(s.Root, ".install-"+install)
	_, e = archiveio.ExtractZip(path, temporary, archiveio.ThemeLimits, false)
	if e != nil {
		return nil, errorCode("THEME_ARCHIVE_INVALID", "主题归档无效或超过处理限制")
	}
	defer os.RemoveAll(temporary)
	local, e := inspectLocal(temporary)
	if e != nil {
		return nil, e
	}
	if expectedDigest != "" && local.Digest != expectedDigest {
		return nil, errorCode("TRUST_INVALID", "主题内容与签名版本不匹配")
	}
	var task string
	if inspect {
		var checked *Package
		checked, task, e = s.inspectArchive(ctx, path)
		if e != nil {
			return nil, e
		}
		if checked.Digest != local.Digest || !same(checked.Manifest, local.Manifest) || !same(checked.Settings, local.Settings) {
			return nil, errorCode("THEME_INSPECTION_INVALID", "主题检查结果与归档不匹配")
		}
	}
	archive, _ := s.ArchivePath(local.Digest)
	directory := filepath.Join(s.Root, local.Digest)
	if _, e = os.Lstat(directory); e == nil {
		pkg, e := s.ReadPackage(ctx, local.Digest)
		if e == nil && task != "" {
			_ = s.Executors.Release(ctx, task)
		}
		return pkg, e
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if e = copyExclusive(path, archive); e != nil && !os.IsExist(e) {
		return nil, e
	}
	if e = filepath.WalkDir(temporary, func(path string, entry fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if entry.Type().IsRegular() {
			return os.Chmod(path, 0444)
		}
		return nil
	}); e != nil {
		return nil, e
	}
	if e = os.Rename(temporary, directory); e != nil {
		return nil, e
	}
	if e = syncDirectory(s.Root); e != nil {
		return nil, e
	}
	pkg, e := s.ReadPackage(ctx, local.Digest)
	if e == nil && task != "" {
		_ = s.Executors.Release(ctx, task)
	}
	return pkg, e
}
func copyExclusive(source, destination string) error {
	in, e := os.Open(source)
	if e != nil {
		return e
	}
	defer in.Close()
	out, e := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0444)
	if e != nil {
		return e
	}
	_, e = io.Copy(out, in)
	if e == nil {
		e = out.Sync()
	}
	closeErr := out.Close()
	if e != nil {
		os.Remove(destination)
		return e
	}
	return closeErr
}
func syncDirectory(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}

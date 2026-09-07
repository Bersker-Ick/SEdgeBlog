// Package archiveio handles bounded archives without buffering the archive or
// its expanded contents. It rejects links, duplicate paths and ambiguous names.
package archiveio

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type Limits struct {
	Archive, Expanded, File int64
	Count                   int
	Ratio                   float64
}

var ThemeLimits = Limits{24 << 20, 64 << 20, 8 << 20, 2000, 200}
var ArtifactLimits = Limits{96 << 20, 160 << 20, 25 << 20, 15000, 1000}

type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

var sourcePath = regexp.MustCompile(`^[A-Za-z0-9_./@-]+$`)
var artifactPath = regexp.MustCompile(`^[\p{L}\p{N}_./@~-]+$`)
var reserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(?:\.|$)`)

func SafePath(name string, artifact bool) error {
	max := 240
	pattern := sourcePath
	if artifact {
		max = 1000
		pattern = artifactPath
	}
	if name == "" || !utf8.ValidString(name) || len(utf16.Encode([]rune(name))) > max || !pattern.MatchString(name) || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
		return errors.New("unsafe archive path")
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || reserved.MatchString(part) || strings.HasSuffix(part, ".") {
			return errors.New("unsafe archive path")
		}
	}
	return nil
}

// ExtractZip writes only into a newly created directory. Any failure removes
// this operation's entire directory, never a caller's existing destination.
func ExtractZip(archive, destination string, limits Limits, artifact bool) (files []File, err error) {
	stat, err := os.Lstat(archive)
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() || stat.Size() > limits.Archive {
		return nil, errors.New("archive size limit")
	}
	input, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	if err = validateZIPMetadata(input, stat.Size(), limits, artifact); err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(input, stat.Size())
	if err != nil {
		return nil, errors.New("invalid ZIP archive")
	}
	if len(reader.File) > limits.Count {
		return nil, errors.New("archive file count limit")
	}
	seen := map[string]bool{}
	total := int64(0)
	for _, f := range reader.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() || f.Flags&1 != 0 || f.Method != zip.Store && f.Method != zip.Deflate {
			return nil, errors.New("archive links or compression not allowed")
		}
		if err = SafePath(f.Name, artifact); err != nil {
			return nil, err
		}
		if seen[f.Name] {
			return nil, errors.New("duplicate archive path")
		}
		seen[f.Name] = true
		if f.UncompressedSize64 > uint64(limits.File) || f.UncompressedSize64 > uint64(limits.Expanded) || f.CompressedSize64 > uint64(limits.Archive) {
			return nil, errors.New("archive expansion limit")
		}
		compressed := f.CompressedSize64
		if compressed == 0 {
			compressed = 1
		}
		if f.UncompressedSize64 > 1024 && float64(f.UncompressedSize64)/float64(compressed) > limits.Ratio {
			return nil, errors.New("archive compression ratio limit")
		}
		total += int64(f.UncompressedSize64)
		if total > limits.Expanded {
			return nil, errors.New("archive expansion limit")
		}
	}
	if err = os.Mkdir(destination, 0700); err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			os.RemoveAll(destination)
		}
	}()
	files = make([]File, 0, len(reader.File))
	for _, f := range reader.File {
		if f.FileInfo().IsDir() {
			continue
		}
		target := filepath.Join(destination, filepath.FromSlash(f.Name))
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return nil, err
		}
		output, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return nil, e
		}
		input, e := f.Open()
		if e != nil {
			output.Close()
			return nil, errors.New("invalid compressed file")
		}
		hash := sha256.New()
		n, e := io.Copy(io.MultiWriter(output, hash), io.LimitReader(input, int64(f.UncompressedSize64)+1))
		input.Close()
		syncErr := output.Sync()
		output.Close()
		if e != nil || n != int64(f.UncompressedSize64) {
			return nil, errors.New("archive file checksum or size mismatch")
		}
		if syncErr != nil {
			return nil, syncErr
		}
		files = append(files, File{f.Name, n, hex.EncodeToString(hash.Sum(nil))})
	}
	directory, err := os.Open(destination)
	if err != nil {
		return nil, err
	}
	err = directory.Sync()
	directory.Close()
	if err != nil {
		return nil, err
	}
	success = true
	return files, nil
}

// FilePath requires a regular non-link path beneath the trusted root, including
// all parent directories. It is used before serving/copying frozen artifacts.
func FilePath(root, name string) (string, error) {
	if e := SafePath(name, true); e != nil {
		return "", e
	}
	current := root
	for _, part := range strings.Split(name, "/") {
		current = filepath.Join(current, part)
		info, e := os.Lstat(current)
		if e != nil {
			return "", e
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("artifact symlink rejected")
		}
	}
	info, e := os.Lstat(current)
	if e != nil || !info.Mode().IsRegular() {
		return "", errors.New("artifact file missing")
	}
	return current, nil
}
func CanonicalRelative(name string) string { return path.Clean(strings.ReplaceAll(name, "\\", "/")) }
func VerifyFiles(root string, files []File, limits Limits) error {
	if len(files) > limits.Count {
		return errors.New("file count limit")
	}
	total := int64(0)
	seen := map[string]bool{}
	for _, item := range files {
		if seen[item.Path] || item.Size < 0 || item.Size > limits.File {
			return errors.New("invalid file manifest")
		}
		seen[item.Path] = true
		total += item.Size
		if total > limits.Expanded {
			return errors.New("file total size limit")
		}
		p, e := FilePath(root, item.Path)
		if e != nil {
			return e
		}
		f, e := os.Open(p)
		if e != nil {
			return e
		}
		hash := sha256.New()
		n, e := io.Copy(hash, io.LimitReader(f, item.Size+1))
		f.Close()
		if e != nil || n != item.Size || hex.EncodeToString(hash.Sum(nil)) != item.SHA256 {
			return fmt.Errorf("artifact checksum mismatch: %s", item.Path)
		}
	}
	return nil
}

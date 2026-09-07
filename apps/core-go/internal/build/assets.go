package build

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/archiveio"
)

var mediaPath = regexp.MustCompile(`^_media/([A-Za-z0-9_-]{1,100})/(pdf/)?([A-Za-z0-9_-]{1,100})\.([a-z0-9]+)$`)
var sourcePath = regexp.MustCompile(`^versions/[A-Za-z0-9_./-]+$`)
var mimeExtensions = []struct{ extension, mime string }{{"jpg", "image/jpeg"}, {"jpeg", "image/jpeg"}, {"png", "image/png"}, {"webp", "image/webp"}, {"gif", "image/gif"}, {"avif", "image/avif"}, {"mp3", "audio/mpeg"}, {"m4a", "audio/mp4"}, {"ogg", "audio/ogg"}, {"oga", "audio/ogg"}, {"opus", "audio/ogg"}, {"wav", "audio/wav"}, {"mp4", "video/mp4"}, {"webm", "video/webm"}, {"pdf", "application/pdf"}}

func assetPath(file Object) (string, error) {
	name := strings.TrimPrefix(text(file, "path"), "/")
	match := mediaPath.FindStringSubmatch(name)
	if match == nil {
		return "", failed("BUNDLED_ASSET_INVALID", "随站素材清单无效，请重新检查素材版本")
	}
	mime := ""
	for _, m := range mimeExtensions {
		if m.extension == match[4] {
			mime = m.mime
		}
	}
	if match[1] != text(file, "versionId") || match[3] != text(file, "fileId") || ((match[4] == "pdf") != (match[2] != "")) || mime == "" || mime != text(file, "mime") || !digestPattern.MatchString(text(file, "sha256")) || integer(value(file, "size")) < 0 {
		return "", failed("BUNDLED_ASSET_INVALID", "随站素材清单无效，请重新检查素材版本")
	}
	return name, nil
}
func MergeBundledAssets(directory string, input any, assetRoot string) error {
	if input == nil {
		return nil
	}
	files, ok := input.([]any)
	if !ok {
		return failed("BUNDLED_ASSET_INVALID", "随站素材清单无效")
	}
	if len(files) == 0 {
		return nil
	}
	if assetRoot == "" {
		return failed("BUNDLED_ASSET_ROOT", "随站素材存储目录未配置")
	}
	root, e := filepath.EvalSymlinks(assetRoot)
	if e != nil {
		return e
	}
	unique := map[string]Object{}
	folded := map[string]string{}
	order := []string{}
	total := int64(0)
	for _, v := range files {
		file, ok := v.(Object)
		if !ok {
			return failed("BUNDLED_ASSET_INVALID", "随站素材清单无效")
		}
		name, e := assetPath(file)
		if e != nil {
			return e
		}
		key := strings.ToLower(name)
		if previous, ok := folded[key]; ok && previous != name {
			return failed("BUNDLED_ASSET_CONFLICT", "随站素材路径存在大小写冲突")
		}
		folded[key] = name
		if previous, ok := unique[name]; ok {
			a, _ := encode(previous)
			b, _ := encode(file)
			if string(a) != string(b) {
				return failed("BUNDLED_ASSET_CONFLICT", "随站素材路径对应不同版本")
			}
		} else {
			unique[name] = file
			order = append(order, name)
			total += integer(value(file, "size"))
		}
		if integer(value(file, "size")) > archiveio.ArtifactLimits.File || total > archiveio.ArtifactLimits.Expanded || len(unique) > archiveio.ArtifactLimits.Count {
			return failed("BUNDLED_ASSET_SIZE", "随站素材超过当前部署包处理预算，请转存到对象存储")
		}
	}
	for _, name := range order {
		file := unique[name]
		source := text(file, "sourcePath")
		if !sourcePath.MatchString(source) {
			return failed("BUNDLED_ASSET_SOURCE", "随站素材来源路径无效")
		}
		if e = archiveio.SafePath(source, true); e != nil {
			return failed("BUNDLED_ASSET_SOURCE", "随站素材来源路径无效")
		}
		path, e := archiveio.FilePath(root, source)
		if e != nil {
			return failed("BUNDLED_ASSET_SOURCE", "随站素材来源不能包含链接或特殊文件")
		}
		info, e := os.Lstat(path)
		size := integer(value(file, "size"))
		if e != nil || !info.Mode().IsRegular() || info.Size() != size {
			return failed("BUNDLED_ASSET_CHANGED", "随站素材文件已改变，请检查保存的版本")
		}
		destination := filepath.Join(directory, name)
		if e = os.MkdirAll(filepath.Dir(destination), 0700); e != nil {
			return e
		}
		input, e := os.Open(path)
		if e != nil {
			return e
		}
		output, e := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			input.Close()
			return e
		}
		hash := sha256.New()
		n, e := io.Copy(io.MultiWriter(output, hash), io.LimitReader(input, size+1))
		input.Close()
		if e == nil {
			e = output.Sync()
		}
		output.Close()
		if e != nil {
			return e
		}
		if n != size || hex.EncodeToString(hash.Sum(nil)) != text(file, "sha256") {
			return failed("BUNDLED_ASSET_CHANGED", "随站素材摘要不匹配，请检查保存的版本")
		}
	}
	return nil
}

type header struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}
type rule struct {
	Source  string   `json:"source"`
	Headers []header `json:"headers"`
}

func WriteDeliveryHeaders(directory string) error {
	rules := []rule{{"/*", []header{{"X-Content-Type-Options", "nosniff"}, {"Referrer-Policy", "strict-origin-when-cross-origin"}, {"X-Frame-Options", "DENY"}}}, {"/_media/*", []header{{"Cache-Control", "public, max-age=31536000, immutable"}}}, {"/_media/*.pdf", []header{{"Content-Disposition", "attachment; filename=\"document.pdf\""}, {"Content-Security-Policy", "default-src 'none'; sandbox"}}}}
	for _, m := range mimeExtensions {
		source := "/_media/*." + m.extension
		index := -1
		for i, r := range rules {
			if r.Source == source {
				index = i
				break
			}
		}
		if index < 0 {
			rules = append(rules, rule{source, []header{}})
			index = len(rules) - 1
		}
		rules[index].Headers = append(rules[index].Headers, header{"Content-Type", m.mime})
	}
	var text strings.Builder
	for i, r := range rules {
		if i > 0 {
			text.WriteByte('\n')
		}
		text.WriteString(r.Source)
		text.WriteByte('\n')
		for _, h := range r.Headers {
			text.WriteString("  " + h.Key + ": " + h.Value + "\n")
		}
	}
	if e := writeFile(filepath.Join(directory, "_headers"), []byte(text.String())); e != nil {
		return e
	}
	b, e := json.MarshalIndent(struct {
		Headers []rule `json:"headers"`
	}{rules}, "", "  ")
	if e != nil {
		return e
	}
	return writeFile(filepath.Join(directory, "edgeone.json"), append(b, '\n'))
}

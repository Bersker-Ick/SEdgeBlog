package build

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"golang.org/x/net/html"
)

// BuilderRequest is the frozen input a paired device needs. The device never
// receives anything outside these bytes: no media sources, no credentials.
type BuilderRequest struct {
	ReleaseID          string
	Generation         int64
	BundleJSON         []byte
	BundleSHA256       string
	ThemeArchivePath   string
	ThemePackageDigest string
	RuntimeDigest      string
}

// BuilderSource is implemented by internal/builder. Keeping it as an interface
// avoids a package cycle: builder validates through ValidateDeviceArtifact.
type BuilderSource interface {
	EnqueueBuild(ctx context.Context, request BuilderRequest) (string, error)
	AwaitBuild(ctx context.Context, id string) (string, json.RawMessage, error)
}

var reservedArtifactPaths = []string{"_media", "_headers", "_redirects", "_worker.js", "_routes.json", "edgeone.json"}

func reservedArtifact(name string) bool {
	lower := strings.ToLower(name)
	if lower == "_media" || strings.HasPrefix(lower, "_media/") {
		return true
	}
	for _, reserved := range reservedArtifactPaths[1:] {
		if lower == reserved {
			return true
		}
	}
	return false
}

// ValidateDeviceArtifact revalidates a device upload against the frozen bundle.
// It is the server's own check: byte limits, zip structure, reserved paths,
// private files, required files and one page per frozen content route.
func ValidateDeviceArtifact(releaseID string, bundleJSON []byte, directory string) error {
	raw, e := contracts.DecodeJSON(bundleJSON)
	if e != nil {
		return failed("BUILDER_OUTPUT_INVALID", "冻结内容包无法解析")
	}
	bundle, ok := raw.(Object)
	if !ok {
		return failed("BUILDER_OUTPUT_INVALID", "冻结内容包格式无效")
	}
	if text(bundle, "releaseId") != releaseID {
		return failed("RELEASE_MISMATCH", "产物发布身份不匹配")
	}
	return validateArtifactDirectory(directory, bundle)
}

func validateArtifactDirectory(directory string, bundle Object) error {
	files, e := Inventory(directory)
	if e != nil {
		return e
	}
	index := map[string]bool{}
	for _, file := range files {
		if reservedArtifact(file.Path) {
			return failed("THEME_OUTPUT_RESERVED", "主题产物占用平台保留的素材路径或响应头配置")
		}
		index[file.Path] = true
	}
	for _, name := range []string{"404.html", "rss.xml", "sitemap.xml", "robots.txt"} {
		if !index[name] {
			return failed("THEME_OUTPUT_REQUIRED", "静态产物缺少站点必需文件")
		}
	}
	if settings, ok := value(bundle, "settings").(Object); ok {
		if enhancements, ok := value(settings, "enhancements").(Object); ok {
			pwa, _ := value(enhancements, "pwa").(bool)
			preview, _ := value(bundle, "preview").(bool)
			if pwa && !preview {
				for _, name := range []string{"manifest.webmanifest", "sw.js", "release-version.json"} {
					if !index[name] {
						return failed("THEME_OUTPUT_REQUIRED", "静态产物缺少离线访问资源")
					}
				}
			}
		}
	}
	pagefind := false
	for name := range index {
		if strings.HasPrefix(name, "pagefind/") && strings.HasSuffix(name, ".js") {
			pagefind = true
			break
		}
	}
	if !pagefind {
		return failed("THEME_OUTPUT_REQUIRED", "静态搜索索引缺失")
	}
	if contents, ok := value(bundle, "contents").([]any); ok {
		for _, entry := range contents {
			content, ok := entry.(Object)
			if !ok {
				continue
			}
			route := text(content, "path")
			if !strings.HasPrefix(route, "/") {
				return failed("BUILDER_OUTPUT_INVALID", "冻结内容包路由无效")
			}
			if !index[pageFile(route)] {
				return failed("THEME_OUTPUT_ROUTES", "主题构建缺少站点页面，不能发布不完整路由")
			}
		}
	}
	return checkHTMLHeads(directory, files)
}

func pageFile(route string) string {
	if route == "/" {
		return "index.html"
	}
	return path.Join(strings.TrimPrefix(route, "/"), "index.html")
}

// checkHTMLHeads rejects pages that emit duplicate html/head/title/canonical
// tags. It parses the document: substring counting false-positives on inline
// scripts, JSON payloads and code samples that merely mention a tag.
func checkHTMLHeads(directory string, files []File) error {
	for _, file := range files {
		if !strings.HasSuffix(file.Path, ".html") || file.Bytes > 8<<20 {
			continue
		}
		f, e := os.Open(path.Join(directory, path.Clean(file.Path)))
		if e != nil {
			return e
		}
		body, e := io.ReadAll(io.LimitReader(f, 8<<20))
		f.Close()
		if e != nil {
			return e
		}
		document, e := html.Parse(bytes.NewReader(body))
		if e != nil {
			return failed("THEME_OUTPUT_HEAD", "主题产物的 HTML 无法解析")
		}
		counts := map[string]int{}
		canonical := 0
		var walk func(*html.Node)
		walk = func(node *html.Node) {
			if node.Type == html.ElementNode {
				switch node.Data {
				case "html", "head", "title":
					counts[node.Data]++
				case "link":
					for _, attribute := range node.Attr {
						if attribute.Key == "rel" && strings.Contains(strings.ToLower(attribute.Val), "canonical") {
							canonical++
						}
					}
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				walk(child)
			}
		}
		walk(document)
		if counts["html"] != 1 || counts["head"] != 1 || counts["title"] != 1 || canonical > 1 {
			return failed("THEME_OUTPUT_HEAD", "主题不得重复生成 html、head、标题或 canonical")
		}
	}
	return nil
}

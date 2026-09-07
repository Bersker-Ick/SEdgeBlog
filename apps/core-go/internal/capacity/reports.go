package capacity

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

const PolicyVersion = "2026-09-06.2"

type Object = cryptox.OrderedObject

func field(k string, v any) cryptox.Field { return cryptox.Field{Name: k, Value: v} }

var localPolicy = Object{field("archive", 96*1024*1024), field("expanded", 160*1024*1024), field("file", 25*1024*1024), field("count", 15000), field("ratio", 1000)}
var policies = map[string]Object{
	"cloudflare-pages": {field("product", "Cloudflare Pages"), field("plan", "Free baseline (no paid increase)"), field("method", "Wrangler Direct Upload"), field("scope", "deployment"), field("fileBytes", 25*1024*1024), field("fileCount", 20000), field("totalBytes", nil), field("remainingBytes", nil), field("mediaRange", "not-observed-in-direct-upload-acceptance"), field("mediaRangeCheckedAt", "2026-09-06"), field("sourceUrl", "https://developers.cloudflare.com/pages/platform/limits/"), field("checkedAt", "2026-09-06")},
	"edgeone":          {field("product", "EdgeOne Makers"), field("plan", "Free"), field("method", "CLI folder upload"), field("scope", "site shared across projects and retained deployments"), field("fileBytes", 25000000), field("fileCount", 20000), field("totalBytes", 5000000000), field("remainingBytes", nil), field("sourceUrl", "https://cloud.tencent.com/document/product/1552/132789"), field("checkedAt", "2026-09-06")},
}

type Issue struct {
	Code     string  `json:"code"`
	Severity string  `json:"severity"`
	Message  string  `json:"message"`
	Path     *string `json:"path,omitempty"`
	Actual   *int64  `json:"actual,omitempty"`
	Limit    *int64  `json:"limit,omitempty"`
}

func (i Issue) ordered() Object {
	o := Object{field("code", i.Code), field("severity", i.Severity), field("message", i.Message)}
	if i.Path != nil {
		o = append(o, field("path", *i.Path))
	}
	if i.Actual != nil {
		o = append(o, field("actual", *i.Actual))
	}
	if i.Limit != nil {
		o = append(o, field("limit", *i.Limit))
	}
	return o
}

type LargestFile struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}
type Report struct {
	TargetID             string       `json:"targetId"`
	Provider             string       `json:"provider"`
	ArtifactSHA256       string       `json:"artifactSha256"`
	Stage                string       `json:"stage,omitempty"`
	Fingerprint          string       `json:"fingerprint"`
	CheckedAt            string       `json:"checkedAt"`
	PolicyVersion        string       `json:"policyVersion"`
	TotalBytes           int64        `json:"totalBytes"`
	FileCount            int          `json:"fileCount"`
	LargestFile          *LargestFile `json:"largestFile"`
	Issues               []Issue      `json:"issues"`
	Blocked              bool         `json:"blocked"`
	NeedsAcknowledgement bool         `json:"needsAcknowledgement"`
}
type FileOptions struct {
	ArtifactSHA256, Stage string
	AvailableDiskBytes    *int64
}

var mediaPattern = regexp.MustCompile(`^_media/.*\.(mp3|m4a|ogg|oga|opus|wav|mp4|webm)$`)

func CapacityReportsForFiles(files []build.File, targets []providers.Target, options FileOptions) ([]Report, error) {
	stage := options.Stage
	if stage == "" {
		stage = "artifact"
	}
	if stage != "artifact" && stage != "input" {
		return nil, apierr.New(400, "CAPACITY_STAGE", "容量检查阶段无效")
	}
	total := int64(0)
	localAssets := false
	var largest *LargestFile
	order := collate.New(language.English)
	for _, f := range files {
		if f.Bytes < 0 || f.Bytes > 9007199254740991 || total > 9007199254740991-f.Bytes {
			return nil, apierr.New(400, "CAPACITY_INVALID", "站点文件大小无效")
		}
		total += f.Bytes
		localAssets = localAssets || strings.HasPrefix(f.Path, "_media/")
		if largest == nil || f.Bytes > largest.Bytes || (f.Bytes == largest.Bytes && order.CompareString(f.Path, largest.Path) < 0) {
			largest = &LargestFile{f.Path, f.Bytes}
		}
	}
	reports := []Report{}
	for _, target := range targets {
		policy, ok := policies[target.Provider]
		if !ok {
			return nil, apierr.New(400, "TARGET_INVALID", "发布项目配置错误")
		}
		issues := []Issue{}
		measure := func(code string, actual, limit int64, message, path string) {
			var p *string
			if path != "" {
				p = &path
			}
			if actual > limit {
				issues = append(issues, Issue{code, "error", message, p, &actual, &limit})
			} else if float64(actual) >= float64(limit)*0.8 {
				level := "80"
				if float64(actual) >= float64(limit)*0.9 {
					level = "90"
				}
				issues = append(issues, Issue{code + "_" + level, "warning", fmt.Sprintf("%s（已达到限额的 %d%%）", message, int(float64(actual)/float64(limit)*100)), p, &actual, &limit})
			}
		}
		measure("LOCAL_TOTAL_BYTES", total, 160*1024*1024, "站点总体积接近或超过当前部署包处理预算，请减少随站素材", "")
		measure("LOCAL_FILE_COUNT", int64(len(files)), 15000, "站点文件数量接近或超过当前处理预算", "")
		measure("PROVIDER_FILE_COUNT", int64(len(files)), 20000, "站点文件数量接近或超过目标平台限制", "")
		providerFile := int64(25 * 1024 * 1024)
		if target.Provider == "edgeone" {
			providerFile = 25000000
		}
		for _, f := range files {
			measure("LOCAL_FILE_BYTES", f.Bytes, 25*1024*1024, "文件接近或超过本机处理上限，请转存到对象存储", f.Path)
			measure("PROVIDER_FILE_BYTES", f.Bytes, providerFile, "文件接近或超过目标平台单文件上限，请转存到对象存储", f.Path)
		}
		if target.Provider == "cloudflare-pages" && options.AvailableDiskBytes != nil && *options.AvailableDiskBytes < total*2 {
			actual := total * 2
			limit := *options.AvailableDiskBytes
			issues = append(issues, Issue{Code: "UPLOAD_DISK_BUDGET", Severity: "error", Message: "临时磁盘空间不足以准备 Cloudflare 上传，请释放空间后重试", Actual: &actual, Limit: &limit})
		}
		if target.Provider == "edgeone" && localAssets && stage == "artifact" {
			issues = append(issues, Issue{Code: "PROVIDER_REMAINING_UNKNOWN", Severity: "warning", Message: "无法确认 EdgeOne 剩余存储空间，请核对平台用量；该站点下所有项目与保留部署共享容量"})
		}
		if target.Provider == "cloudflare-pages" && stage == "artifact" {
			media := []string{}
			for _, f := range files {
				if mediaPattern.MatchString(f.Path) {
					media = append(media, f.Path)
				}
			}
			if len(media) > 0 {
				n := int64(len(media))
				issues = append(issues, Issue{Code: "PROVIDER_MEDIA_RANGE_UNAVAILABLE", Severity: "warning", Message: fmt.Sprintf("本包有 %d 个随站音视频。Cloudflare Pages 当前会返回完整文件，可能影响起播和拖动进度；建议转存到对象存储或选择 EdgeOne", len(media)), Path: &media[0], Actual: &n})
			}
		}
		ordered := []any{}
		blocked, needsAck := false, false
		for i := range issues {
			if stage == "input" {
				issues[i].Message = "随站素材预检查：" + issues[i].Message + "；最终站点尚未生成"
			}
			ordered = append(ordered, issues[i].ordered())
			blocked = blocked || issues[i].Severity == "error"
			needsAck = needsAck || issues[i].Severity == "warning"
		}
		fingerprint, e := cryptox.LegacyJSONHash(Object{field("artifact", options.ArtifactSHA256), field("stage", stage), field("target", target.OrderedSnapshot()), field("policyVersion", PolicyVersion), field("policy", policy), field("local", localPolicy), field("issues", ordered)})
		if e != nil {
			return nil, e
		}
		reports = append(reports, Report{target.ID, target.Provider, options.ArtifactSHA256, stage, fingerprint, database.Now(), PolicyVersion, total, len(files), largest, issues, blocked, needsAck})
	}
	return reports, nil
}

var bundlePath = regexp.MustCompile(`^_media/([A-Za-z0-9_-]{1,100})/(pdf/)?([A-Za-z0-9_-]{1,100})\.([a-z0-9]+)$`)
var mimes = map[string]string{"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png", "webp": "image/webp", "gif": "image/gif", "avif": "image/avif", "mp3": "audio/mpeg", "m4a": "audio/mp4", "ogg": "audio/ogg", "oga": "audio/ogg", "opus": "audio/ogg", "wav": "audio/wav", "mp4": "video/mp4", "webm": "video/webm", "pdf": "application/pdf"}

func text(o any, k string) string { s, _ := contracts.Get(o, k).(string); return s }
func PreflightBundle(bundle Object, targets []providers.Target) ([]Report, error) {
	raw, _ := contracts.Get(bundle, "localAssets").([]any)
	byPath := map[string]build.File{}
	for _, f := range raw {
		path := strings.TrimPrefix(text(f, "path"), "/")
		match := bundlePath.FindStringSubmatch(path)
		size, ok := integer(contracts.Get(f, "size"))
		if len(match) == 0 || match[1] != text(f, "versionId") || match[3] != text(f, "fileId") || (match[4] == "pdf") != (match[2] != "") || mimes[match[4]] != text(f, "mime") || !hashPattern.MatchString(text(f, "sha256")) || !ok || size < 0 {
			return nil, apierr.New(409, "BUNDLED_ASSET_INVALID", "随站素材清单无效，请重新检查素材版本")
		}
		byPath[path] = build.File{Path: path, Bytes: size, SHA256: text(f, "sha256")}
	}
	files := []build.File{}
	for _, f := range byPath {
		files = append(files, f)
	}
	order := collate.New(language.English)
	sort.Slice(files, func(i, j int) bool { return order.CompareString(files[i].Path, files[j].Path) < 0 })
	if len(files) == 0 {
		return []Report{}, nil
	}
	digest, e := cryptox.LegacyJSONHash(bundle)
	if e != nil {
		return nil, e
	}
	reports, e := CapacityReportsForFiles(files, targets, FileOptions{ArtifactSHA256: digest, Stage: "input"})
	if e != nil {
		return nil, e
	}
	for _, r := range reports {
		if r.Blocked {
			return reports, nil
		}
	}
	return []Report{}, nil
}

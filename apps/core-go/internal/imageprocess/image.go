// Package imageprocess is linked only into the isolated image executor. The
// resident core consumes protocol results and never imports native decoders.
package imageprocess

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/davidbyttow/govips/v2/vips"
)

func ProcessorVersion() string { return "govips-2.18.0-vips-" + vips.Version + "-recipe-2" }

var startOnce sync.Once
var startError error

func initialize() error {
	startOnce.Do(func() {
		threads := 1
		if raw := os.Getenv("SEDGE_EXECUTOR_THREADS"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 256 {
				startError = errors.New("invalid native thread limit")
				return
			}
			threads = parsed
		}
		vips.LoggingSettings(func(string, vips.LogLevel, string) {}, vips.LogLevelError)
		startError = vips.Startup(&vips.Config{ConcurrencyLevel: threads, MaxCacheFiles: 0, MaxCacheMem: 24 << 20, MaxCacheSize: 0})
	})
	return startError
}
func Image(source, output string, recipe protocol.ImageRecipe) (protocol.ImageResult, error) {
	result := protocol.ImageResult{ProcessorVersion: ProcessorVersion(), Files: []protocol.ImageFile{}}
	encoded, _ := json.Marshal(recipe)
	var raw any
	_ = json.Unmarshal(encoded, &raw)
	normalized, _, e := protocol.ParseRecipe(raw)
	if e != nil {
		return result, e
	}
	recipe = normalized
	before, e := os.Lstat(source)
	if e != nil || !before.Mode().IsRegular() {
		return result, errors.New("图片原件不可用或超过大小限制")
	}
	f, e := os.Open(source)
	if e != nil {
		return result, errors.New("图片原件不可用或超过大小限制")
	}
	stat, e := f.Stat()
	if e != nil || !os.SameFile(before, stat) || !stat.Mode().IsRegular() || stat.Size() > protocol.ImageLimit || stat.Size() <= 0 {
		f.Close()
		return result, errors.New("图片原件不可用或超过大小限制")
	}
	head := make([]byte, 4096)
	n, _ := io.ReadFull(f, head)
	f.Close()
	mime, _ := protocol.Signature(head[:n])
	if mime != "image/jpeg" && mime != "image/png" && mime != "image/gif" && mime != "image/webp" {
		return result, errors.New("图片格式暂不支持")
	}
	if e = initialize(); e != nil {
		return result, errors.New("图片处理组件不可用，请联系管理员")
	}
	if e = os.MkdirAll(output, 0700); e != nil {
		return result, e
	}
	load := func(all bool) (*vips.ImageRef, error) {
		params := vips.NewImportParams()
		params.FailOnError.Set(true)
		params.AutoRotate.Set(false)
		if all {
			params.NumPages.Set(-1)
		} else {
			params.Page.Set(0)
			params.NumPages.Set(1)
		}
		return vips.LoadImageFromFile(source, params)
	}
	meta, e := load(true)
	if e != nil {
		return result, errors.New("图片无法解码，请检查文件或换用其他图片")
	}
	width, height, pages := meta.Width(), meta.PageHeight(), max(1, meta.Pages())
	if height <= 0 {
		height = meta.Height()
	}
	orientation := meta.Orientation()
	meta.Close()
	if width <= 0 || height <= 0 || width > protocol.DimensionLimit || height > protocol.DimensionLimit || int64(width)*int64(height)*int64(pages) > protocol.PixelLimit || pages > 500 {
		return result, errors.New("图片尺寸或动画帧数超过处理上限")
	}
	if orientation >= 5 && orientation <= 8 {
		width, height = height, width
	}
	animated := pages > 1
	if animated && mime != "image/gif" && mime != "image/webp" {
		return result, errors.New("此动图格式暂不支持，请另存为 GIF 或 WebP")
	}
	if animated && (recipe.Rotation != 0 || recipe.Crop != nil) {
		return result, errors.New("动图暂不支持裁剪或旋转，可上传编辑后的文件")
	}
	rotatedW, rotatedH := width, height
	if recipe.Rotation%180 != 0 {
		rotatedW, rotatedH = height, width
	}
	if c := recipe.Crop; c != nil && (c.Left+c.Width > rotatedW || c.Top+c.Height > rotatedH) {
		return result, errors.New("裁剪区域超出了旋转后的图片范围")
	}
	actualW, actualH := rotatedW, rotatedH
	if recipe.Crop != nil {
		actualW, actualH = recipe.Crop.Width, recipe.Crop.Height
	}
	result.Width, result.Height, result.Animated = actualW, actualH, animated
	base := func(all bool) (*vips.ImageRef, error) {
		im, e := load(all)
		if e != nil {
			return nil, e
		}
		fail := func(e error) (*vips.ImageRef, error) { im.Close(); return nil, e }
		if e = im.AutoRotate(); e != nil {
			return fail(e)
		}
		angle := vips.Angle0
		switch recipe.Rotation {
		case 90:
			angle = vips.Angle90
		case 180:
			angle = vips.Angle180
		case 270:
			angle = vips.Angle270
		}
		if angle != vips.Angle0 {
			if e = im.Rotate(angle); e != nil {
				return fail(e)
			}
		}
		if c := recipe.Crop; c != nil {
			if e = im.Crop(c.Left, c.Top, c.Width, c.Height); e != nil {
				return fail(e)
			}
		}
		if e = im.ToColorSpace(vips.InterpretationSRGB); e != nil {
			return fail(e)
		}
		if e = im.RemoveMetadata(); e != nil {
			return fail(e)
		}
		if e = im.RemoveICCProfile(); e != nil {
			return fail(e)
		}
		if e = im.RemoveOrientation(); e != nil {
			return fail(e)
		}
		return im, nil
	}
	total := int64(0)
	save := func(im *vips.ImageRef, name, role, mime string) error {
		defer im.Close()
		var bytes []byte
		var info *vips.ImageMetadata
		var err error
		switch mime {
		case "image/jpeg":
			p := vips.NewJpegExportParams()
			p.Quality = recipe.Quality
			p.StripMetadata = true
			p.OptimizeCoding = true
			p.TrellisQuant = true
			p.OvershootDeringing = true
			p.OptimizeScans = true
			bytes, info, err = im.ExportJpeg(p)
		case "image/png":
			p := vips.NewPngExportParams()
			p.Compression = 9
			p.StripMetadata = true
			bytes, info, err = im.ExportPng(p)
		case "image/gif":
			p := vips.NewGifExportParams()
			p.Effort = 4
			p.StripMetadata = true
			bytes, info, err = im.ExportGIF(p)
		case "image/webp":
			p := vips.NewWebpExportParams()
			p.Quality = recipe.Quality
			p.ReductionEffort = 4
			p.StripMetadata = true
			bytes, info, err = im.ExportWebp(p)
		case "image/avif":
			p := vips.NewAvifExportParams()
			p.Quality = recipe.Quality
			p.Effort = 3
			p.StripMetadata = true
			bytes, info, err = im.ExportAvif(p)
		default:
			return errors.New("输出格式不支持")
		}
		if err != nil {
			return errors.New("图片无法解码，请检查文件或换用其他图片")
		}
		total += int64(len(bytes))
		if total > protocol.OutputLimit {
			return errors.New("处理后的图片总大小超过上限，请缩小尺寸后重试")
		}
		if len(bytes) == 0 || info == nil {
			return errors.New("图片处理结果为空")
		}
		path := filepath.Join(output, name)
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, e = f.Write(bytes)
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
		sum := sha256.Sum256(bytes)
		height := info.Height
		if animated && role == "original" {
			height = actualH
		}
		result.Files = append(result.Files, protocol.ImageFile{Name: name, Role: role, MIME: mime, Width: info.Width, Height: height, Size: int64(len(bytes)), SHA256: hex.EncodeToString(sum[:])})
		return nil
	}
	im, e := base(animated)
	if e != nil {
		return result, e
	}
	ext := map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/gif": "gif", "image/webp": "webp"}[mime]
	if e = save(im, "original."+ext, "original", mime); e != nil {
		return result, e
	}
	if animated {
		im, e = base(false)
		if e != nil {
			return result, e
		}
		if im.Width() > 480 {
			if e = im.Resize(float64(480)/float64(im.Width()), vips.KernelLanczos3); e != nil {
				im.Close()
				return result, e
			}
		}
		if e = save(im, "preview.webp", "preview", "image/webp"); e != nil {
			return result, e
		}
	} else {
		widths := []int{}
		seen := map[int]bool{}
		for _, w := range recipe.Widths {
			w = min(w, actualW)
			if !seen[w] {
				widths = append(widths, w)
				seen[w] = true
			}
		}
		sort.Ints(widths)
		for _, w := range widths {
			im, e = base(false)
			if e != nil {
				return result, e
			}
			if w < im.Width() {
				if e = im.Resize(float64(w)/float64(im.Width()), vips.KernelLanczos3); e != nil {
					im.Close()
					return result, e
				}
			}
			if e = save(im, fmt.Sprintf("%d.%s", w, recipe.Format), fmt.Sprintf("responsive-%d", w), "image/"+recipe.Format); e != nil {
				return result, e
			}
		}
	}
	result.PeakRSSKiB = PeakRSSKiB()
	return result, nil
}

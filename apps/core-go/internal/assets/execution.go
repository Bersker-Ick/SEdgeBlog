package assets

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
)

type linkedExecutor interface {
	EnqueueLinked(context.Context, string, string, func(context.Context, string) error) (string, error)
}

func (s *Service) execute(ctx context.Context, job database.Row, stage string, request any, source string, guard func(context.Context) error) (string, error) {
	return s.executeWith(ctx, job, stage, request, source, guard, s.options.Executors)
}
func (s *Service) executeWith(ctx context.Context, job database.Row, stage string, request any, source string, guard func(context.Context) error, engine Executor) (string, error) {
	if engine == nil {
		return "", fail(503, "EXECUTOR_UNAVAILABLE", "此任务的执行服务尚未配置")
	}
	existing, e := s.DB.One(ctx, "SELECT execution_job_id FROM asset_executor_jobs WHERE asset_job_id=? AND stage=?", job.String("id"), stage)
	if e != nil {
		return "", e
	}
	executionID := existing.String("execution_job_id")
	if executionID == "" {
		linked, ok := engine.(linkedExecutor)
		if !ok {
			return "", errors.New("asset executor requires atomic task linking")
		}
		temp, e := os.MkdirTemp(s.options.Root, "execution-input-")
		if e != nil {
			return "", e
		}
		defer os.RemoveAll(temp)
		name := stage + ".json"
		path := filepath.Join(temp, name)
		encoded, e := json.Marshal(request)
		if e != nil {
			return "", e
		}
		if e = os.WriteFile(path, encoded, 0600); e != nil {
			return "", e
		}
		input := filepath.Join(temp, "input")
		if e = executor.CreateInput(input, stage, map[string]string{name: path, "source.bin": source}); e != nil {
			return "", e
		}
		if e = guard(ctx); e != nil {
			return "", e
		}
		kind := stage
		if stage == "image" {
			kind = "media"
		}
		executionID, e = linked.EnqueueLinked(ctx, kind, input, func(ctx context.Context, id string) error {
			if e := guard(ctx); e != nil {
				return e
			}
			_, e := s.DB.Exec(ctx, "INSERT INTO asset_executor_jobs VALUES(?,?,?)", job.String("id"), stage, id)
			return e
		})
		if e != nil {
			return "", e
		}
	}
	output, e := engine.Await(ctx, executionID)
	if e != nil {
		return "", e
	}
	if e = guard(ctx); e != nil {
		return "", e
	}
	return output, nil
}
func strictDecode(b []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if e := d.Decode(out); e != nil {
		return e
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return errors.New("trailing executor JSON")
	}
	return nil
}
func readResult(path string, out any) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
		return errors.New("executor result size invalid")
	}
	data, e := io.ReadAll(io.LimitReader(f, 65537))
	if e != nil {
		return e
	}
	if len(data) > 65536 {
		return errors.New("executor result size invalid")
	}
	return strictDecode(data, out)
}
func (s *Service) processedImage(ctx context.Context, job database.Row, source, output string, guard func(context.Context) error) (protocol.ImageResult, error) {
	raw, e := jsonDecode(job.String("recipe"))
	if e != nil {
		return protocol.ImageResult{}, e
	}
	recipe, _, e := protocol.ParseRecipe(raw)
	if e != nil {
		return protocol.ImageResult{}, e
	}
	var path string
	if job.String("processor_version") == s.options.ImageProcessorVersion {
		path, e = s.execute(ctx, job, "image", protocol.ImageRequest{SchemaVersion: 1, Recipe: recipe}, source, guard)
	} else if engine := s.options.LegacyExecutors[job.String("processor_version")]; isLegacyProcessor(job.String("processor_version")) && engine != nil {
		request := protocol.LegacyImageRequest{SchemaVersion: 1, ProcessorVersion: job.String("processor_version"), Recipe: recipe}
		path, e = s.executeWith(ctx, job, "image", request, source, guard, engine)
	} else if isLegacyProcessor(job.String("processor_version")) && s.options.LegacyProcessor != nil {
		if e = guard(ctx); e != nil {
			return protocol.ImageResult{}, e
		}
		path, e = s.options.LegacyProcessor(ctx, job.String("processor_version"), source, recipe)
	} else {
		return protocol.ImageResult{}, fail(409, "ASSET_PROCESSOR_CHANGED", "处理组件已更新，请为此原件创建新版本")
	}
	if e != nil {
		return protocol.ImageResult{}, e
	}
	if e = guard(ctx); e != nil {
		return protocol.ImageResult{}, e
	}
	return ExtractImageResult(path, output, job.String("processor_version"))
}
func jsonDecode(text string) (any, error) {
	var raw any
	e := json.Unmarshal([]byte(text), &raw)
	return raw, e
}
func ExtractImageResult(path, output, processor string) (protocol.ImageResult, error) {
	result := protocol.ImageResult{}
	f, e := os.Open(path)
	if e != nil {
		return result, e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() > protocol.OutputLimit+(1<<20) {
		return result, errors.New("image result archive too large")
	}
	z, e := zip.NewReader(f, info.Size())
	if e != nil {
		return result, e
	}
	if len(z.File) < 2 || len(z.File) > 8 {
		return result, errors.New("image result file count invalid")
	}
	files := map[string]*zip.File{}
	total := uint64(0)
	for _, entry := range z.File {
		if entry.FileInfo().IsDir() || entry.Mode()&os.ModeSymlink != 0 || files[entry.Name] != nil {
			return result, errors.New("image result path invalid")
		}
		if entry.Name != "result.json" && !regexp.MustCompile(`^files/[a-zA-Z0-9_.-]+$`).MatchString(entry.Name) {
			return result, errors.New("image result path invalid")
		}
		if strings.Contains(entry.Name, "..") || entry.UncompressedSize64 > uint64(protocol.OutputLimit) {
			return result, errors.New("image result size invalid")
		}
		total += entry.UncompressedSize64
		if total > uint64(protocol.OutputLimit+65536) {
			return result, errors.New("image result size invalid")
		}
		files[entry.Name] = entry
	}
	manifest := files["result.json"]
	if manifest == nil || manifest.UncompressedSize64 > 65536 {
		return result, errors.New("image manifest absent")
	}
	r, e := manifest.Open()
	if e != nil {
		return result, e
	}
	data, e := io.ReadAll(io.LimitReader(r, 65537))
	r.Close()
	if e != nil {
		return result, e
	}
	if e = strictDecode(data, &result); e != nil {
		return result, e
	}
	if result.ProcessorVersion != processor || result.Width <= 0 || result.Height <= 0 || result.Width > protocol.DimensionLimit || result.Height > protocol.DimensionLimit || int64(result.Width)*int64(result.Height) > protocol.PixelLimit || result.PeakRSSKiB < 0 || result.PeakRSSKiB > 512*1024 || len(result.Files)+1 != len(z.File) {
		return result, errors.New("image manifest invalid")
	}
	seenNames, seenRoles := map[string]bool{}, map[string]bool{}
	sum := int64(0)
	for _, file := range result.Files {
		entry := files["files/"+file.Name]
		if entry == nil || seenNames[file.Name] || seenRoles[file.Role] || !regexp.MustCompile(`^(original|preview|responsive-[0-9]+)$`).MatchString(file.Role) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(file.SHA256) || file.Size <= 0 || file.Size > protocol.OutputLimit || uint64(file.Size) != entry.UncompressedSize64 || file.Width <= 0 || file.Height <= 0 || file.Width > protocol.DimensionLimit || file.Height > protocol.DimensionLimit {
			return result, errors.New("image file manifest invalid")
		}
		mime := map[string]string{"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png", "gif": "image/gif", "webp": "image/webp", "avif": "image/avif"}[strings.TrimPrefix(filepath.Ext(file.Name), ".")]
		if mime == "" || mime != file.MIME {
			return result, errors.New("image file MIME invalid")
		}
		if file.Role == "original" && (file.Width != result.Width || file.Height != result.Height) {
			return result, errors.New("image original dimensions invalid")
		}
		seenNames[file.Name], seenRoles[file.Role] = true, true
		sum += file.Size
	}
	if !seenRoles["original"] || sum > protocol.OutputLimit {
		return result, errors.New("image original missing")
	}
	if e = os.MkdirAll(output, 0700); e != nil {
		return result, e
	}
	for _, file := range result.Files {
		r, e := files["files/"+file.Name].Open()
		if e != nil {
			return result, e
		}
		f, e := os.OpenFile(filepath.Join(output, file.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			r.Close()
			return result, e
		}
		hash := sha256.New()
		n, e := io.Copy(io.MultiWriter(f, hash), io.LimitReader(r, file.Size+1))
		r.Close()
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil {
			return result, e
		}
		if ce != nil {
			return result, ce
		}
		if n != file.Size || hex.EncodeToString(hash.Sum(nil)) != file.SHA256 {
			return result, errors.New("image file digest invalid")
		}
	}
	return result, nil
}

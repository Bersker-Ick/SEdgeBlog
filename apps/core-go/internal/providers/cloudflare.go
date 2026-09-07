package providers

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"lukechampine.com/blake3"
)

//go:embed mime.generated.json
var mimeJSON []byte
var mimeTypes = func() map[string]string {
	var v struct {
		Types map[string]string `json:"types"`
	}
	if e := json.Unmarshal(mimeJSON, &v); e != nil {
		panic(e)
	}
	return v.Types
}()

// Wrangler hashes base64 bytes followed by the case-sensitive extension, then
// truncates the BLAKE3 hex digest to 128 bits. Do not substitute a content SHA.
func nodeExtension(name string) string {
	base := path.Base(name)
	i := strings.LastIndexByte(base, '.')
	if i <= 0 {
		return ""
	}
	return base[i+1:]
}
func CFHash(reader io.Reader, name string) (string, error) {
	h := blake3.New(32, nil)
	encoder := base64.NewEncoder(base64.StdEncoding, h)
	if _, e := io.Copy(encoder, reader); e != nil {
		return "", e
	}
	if e := encoder.Close(); e != nil {
		return "", e
	}
	if _, e := io.WriteString(h, nodeExtension(name)); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil))[:32], nil
}
func contentType(name string) string {
	last := strings.ToLower(path.Base(name))
	ext := last[strings.LastIndexByte(last, '.')+1:]
	hasPath := len(last) < len(name)
	hasDot := len(ext) < len(last)-1
	if hasDot || !hasPath {
		if v := mimeTypes[ext]; v != "" {
			return v
		}
	}
	return "application/octet-stream"
}

type cfFile struct {
	build.File
	Hash, MIME string
}

func ignoredCF(name string) bool {
	switch name {
	case "_headers", "_redirects", "_worker.js", "_routes.json":
		return true
	}
	for _, p := range strings.Split(name, "/") {
		if p == "functions" || p == ".DS_Store" || p == "node_modules" || p == ".git" || p == ".wrangler" {
			return true
		}
	}
	return false
}
func (c *Client) cfAssets(ctx context.Context, jwt, endpoint string, value any) (any, error) {
	raw, e := json.Marshal(value)
	if e != nil {
		return nil, e
	}
	v, e := c.request(ctx, http.MethodPost, "https://api.cloudflare.com/client/v4/pages/assets/"+endpoint, jwt, "application/json", bytes.NewReader(raw), false)
	if e != nil {
		return nil, e
	}
	if object(v)["success"] != true {
		return nil, failure("UPLOAD_FAILED", "静态资源上传未完成，未提交部署", false)
	}
	return object(v)["result"], nil
}

// A single streamed file per request keeps resident memory independent of file
// size. Content-addressed uploads may be retried; deployment creation may not.
func (c *Client) uploadCFFile(ctx context.Context, jwt, directory string, file cfFile) error {
	f, e := os.Open(filepath.Join(directory, filepath.FromSlash(file.Path)))
	if e != nil {
		return failure("UPLOAD_FAILED", "静态资源无法读取", false)
	}
	defer f.Close()
	stat, e := f.Stat()
	if e != nil || !stat.Mode().IsRegular() || stat.Size() != file.Bytes {
		return failure("ARTIFACT_CHANGED", "产物已改变，未提交部署", false)
	}
	prefix, _ := json.Marshal(file.Hash)
	suffix, _ := json.Marshal(map[string]any{"metadata": map[string]string{"contentType": file.MIME}, "base64": true})
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		var err error
		defer func() { writer.CloseWithError(err); done <- err }()
		if _, err = io.WriteString(writer, "[{\"key\":"+string(prefix)+",\"value\":\""); err != nil {
			return
		}
		h := sha256.New()
		encoder := base64.NewEncoder(base64.StdEncoding, writer)
		var n int64
		n, err = io.Copy(encoder, io.TeeReader(io.LimitReader(f, file.Bytes+1), h))
		if err != nil {
			return
		}
		if err = encoder.Close(); err != nil {
			return
		}
		if n != file.Bytes || hex.EncodeToString(h.Sum(nil)) != file.SHA256 {
			err = failure("ARTIFACT_CHANGED", "产物已改变，未提交部署", false)
			return
		}
		_, err = io.WriteString(writer, "\","+string(suffix[1:len(suffix)-1])+"}]")
	}()
	v, reqErr := c.request(ctx, http.MethodPost, "https://api.cloudflare.com/client/v4/pages/assets/upload", jwt, "application/json", reader, false)
	reader.Close()
	writeErr := <-done
	if reqErr != nil {
		return reqErr
	}
	if writeErr != nil {
		return writeErr
	}
	if object(v)["success"] != true {
		return failure("UPLOAD_FAILED", "静态资源上传未完成，未提交部署", false)
	}
	return nil
}
func (c *Client) cfDeploy(ctx context.Context, t Target, artifact *build.Artifact, releaseID string) (Result, error) {
	project, e := c.cf(ctx, t, "", http.MethodGet, nil, "", false)
	if e != nil {
		return Result{}, e
	}
	if text(project, "name") != t.ProjectName || object(project)["source"] != nil || (t.ProjectID != "" && text(project, "id") != t.ProjectID) {
		return Result{}, failure("PROJECT_MISMATCH", "Cloudflare 项目必须是已配置的 Direct Upload 项目", false)
	}
	production := text(project, "production_branch")
	branch := t.Branch
	if branch == "" {
		if t.Environment == "production" {
			branch = production
		} else {
			branch = "sedge-preview"
		}
	}
	if branch == "" || (t.Environment == "preview" && branch == production) || (t.Environment == "production" && branch != production) {
		return Result{}, failure("ENVIRONMENT_MISMATCH", "发布分支与所选生产或预览环境不一致", false)
	}
	uploadToken, e := c.cf(ctx, t, "/upload-token", http.MethodGet, nil, "", false)
	if e != nil {
		return Result{}, e
	}
	jwt := text(uploadToken, "jwt")
	if jwt == "" {
		return Result{}, failure("UPLOAD_CREDENTIALS", "平台未提供有效上传凭据", false)
	}
	if c.Transfer == nil {
		return Result{}, failure("EXECUTOR_UNAVAILABLE", "上传执行服务尚未配置", false)
	}
	receipt, e := c.Transfer(ctx, TransferPlan{Operation: "cloudflare-assets", Directory: artifact.Directory, Files: artifact.Manifest.Files}, TransferSecrets{JWT: jwt})
	if e != nil {
		return Result{}, e
	}
	if !receipt.Verified {
		return Result{}, failure("UPLOAD_FAILED", "静态资源尚未核验，未提交部署", false)
	}
	manifest := receipt.Manifest
	expectedCount := 0
	for _, file := range artifact.Manifest.Files {
		if ignoredCF(file.Path) {
			continue
		}
		expectedCount++
		value := manifest["/"+file.Path]
		decoded, err := hex.DecodeString(value)
		if err != nil || len(decoded) != 16 || strings.ToLower(value) != value {
			return Result{}, failure("UPLOAD_RECEIPT_INVALID", "资源上传回执与产物不一致", false)
		}
	}
	if len(manifest) != expectedCount {
		return Result{}, failure("UPLOAD_RECEIPT_INVALID", "资源上传回执与产物不一致", false)
	}
	// Manifest creation is the only commit point. All previous operations create
	// immutable temporary assets and cannot change the current deployment.
	if _, e = build.VerifyArtifact(artifact.Directory, releaseID); e != nil {
		return Result{}, e
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	raw, _ := json.Marshal(manifest)
	for _, field := range [][2]string{{"manifest", string(raw)}, {"branch", branch}, {"commit_message", "sedge:" + releaseID}, {"commit_dirty", "true"}} {
		if e = form.WriteField(field[0], field[1]); e != nil {
			return Result{}, e
		}
	}
	for _, name := range []string{"_headers", "_redirects"} {
		f, e := os.Open(filepath.Join(artifact.Directory, name))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return Result{}, e
		}
		info, statErr := f.Stat()
		if statErr != nil || info.Size() > 2*1024*1024 {
			f.Close()
			return Result{}, failure("DEPLOYMENT_CAPACITY_BLOCKED", "部署响应头或跳转配置过大", false)
		}
		part, e := form.CreateFormFile(name, name)
		if e == nil {
			_, e = io.Copy(part, io.LimitReader(f, 2*1024*1024+1))
		}
		f.Close()
		if e != nil {
			return Result{}, e
		}
	}
	if e = form.Close(); e != nil {
		return Result{}, e
	}
	if e = c.beforeSubmit(ctx); e != nil {
		return Result{}, e
	}
	v, e := c.cf(ctx, t, "/deployments", http.MethodPost, &body, form.FormDataContentType(), true)
	if e != nil {
		if uncertain(e) {
			return unknown("", ""), nil
		}
		return Result{}, e
	}
	if text(v, "id") == "" {
		return unknown("", ""), nil
	}
	return result("verifying", text(v, "id"), publicURL(text(v, "url"))), nil
}

func (c *Client) transferCF(ctx context.Context, plan TransferPlan, jwt string) (map[string]string, error) {
	files := []cfFile{}
	hashes := []string{}
	known := map[string]bool{}
	manifest := map[string]string{}
	for _, f := range plan.Files {
		if ignoredCF(f.Path) {
			continue
		}
		handle, e := os.Open(filepath.Join(plan.Directory, filepath.FromSlash(f.Path)))
		if e != nil {
			return nil, e
		}
		hash, e := CFHash(handle, f.Path)
		handle.Close()
		if e != nil {
			return nil, e
		}
		files = append(files, cfFile{f, hash, contentType(f.Path)})
		manifest["/"+f.Path] = hash
		if !known[hash] {
			known[hash] = true
			hashes = append(hashes, hash)
		}
	}
	missing, e := c.cfAssets(ctx, jwt, "check-missing", map[string]any{"hashes": hashes})
	if e != nil {
		return nil, e
	}
	missingSet := map[string]bool{}
	values, ok := missing.([]any)
	if !ok {
		return nil, failure("PROVIDER_RESPONSE", "平台资源检查响应无效", false)
	}
	for _, v := range values {
		h, ok := v.(string)
		if !ok || !known[h] {
			return nil, failure("PROVIDER_RESPONSE", "平台资源检查响应无效", false)
		}
		missingSet[h] = true
	}
	for _, file := range files {
		if !missingSet[file.Hash] {
			continue
		}
		if e = c.uploadCFFile(ctx, jwt, plan.Directory, file); e != nil {
			return nil, e
		}
		delete(missingSet, file.Hash)
	}
	if _, e = c.cfAssets(ctx, jwt, "upsert-hashes", map[string]any{"hashes": hashes}); e != nil {
		return nil, e
	}

	return manifest, nil
}

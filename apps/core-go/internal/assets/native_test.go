//go:build native

package assets

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/imageprocess"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"testing"
)

// This optional native suite drives the real libvips file protocol through the
// upload, version, durable job, local delivery and final media receipt workflow.
func TestNativeImageAuthoringWorkflow(t *testing.T) {
	s, p, ex := newAssetFixture(t)
	ctx := context.Background()
	s.options.ImageProcessorVersion = imageprocess.ProcessorVersion()
	ex.run = func(ctx context.Context, kind, input string) (string, error) {
		in, e := os.Open(input)
		if e != nil {
			return "", e
		}
		defer in.Close()
		wire := filepath.Join(s.Root(), database.MustID()+"-wire")
		out, e := os.Create(wire)
		if e != nil {
			return "", e
		}
		e = imageprocess.Run(ctx, in, out, imageprocess.RunOptions{WorkRoot: s.Root()})
		out.Close()
		if e != nil {
			return "", e
		}
		f, e := os.Open(wire)
		if e != nil {
			return "", e
		}
		defer f.Close()
		reader := bufio.NewReader(f)
		line, e := reader.ReadBytes('\n')
		if e != nil {
			return "", e
		}
		var header struct {
			SchemaVersion int    `json:"schemaVersion"`
			Size          int64  `json:"size"`
			SHA256        string `json:"sha256"`
		}
		if e = json.Unmarshal(line, &header); e != nil {
			return "", e
		}
		payload := filepath.Join(s.Root(), database.MustID()+"-payload")
		dest, e := os.Create(payload)
		if e != nil {
			return "", e
		}
		hash := sha256.New()
		n, e := io.Copy(io.MultiWriter(dest, hash), reader)
		dest.Close()
		if e != nil {
			return "", e
		}
		if header.SchemaVersion != 2 || n != header.Size || hex.EncodeToString(hash.Sum(nil)) != header.SHA256 {
			t.Fatal("native output envelope integrity")
		}
		return payload, nil
	}
	var original bytes.Buffer
	canvas := image.NewNRGBA(image.Rect(0, 0, 960, 640))
	for y := 0; y < 640; y++ {
		for x := 0; x < 960; x++ {
			canvas.Set(x, y, color.NRGBA{uint8(x % 251), uint8(y % 241), 40, 255})
		}
	}
	if e := png.Encode(&original, canvas); e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(original.Bytes())
	op := database.MustID()
	input := map[string]any{"operationId": op, "name": "authoring.png", "mime": "image/png", "size": original.Len(), "sha256": hex.EncodeToString(sum[:]), "alt": "图片说明", "group": "发布图片"}
	media, e := s.UploadImage(ctx, p, bytes.NewReader(original.Bytes()), input)
	if e != nil {
		t.Fatal(e)
	}
	if media["alt"] != "图片说明" || media["deliveryMode"] != "bundled" {
		t.Fatalf("media result %v", media)
	}
	again, e := s.UploadImage(ctx, p, bytes.NewReader(original.Bytes()), input)
	if e != nil || again["id"] != media["id"] || ex.calls["media"] != 1 {
		t.Fatalf("image operation replay %v %v calls=%v", again, e, ex.calls)
	}
	receipt, e := s.ImageUploadReceipt(ctx, p, op)
	if e != nil || receipt["state"] != "succeeded" {
		t.Fatalf("image receipt %v %v", receipt, e)
	}
	upload, e := s.UploadReceipt(ctx, p, op)
	if e != nil {
		t.Fatal(e)
	}
	source := upload["sourceId"].(string)
	version, e := s.CreateVersion(ctx, p, source, map[string]any{"operationId": database.MustID(), "recipe": map[string]any{"rotation": 90, "crop": map[string]any{"left": 0, "top": 0, "width": 600, "height": 400}, "widths": []any{320}, "format": "webp"}})
	if e != nil {
		t.Fatal(e)
	}
	job := version.(map[string]any)["jobId"].(string)
	if _, e = s.RunJob(ctx, job); e != nil {
		t.Fatal(e)
	}
	result, e := s.Job(ctx, p, job)
	if e != nil || result["state"] != "ready" {
		t.Fatalf("new version %v %v", result, e)
	}
	files, e := s.DB.Query(ctx, "SELECT role,width,height FROM asset_files WHERE version_id=?", result["versionId"])
	if e != nil {
		t.Fatal(e)
	}
	for _, f := range files {
		if f.String("role") == "original" && (f.Int("width") != 600 || f.Int("height") != 400) {
			t.Fatalf("crop rotate dimensions %v", f)
		}
	}
	if e = s.VerifyBackupFiles(ctx, s.Root()); e != nil {
		t.Fatal(e)
	}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, e := writer.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="authoring.png"`}, "Content-Type": {"image/png"}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = part.Write(original.Bytes()); e != nil {
		t.Fatal(e)
	}
	for k, v := range map[string]string{"operationId": op, "alt": "图片说明", "group": "发布图片"} {
		if e = writer.WriteField(k, v); e != nil {
			t.Fatal(e)
		}
	}
	if e = writer.Close(); e != nil {
		t.Fatal(e)
	}
	mux := http.NewServeMux()
	s.RegisterRoutes(func(pattern string, admin bool, h func(*http.Request) (any, int, error)) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v, status, e := h(r)
			if e != nil {
				http.Error(w, e.Error(), 500)
				return
			}
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]any{"data": v})
		})
		mux.Handle(pattern, s.Security.Require(handler))
	})
	request := httptest.NewRequest("POST", "/api/admin/media", &form)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("X-CSRF-Token", "csrf")
	request.AddCookie(&http.Cookie{Name: "sedge_session", Value: "asset-test-session"})
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != 201 {
		t.Fatalf("multipart image route %d %s", response.Code, response.Body.String())
	}
	var received struct {
		Data map[string]any `json:"data"`
	}
	if e = json.Unmarshal(response.Body.Bytes(), &received); e != nil || received.Data["id"] != media["id"] {
		t.Fatalf("multipart replay %v %v", received, e)
	}
	request = httptest.NewRequest("GET", "/api/admin/media/query?page=1&pageSize=100", nil)
	request.AddCookie(&http.Cookie{Name: "sedge_session", Value: "asset-test-session"})
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatalf("media query route %d %s", response.Code, response.Body.String())
	}

}

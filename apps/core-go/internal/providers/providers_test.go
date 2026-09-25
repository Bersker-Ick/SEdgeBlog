package providers

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
)

//go:embed hashes.generated.json
var hashVectors []byte

func TestCFHashesMatchLockedWrangler(t *testing.T) {
	var cases []struct{ Path, Base64, Hash string }
	if e := json.Unmarshal(hashVectors, &cases); e != nil {
		t.Fatal(e)
	}
	for _, v := range cases {
		b, e := base64.StdEncoding.DecodeString(v.Base64)
		if e != nil {
			t.Fatal(e)
		}
		h, e := CFHash(bytes.NewReader(b), v.Path)
		if e != nil || h != v.Hash {
			t.Fatalf("%s hash %s expected %s (%v)", v.Path, h, v.Hash, e)
		}
	}
}
func artifact(t *testing.T) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "artifact")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	id := "release-test"
	for name, body := range map[string]string{"index.html": "<h1>hello</h1>", "release.json": `{"releaseId":"release-test"}`, "_headers": "/*\n  X-Content-Type-Options: nosniff\n", "_redirects": "/old / 301\n"} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	files, e := build.Inventory(dir)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := build.FilesJSON(files)
	if e != nil {
		t.Fatal(e)
	}
	hash := sha256.Sum256(raw)
	m := build.Manifest{SchemaVersion: 1, ReleaseID: id, Generation: 1, BundleSHA256: strings.Repeat("a", 64), Files: files, SHA256: hex.EncodeToString(hash[:])}
	raw, _ = json.Marshal(m)
	if e = os.WriteFile(dir+".manifest.json", raw, 0600); e != nil {
		t.Fatal(e)
	}
	return dir, id
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func localClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewTLSServer(h)
	t.Cleanup(server.Close)
	endpoint, _ := url.Parse(server.URL)
	base := server.Client().Transport
	client := &Client{HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		copy := r.Clone(r.Context())
		u := *r.URL
		copy.URL = &u
		copy.Host = r.URL.Host
		copy.URL.Scheme = endpoint.Scheme
		copy.URL.Host = endpoint.Host
		return base.RoundTrip(copy)
	})}, Token: func(string) string { return "test-token" }}
	client.Transfer = client.DirectTransfer
	return client
}
func cfTarget() Target {
	return Target{ID: "cf-test", Provider: "cloudflare-pages", ProjectName: "test-project", Environment: "preview", Branch: "sedge-preview", AccountID: strings.Repeat("a", 32)}
}
func answer(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
}
func TestCFNativeUploadAndLostCommitReceipt(t *testing.T) {
	dir, id := artifact(t)
	submitted, uploads := 0, 0
	lost := true
	var manifest map[string]string
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "test.pages.dev" {
			io.WriteString(w, `{"releaseId":"release-test"}`)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/upload-token"):
			answer(w, map[string]string{"jwt": "upload-only-jwt"})
		case strings.HasSuffix(r.URL.Path, "/check-missing"):
			var v struct {
				Hashes []string `json:"hashes"`
			}
			json.NewDecoder(r.Body).Decode(&v)
			if r.Header.Get("Authorization") != "Bearer upload-only-jwt" {
				t.Error("wrong asset credentials")
			}
			answer(w, v.Hashes)
		case strings.HasSuffix(r.URL.Path, "/assets/upload"):
			var payload []struct {
				Key, Value string
				Metadata   struct{ ContentType string }
				Base64     bool
			}
			if e := json.NewDecoder(r.Body).Decode(&payload); e != nil {
				t.Error(e)
			}
			if len(payload) != 1 || !payload[0].Base64 || payload[0].Metadata.ContentType == "" {
				t.Error("bad upload payload")
			}
			if _, e := base64.StdEncoding.DecodeString(payload[0].Value); e != nil {
				t.Error(e)
			}
			uploads++
			answer(w, map[string]any{})
		case strings.HasSuffix(r.URL.Path, "/upsert-hashes"):
			answer(w, map[string]any{})
		case strings.HasSuffix(r.URL.Path, "/deployments") && r.Method == "POST":
			submitted++
			if e := r.ParseMultipartForm(1024 * 1024); e != nil {
				t.Error(e)
			}
			if r.FormValue("commit_message") != "sedge:"+id || r.FormValue("branch") != "sedge-preview" || r.Header.Get("Authorization") != "Bearer test-token" {
				t.Error("deployment identity")
			}
			if e := json.Unmarshal([]byte(r.FormValue("manifest")), &manifest); e != nil {
				t.Error(e)
			}
			if len(manifest) != 2 || manifest["/_headers"] != "" {
				t.Error("special files included in resource manifest")
			}
			if _, _, e := r.FormFile("_headers"); e != nil {
				t.Error("headers missing")
			}
			if lost {
				conn, _, e := w.(http.Hijacker).Hijack()
				if e != nil {
					t.Error(e)
				}
				conn.Close()
				return
			}
			answer(w, map[string]string{"id": "dep-1", "url": "https://test.pages.dev"})
		case strings.HasSuffix(r.URL.Path, "/deployments"):
			answer(w, []any{map[string]any{"id": "dep-1", "environment": "preview", "branch": "sedge-preview", "url": "https://test.pages.dev", "latest_stage": map[string]string{"status": "success"}, "deployment_trigger": map[string]any{"metadata": map[string]string{"commit_message": "sedge:" + id, "branch": "sedge-preview"}}}})
		default:
			answer(w, map[string]any{"name": "test-project", "id": "project-id", "production_branch": "main", "source": nil})
		}
	})
	out, e := c.Deploy(context.Background(), cfTarget(), dir, id)
	if e != nil || out.State != "unknown" || submitted != 1 || uploads != 2 {
		t.Fatalf("%+v %v submissions%d uploads%d", out, e, submitted, uploads)
	}
	lost = false
	out = c.Reconcile(context.Background(), cfTarget(), "", id)
	if out.State != "succeeded" || submitted != 1 {
		t.Fatalf("reconciliation repeated submission: %+v", out)
	}
}
func TestCFRefusesWrongEnvironmentBeforeAssets(t *testing.T) {
	dir, id := artifact(t)
	calls := 0
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		answer(w, map[string]any{"name": "test-project", "production_branch": "sedge-preview", "source": nil})
	})
	_, e := c.Deploy(context.Background(), cfTarget(), dir, id)
	if e == nil || calls != 1 {
		t.Fatalf("environment check missing %v %d", e, calls)
	}
}
func TestCFReconcileRejectsMismatchedDeploymentIdentity(t *testing.T) {
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		answer(w, []any{map[string]any{
			"id":           "dep-1",
			"environment":  "production",
			"url":          "https://test.pages.dev",
			"latest_stage": map[string]string{"status": "success"},
			"deployment_trigger": map[string]any{"metadata": map[string]string{
				"commit_message": "sedge:release-test",
				"branch":         "main",
			}},
		}})
	})
	out := c.Reconcile(context.Background(), cfTarget(), "", "release-test")
	if out.State != "unknown" {
		t.Fatalf("mismatched deployment accepted: %+v", out)
	}
}

func TestCFReconcilePaginatesBoundedDeploymentRows(t *testing.T) {
	var pages []string
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "test.pages.dev" {
			io.WriteString(w, `{"releaseId":"release-test"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/deployments") {
			pages = append(pages, r.URL.Query().Get("page"))
			if r.URL.Query().Get("page") == "1" {
				rows := make([]any, 100)
				for i := range rows {
					rows[i] = map[string]any{"id": fmt.Sprintf("old-%d", i)}
				}
				answer(w, rows)
				return
			}
			answer(w, []any{map[string]any{
				"id":           "dep-1",
				"environment":  "production",
				"url":          "https://test.pages.dev",
				"latest_stage": map[string]string{"status": "success"},
				"deployment_trigger": map[string]any{"metadata": map[string]string{
					"commit_message": "sedge:release-test",
					"branch":         "sedge-preview",
				}},
			}})
			return
		}
		answer(w, map[string]any{"canonical_deployment": map[string]string{"id": "dep-1"}})
	})
	out := c.Reconcile(context.Background(), Target{ID: "cf-page", Provider: "cloudflare-pages", ProjectName: "test-project", Environment: "production", Branch: "sedge-preview", AccountID: strings.Repeat("a", 32)}, "", "release-test")
	if out.State != "succeeded" || len(pages) != 2 {
		t.Fatalf("pagination failed: %+v pages=%v", out, pages)
	}
}

func TestEdgeOneReconcilePaginatesBoundedDeploymentRows(t *testing.T) {
	var offsets []string
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "preview.edgeone.example" {
			io.WriteString(w, `{"releaseId":"release-test"}`)
			return
		}
		var body map[string]any
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Fatal(e)
		}
		var data any
		switch body["Action"] {
		case "DescribePagesProjects":
			data = map[string]any{"Projects": []any{map[string]any{"Name": "test-project", "Provider": "Upload", "ProjectId": "eo-project", "PresetDomain": "preview.edgeone.example", "IsTld": 1}}}
		case "DescribePagesDeployments":
			offsets = append(offsets, fmt.Sprint(body["Offset"]))
			if body["Offset"] == float64(0) {
				rows := make([]any, 50)
				for i := range rows {
					rows[i] = map[string]any{"DeploymentId": fmt.Sprintf("old-%d", i), "Status": "Success"}
				}
				data = map[string]any{"Deployments": rows}
			} else {
				data = map[string]any{"Deployments": []any{map[string]any{"DeploymentId": "eo-deploy", "Status": "Success", "Env": "Preview", "UsedInProd": false, "PreviewUrl": "https://preview.edgeone.example"}}}
			}
		default:
			t.Fatalf("unexpected action %v", body["Action"])
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"Code": 0, "Data": map[string]any{"Response": data}})
	})
	target := Target{ID: "eo-page", Provider: "edgeone", ProjectName: "test-project", ProjectID: "eo-project", Environment: "preview"}
	out := c.Reconcile(context.Background(), target, "", "release-test")
	if out.State != "succeeded" || len(offsets) != 2 || offsets[0] != "0" || offsets[1] != "50" {
		t.Fatalf("pagination failed: %+v offsets=%v", out, offsets)
	}
}

func TestEdgeOneReconcileRejectsMismatchedEnvironment(t *testing.T) {
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if e := json.NewDecoder(r.Body).Decode(&request); e != nil {
			t.Fatal(e)
		}
		var data any
		switch request["Action"] {
		case "DescribePagesProjects":
			data = map[string]any{"Projects": []any{map[string]any{"Name": "test-project", "Provider": "Upload", "ProjectId": "eo-project", "PresetDomain": "preview.edgeone.example", "IsTld": 1}}}
		case "DescribePagesDeployments":
			data = map[string]any{"Deployments": []any{map[string]any{"DeploymentId": "eo-deploy", "Status": "Success", "Env": "Production", "UsedInProd": true, "PreviewUrl": "https://preview.edgeone.example"}}}
		default:
			t.Fatalf("unexpected action %v", request["Action"])
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"Code": 0, "Data": map[string]any{"Response": data}})
	})
	target := Target{ID: "eo-test", Provider: "edgeone", ProjectName: "test-project", ProjectID: "eo-project", Environment: "preview"}
	out := c.Reconcile(context.Background(), target, "eo-deploy", "release-test")
	if out.State != "unknown" {
		t.Fatalf("mismatched environment accepted: %+v", out)
	}
}

func TestBeforeSubmitFencePreventsVisibleMutation(t *testing.T) {
	dir, id := artifact(t)
	submissions := 0
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/upload-token"):
			answer(w, map[string]string{"jwt": "jwt"})
		case strings.Contains(r.URL.Path, "/assets/"):
			answer(w, []string{})
		case strings.HasSuffix(r.URL.Path, "/deployments"):
			submissions++
			answer(w, map[string]string{"id": "unexpected"})
		default:
			answer(w, map[string]any{"name": "test-project", "production_branch": "main"})
		}
	})
	c.BeforeSubmit = func(context.Context) error { return context.Canceled }
	_, e := c.Deploy(context.Background(), cfTarget(), dir, id)
	if e != context.Canceled || submissions != 0 {
		t.Fatalf("fence not enforced %v %d", e, submissions)
	}
}
func TestRemoteDropsCookiesAndCrossOriginRedirect(t *testing.T) {
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "sensitive=secret")
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "https://other.example/secret")
			w.WriteHeader(302)
			return
		}
		w.Header().Set("Content-Disposition", "attachment; filename=doc.pdf")
		w.WriteHeader(206)
		io.WriteString(w, "part")
	})
	v, e := c.remote(context.Background(), cfTarget(), "https://test.pages.dev", "/file", false, ResourceOptions{Range: "bytes=0-3"})
	if e != nil || v.Headers["set-cookie"] != "" || v.Status != 206 {
		t.Fatal(v, e)
	}
	_, e = c.remote(context.Background(), cfTarget(), "https://test.pages.dev", "/redirect", false, ResourceOptions{})
	if e == nil {
		t.Fatal("cross-origin redirect accepted")
	}
}

func TestEdgeOneNativeTemporaryUploadsAndIdentityReconcile(t *testing.T) {
	dir, id := artifact(t)
	uploads, creates := 0, 0
	var prefix string
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.Host, ".cos.accelerate.myqcloud.com") {
			if r.Method != "PUT" || !strings.Contains(r.Header.Get("Authorization"), "q-signature=") || r.Header.Get("X-Cos-Security-Token") == "" {
				t.Error("COS SDK auth missing")
			}
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
			if len(parts) < 3 || parts[0] != "temp" || !strings.HasPrefix(parts[1], "sedge-"+id+"-") {
				t.Error("temporary prefix not scoped")
			}
			prefix = parts[0] + "/" + parts[1]
			uploads++
			raw, _ := io.ReadAll(r.Body)
			w.Header().Set("x-cos-hash-crc64ecma", fmt.Sprint(crc64.Checksum(raw, crc64.MakeTable(crc64.ECMA))))
			w.Header().Set("ETag", "\"part-etag\"")
			w.WriteHeader(200)
			return
		}
		if r.Host == "preview.edgeone.example" {
			if !strings.Contains(r.Header.Get("Cookie"), "eo_token=") {
				t.Error("missing preview token")
			}
			io.WriteString(w, `{"releaseId":"release-test"}`)
			return
		}
		var v map[string]any
		if e := json.NewDecoder(r.Body).Decode(&v); e != nil {
			t.Error(e)
		}
		var data any
		switch v["Action"] {
		case "DescribePagesProjects":
			data = map[string]any{"Projects": []any{map[string]any{"Name": "test-project", "Provider": "Upload", "ProjectId": "eo-project", "PresetDomain": "preview.edgeone.example", "IsTld": 0}}}
		case "DescribePagesCosTempToken":
			data = map[string]any{"Bucket": "bucket-123456", "Region": "ap-shanghai", "TargetPath": "temp", "Credentials": map[string]string{"TmpSecretId": "temporary-key", "TmpSecretKey": "temporary-secret", "Token": "temporary-token"}}
		case "CreatePagesDeployment":
			creates++
			if v["TempBucketPath"] != prefix || v["Env"] != "Preview" {
				t.Error("wrong commit target")
			}
			data = map[string]string{"DeploymentId": "eo-deploy"}
		case "DescribePagesDeployments":
			data = map[string]any{"Deployments": []any{map[string]any{"DeploymentId": "eo-deploy", "Status": "Success", "Env": "Preview", "UsedInProd": false, "PreviewUrl": "https://preview.edgeone.example"}}}
		case "DescribePagesEncipherToken":
			data = map[string]any{"Token": "access", "Timestamp": 12345}
		default:
			t.Errorf("unexpected action %v", v["Action"])
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"Code": 0, "Data": map[string]any{"Response": data}})
	})
	target := Target{ID: "eo-test", Provider: "edgeone", ProjectName: "test-project", ProjectID: "eo-project", Environment: "preview"}
	out, e := c.Deploy(context.Background(), target, dir, id)
	if e != nil || out.State != "verifying" || uploads != 4 || creates != 1 {
		t.Fatalf("%+v %v uploads%d creates%d", out, e, uploads, creates)
	}
	out = c.Reconcile(context.Background(), target, "eo-deploy", id)
	if out.State != "succeeded" || creates != 1 {
		t.Fatalf("%+v", out)
	}
}
func TestRemovedAPIRecordStillRequiresCDNGone(t *testing.T) {
	deletes := 0
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "test.pages.dev" {
			io.WriteString(w, "still readable")
			return
		}
		if r.Method == "DELETE" {
			deletes++
		}
		w.WriteHeader(404)
		io.WriteString(w, `{"success":false}`)
	})
	r := c.Remove(context.Background(), cfTarget(), "dep-1", "release-test", &RemovalVerification{URL: "https://test.pages.dev", Paths: []string{"/article"}})
	if r.State != "unknown" || deletes != 0 {
		t.Fatal(r, deletes)
	}
}

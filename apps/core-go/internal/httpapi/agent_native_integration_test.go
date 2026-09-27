//go:build native

package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/aiclient"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/imageprocess"
	_ "golang.org/x/image/webp"
)

// nativeAgentExecutor transports the production image file protocol to libvips
// in process. It does not manufacture processing results or delivery receipts.
type nativeAgentExecutor struct {
	db    *database.Store
	root  string
	calls int
}

func (x *nativeAgentExecutor) Enqueue(ctx context.Context, kind, input string) (string, error) {
	return x.EnqueueLinked(ctx, kind, input, nil)
}
func (x *nativeAgentExecutor) EnqueueLinked(ctx context.Context, kind, input string, link func(context.Context, string) error) (string, error) {
	if kind != "media" {
		return "", fmt.Errorf("unexpected native test executor kind %s", kind)
	}
	id := database.MustID()
	raw, e := os.ReadFile(input)
	if e != nil {
		return "", e
	}
	path := filepath.Join(x.root, id+".input")
	if e = os.WriteFile(path, raw, 0600); e != nil {
		return "", e
	}
	digest := sha256.Sum256(raw)
	e = x.db.Tx(ctx, func(ctx context.Context) error {
		_, e := x.db.Exec(ctx, "INSERT INTO go_executor_tasks(id,kind,input_path,input_digest,executor_digest,resource_revision,instance_id,epoch,attempt,fence,execution_key,state,created_at,updated_at) VALUES(?,?,?,?,?,'native-test','native-test','native-test',1,1,?,'queued',?,?)", id, kind, path, hex.EncodeToString(digest[:]), imageprocess.ProcessorVersion(), id, database.Now(), database.Now())
		if e != nil {
			return e
		}
		if link != nil {
			return link(ctx, id)
		}
		return nil
	})
	return id, e
}
func (x *nativeAgentExecutor) Await(ctx context.Context, id string) (string, error) {
	row, e := x.db.One(ctx, "SELECT input_path,output_path,state FROM go_executor_tasks WHERE id=?", id)
	if e != nil {
		return "", e
	}
	if row.String("state") == "accepted" {
		return row.String("output_path"), nil
	}
	in, e := os.Open(row.String("input_path"))
	if e != nil {
		return "", e
	}
	defer in.Close()
	var wire bytes.Buffer
	x.calls++
	if e = imageprocess.Run(ctx, in, &wire, imageprocess.RunOptions{WorkRoot: x.root}); e != nil {
		return "", e
	}
	reader := bufio.NewReader(&wire)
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
	path := filepath.Join(x.root, id+".result")
	out, e := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if e != nil {
		return "", e
	}
	sum := sha256.New()
	n, e := io.Copy(io.MultiWriter(out, sum), reader)
	closeErr := out.Close()
	if e != nil {
		return "", e
	}
	if closeErr != nil {
		return "", closeErr
	}
	if header.SchemaVersion != 2 || header.Size != n || header.SHA256 != hex.EncodeToString(sum.Sum(nil)) {
		return "", errors.New("native image output envelope failed integrity")
	}
	_, e = x.db.Exec(ctx, "UPDATE go_executor_tasks SET state='accepted',output_path=?,updated_at=? WHERE id=?", path, database.Now(), id)
	return path, e
}
func nativeAgentPNG(t *testing.T, dir, name string, width, height int, noise bool) string {
	t.Helper()
	canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
	seed := uint32(0x12345678)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if noise {
				seed ^= seed << 13
				seed ^= seed >> 17
				seed ^= seed << 5
				canvas.SetNRGBA(x, y, color.NRGBA{uint8(seed), uint8(seed >> 8), uint8(seed >> 16), 255})
			} else {
				canvas.SetNRGBA(x, y, color.NRGBA{uint8(x % 251), uint8(y % 241), uint8(len(name) * 11), 255})
			}
		}
	}
	path := filepath.Join(dir, name)
	f, e := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if e != nil {
		t.Fatal(e)
	}
	e = png.Encode(f, canvas)
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	return path
}
func nativeAgentCLIUpload(t *testing.T, f *agentHTTPFixture, profile, path, op, policy, session string) map[string]any {
	t.Helper()
	args := []string{"ai", "--config", profile, "upload", path, "--operation-id", op, "--storage-policy", policy, "--json"}
	if session != "" {
		args = append(args, "--session", session)
	}
	var out, stderr bytes.Buffer
	if e := aiclient.Run(context.Background(), args, strings.NewReader(""), &out, &stderr); e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(out.Bytes(), []byte(f.token)) || bytes.Contains(stderr.Bytes(), []byte(f.token)) {
		t.Fatal("upload output exposed token")
	}
	var result struct {
		Data map[string]any `json:"data"`
	}
	if e := json.Unmarshal(out.Bytes(), &result); e != nil {
		t.Fatal(e)
	}
	return result.Data
}
func TestAgentNativeOrderedImagesResumeFrozenStorageSaveAndSubmit(t *testing.T) {
	f := newAgentHTTPFixture(t)
	ctx := context.Background()
	assetRoot := f.app.Assets.Root()
	if e := os.MkdirAll(assetRoot, 0700); e != nil {
		t.Fatal(e)
	}
	engine := &nativeAgentExecutor{db: f.app.DB, root: assetRoot}
	f.app.Assets = assets.New(f.app.DB, f.app.Security, f.app.Storage, assets.Options{Root: assetRoot, Executors: engine, ImageProcessorVersion: imageprocess.ProcessorVersion(), Available: func(kind string) bool { return kind == "media" }})
	policy1 := f.mustRequest(f.browser, "POST", "/api/admin/storage-policies", map[string]any{"operationId": database.MustID(), "name": "Original local location", "driver": "local-bundle"}, "", nil, 201).data
	policy2 := f.mustRequest(f.browser, "POST", "/api/admin/storage-policies", map[string]any{"operationId": database.MustID(), "name": "New local location", "driver": "local-bundle"}, "", nil, 201).data
	p1, p2 := policy1["id"].(string), policy2["id"].(string)
	f.mustRequest(f.browser, "POST", "/api/admin/storage-policies/"+p1+"/default", map[string]any{"operationId": database.MustID(), "baseRevision": policy1["revision"]}, "", nil, 200)
	ops := []string{"context.get", "capabilities.list", "uploads.begin", "uploads.get", "asset-jobs.get", "assets.get", "assets.search", "content.save", "content.get", "reviews.submit"}
	grant := f.mustRequest(f.browser, "POST", "/api/admin/agent-grants", map[string]any{"name": "Native authoring", "operations": ops, "contentScope": "own", "contentIds": []string{}, "targetIds": []string{}, "storagePolicyIds": []string{p1, p2}, "maxUploadBytes": 15 << 20, "maxBatchItems": 10, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}, "", nil, 201)
	f.token = grant.data["token"].(string)
	f.grantID = grant.data["grant"].(map[string]any)["id"].(string)
	profile := f.cliProfile(f.token, f.instance)
	dir := t.TempDir()
	files := []string{nativeAgentPNG(t, dir, "A.png", 320, 240, false), nativeAgentPNG(t, dir, "B.png", 1450, 1450, true), nativeAgentPNG(t, dir, "C.png", 480, 320, false)}
	urls := make([]string, 3)
	finish := func(receipt map[string]any, index int) {
		t.Helper()
		job, _ := receipt["jobId"].(string)
		if job == "" {
			t.Fatal("upload did not create durable image job")
		}
		ran, e := f.app.Assets.RunJob(ctx, job)
		if e != nil || !ran {
			t.Fatal(ran, e)
		}
		status := f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/uploads/"+receipt["id"].(string), nil, f.token, nil, 200)
		if status.data["state"] != "ready" {
			t.Fatalf("image is not ready: %v", status.data["error"])
		}
		asset := f.invoke("assets.get", map[string]any{"id": status.data["sourceId"]}, 200)
		u, _ := asset.data["url"].(string)
		if !strings.HasPrefix(u, "/_media/") {
			t.Fatal("local image delivery missing")
		}
		urls[index] = u
		response, e := f.browser.Get(f.server.URL + u)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatal("delivered URL not readable", response.StatusCode)
		}
		config, _, e := image.DecodeConfig(response.Body)
		if e != nil || config.Width < 1 || config.Height < 1 {
			t.Fatal("delivered bytes are not a decoded image", e)
		}
	}
	aOp := database.MustID()
	aReceipt := nativeAgentCLIUpload(t, f, profile, files[0], aOp, p1, "")
	finish(aReceipt, 0)
	partial := f.saveInput(database.MustID(), "/native-three-images")
	partial["content"].(map[string]any)["body"] = fmt.Sprintf("图文顺序验收\n\n![A](%s)\n\n", urls[0])
	draft := f.invoke("content.save", partial, 200)
	bBytes, e := os.ReadFile(files[1])
	if e != nil {
		t.Fatal(e)
	}
	if len(bBytes) <= 5<<20 {
		t.Fatal("resume fixture must span two parts")
	}
	bOp := database.MustID()
	sum := sha256.Sum256(bBytes)
	b := f.mustRequest(f.server.Client(), "POST", "/api/agent/v1/uploads", map[string]any{"operationId": bOp, "storagePolicyId": p1, "name": "B.png", "mime": "image/png", "size": len(bBytes), "sha256": hex.EncodeToString(sum[:])}, f.token, nil, 200)
	bID := b.data["id"].(string)
	// End the first client run after the server durably acknowledges part zero.
	partHash := sha256.Sum256(bBytes[:5<<20])
	req, e := http.NewRequest("PUT", f.server.URL+"/api/agent/v1/uploads/"+bID+"/parts/0", bytes.NewReader(bBytes[:5<<20]))
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("X-SEdge-Instance-ID", f.instance)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Part-SHA256", hex.EncodeToString(partHash[:]))
	res, e := f.server.Client().Do(req)
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal("part zero not accepted", res.StatusCode)
	}
	pending := f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/uploads/"+bID, nil, f.token, nil, 200)
	if pending.data["state"] != "receiving" || len(pending.data["receivedParts"].([]any)) != 1 {
		t.Fatal("interrupted session lost part zero")
	}
	_, other := f.newGrant([]string{"uploads.get", "uploads.begin", "asset-jobs.get"}, "own", nil)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/uploads/"+bID, nil, other, nil, 404)
	f.mustRequest(f.browser, "POST", "/api/admin/storage-policies/"+p2+"/default", map[string]any{"operationId": database.MustID(), "baseRevision": policy2["revision"]}, "", nil, 200)
	bReceipt := nativeAgentCLIUpload(t, f, profile, files[1], bOp, p2, bID)
	finish(bReceipt, 1)
	binding, e := f.app.DB.One(ctx, "SELECT binding FROM asset_storage_bindings WHERE entity_type='upload' AND entity_id=?", bID)
	if e != nil {
		t.Fatal(e)
	}
	var frozen map[string]any
	if e = json.Unmarshal([]byte(binding.String("binding")), &frozen); e != nil || frozen["policyId"] != p1 {
		t.Fatal("resume moved original storage binding", e)
	}
	cReceipt := nativeAgentCLIUpload(t, f, profile, files[2], database.MustID(), p2, "")
	finish(cReceipt, 2)
	if engine.calls != 3 {
		t.Fatal("resumed upload redundantly processed native images", engine.calls)
	}
	body := "图文顺序验收\n\n"
	for i, u := range urls {
		body += fmt.Sprintf("![%c](%s)\n\n", 'A'+i, u)
	}
	input := f.saveInput(database.MustID(), "/native-three-images")
	input["contentId"] = draft.data["id"]
	input["content"].(map[string]any)["baseRevision"] = draft.data["revision"]
	input["content"].(map[string]any)["body"] = body
	saved := f.invoke("content.save", input, 200)
	got := f.invoke("content.get", map[string]any{"id": saved.data["id"], "includeBody": true}, 200)
	if got.data["content"].(map[string]any)["body"] != body {
		t.Fatal("ordered image references changed in saved draft")
	}
	submitted := f.invoke("reviews.submit", map[string]any{"operationId": database.MustID(), "id": saved.data["id"], "revision": saved.data["revision"]}, 200)
	if submitted.data["state"] != "submitted" {
		t.Fatal("image draft submission incomplete")
	}
	f.mustRequest(f.browser, "DELETE", "/api/admin/agent-grants/"+f.grantID, nil, "", nil, 200)
	f.mustRequest(f.server.Client(), "GET", "/api/agent/v1/uploads/"+bID, nil, f.token, nil, 401)
}

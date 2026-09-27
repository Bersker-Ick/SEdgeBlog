package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
)

// This checks the HTTP boundary's durable executor input. The receiving fixture
// deliberately rejects execution; renderer behavior belongs to real executor
// integration tests, and this test must not manufacture a successful preview.
func TestPreviewEnqueuesReadyMediaManifestWithResponsiveAndAttachmentMetadata(t *testing.T) {
	app, token, csrf := themeHTTPFixture(t)
	ctx := context.Background()
	actor, e := app.Security.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	imageSource, imageVersion, imageMedia := database.MustID(), database.MustID(), database.MustID()
	pdfSource, pdfVersion := database.MustID(), database.MustID()
	waitingSource, waitingVersion := database.MustID(), database.MustID()
	imageURL := "/_media/" + imageVersion + "/original.png"
	smallURL := "/_media/" + imageVersion + "/w320.webp"
	pdfURL := "/_media/" + pdfVersion + "/pdf/document.pdf"
	const fileHash = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	source := func(id, kind, mime string) {
		t.Helper()
		_, e := app.DB.Exec(ctx, `INSERT INTO asset_sources(id,account_id,name,mime,kind,size,sha256,path,alt,group_name,created_at) VALUES(?,?,?, ?,?,12,?,'sources/synthetic','描述','',?)`, id, actor.AccountID, "synthetic", mime, kind, fileHash, database.Now())
		if e != nil {
			t.Fatal(e)
		}
	}
	version := func(id, source, state string, media any) {
		t.Helper()
		_, e := app.DB.Exec(ctx, `INSERT INTO asset_versions(id,source_id,recipe,processor_version,identity,state,media_id,created_at) VALUES(?,?,'{}','fixture',?,?,?,?)`, id, source, id, state, media, database.Now())
		if e != nil {
			t.Fatal(e)
		}
	}
	file := func(id, role, mime, url string, width, height int) {
		t.Helper()
		_, e := app.DB.Exec(ctx, `INSERT INTO asset_files(id,version_id,role,path,mime,size,sha256,width,height,url,remote_verified) VALUES(?,?,?,'versions/synthetic',?,12,?,?,?,?,1)`, database.MustID(), id, role, mime, fileHash, width, height, url)
		if e != nil {
			t.Fatal(e)
		}
	}
	source(imageSource, "image", "image/png")
	version(imageVersion, imageSource, "ready", imageMedia)
	file(imageVersion, "original", "image/png", imageURL, 640, 480)
	file(imageVersion, "responsive-320-webp", "image/webp", smallURL, 320, 240)
	source(pdfSource, "pdf", "application/pdf")
	version(pdfVersion, pdfSource, "ready", nil)
	file(pdfVersion, "original", "application/pdf", pdfURL, 0, 0)
	source(waitingSource, "image", "image/png")
	version(waitingVersion, waitingSource, "processing", nil)
	file(waitingVersion, "original", "image/png", "/_media/"+waitingVersion+"/waiting.png", 640, 480)
	received := make(chan []byte, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || !strings.Contains(r.URL.Path, "/blobs/") {
			http.Error(w, "unexpected fixture route", 400)
			return
		}
		raw, e := io.ReadAll(io.LimitReader(r.Body, (8<<20)+4096))
		if e != nil {
			http.Error(w, "fixture input error", 400)
			return
		}
		received <- raw
		http.Error(w, "fixture stops before execution", 503)
	}))
	defer receiver.Close()
	client, e := executor.New(executor.Options{URL: receiver.URL, InstanceID: "preview-test", Token: strings.Repeat("t", 32)})
	if e != nil {
		t.Fatal(e)
	}
	app.options.Executors = &executor.Manager{DB: app.DB, Root: t.TempDir(), Bindings: map[string]executor.TemplateBinding{"render": {Client: client, ExecutorDigest: strings.Repeat("a", 64), ResourceRevision: strings.Repeat("b", 64), MaxInputBytes: 9 << 20, MaxOutputBytes: 8 << 20}}}
	body := "![描述](" + imageURL + ")\n\n[文档](" + pdfURL + ")"
	w := themeCall(app, token, csrf, "POST", "/api/admin/preview", map[string]any{"format": "markdown", "body": body})
	if w.Code == 200 {
		t.Fatal("rejected execution reported a successful preview")
	}
	var wire []byte
	select {
	case wire = <-received:
	default:
		t.Fatal("HTTP preview never reached executor input", w.Code, w.Body.String())
	}
	reader := bufio.NewReader(bytes.NewReader(wire))
	line, e := reader.ReadBytes('\n')
	if e != nil {
		t.Fatal(e)
	}
	var manifest executor.InputManifest
	if e = json.Unmarshal(line, &manifest); e != nil {
		t.Fatal(e)
	}
	if manifest.Kind != "render" || len(manifest.Files) != 1 || manifest.Files[0].Name != "render.json" {
		t.Fatal("unexpected executor envelope", manifest)
	}
	raw, e := io.ReadAll(reader)
	if e != nil {
		t.Fatal(e)
	}
	if int64(len(raw)) != manifest.Files[0].Size || cryptox.SHA256(string(raw)) != manifest.Files[0].SHA256 {
		t.Fatal("preview payload differs from frozen digest")
	}
	var payload struct {
		Format, Body, SiteURL string
		MediaManifest         struct {
			SchemaVersion int `json:"schemaVersion"`
			Images        []struct {
				URL      string `json:"url"`
				Width    int    `json:"width"`
				Variants []struct {
					URL   string `json:"url"`
					Width int    `json:"width"`
				} `json:"variants"`
			} `json:"images"`
			Attachments []struct {
				URL, MIME, Kind, SHA256 string
				Size                    int
			} `json:"attachments"`
		} `json:"mediaManifest"`
	}
	if e = json.Unmarshal(raw, &payload); e != nil {
		t.Fatal(e)
	}
	if payload.Format != "markdown" || payload.Body != body || payload.SiteURL == "" {
		t.Fatal("preview content context lost", string(raw))
	}
	media := payload.MediaManifest
	if media.SchemaVersion != 1 || len(media.Images) != 1 || len(media.Attachments) != 1 {
		t.Fatal("ready media omitted or pending media exposed", string(raw))
	}
	img := media.Images[0]
	if img.URL != imageURL || img.Width != 640 || len(img.Variants) != 1 || img.Variants[0].URL != smallURL || img.Variants[0].Width != 320 {
		t.Fatal("responsive image contract absent", string(raw))
	}
	pdf := media.Attachments[0]
	if pdf.URL != pdfURL || pdf.Kind != "pdf" || pdf.MIME != "application/pdf" || pdf.Size != 12 || pdf.SHA256 != fileHash {
		t.Fatal("attachment contract absent", string(raw))
	}
	task, e := app.DB.One(ctx, "SELECT input_digest,state FROM go_executor_tasks WHERE kind='render'")
	if e != nil || task == nil || task.String("input_digest") != cryptox.SHA256(string(wire)) || task.String("state") != "queued" {
		t.Fatal("failed transport lost durable frozen input", task, e)
	}
}

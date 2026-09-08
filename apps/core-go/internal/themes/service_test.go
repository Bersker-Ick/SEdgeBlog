package themes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
)

func themeFixture(t *testing.T) *Service {
	t.Helper()
	root := t.TempDir()
	db, e := database.Open(filepath.Join(root, "site.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	s := &Service{DB: db, Root: filepath.Join(root, "themes"), DataDir: root, RuntimeDigest: strings.Repeat("a", 64), PreviewPattern: "http://{id}.preview.localhost:4372"}
	if e = os.MkdirAll(s.Root, 0700); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"paper", "column"} {
		source := filepath.Join("../../../..", "themes", name)
		archive := filepath.Join(root, name+".zip")
		if e = s.packBuiltin(source, archive); e != nil {
			t.Fatal(e)
		}
		pkg, e := s.storeArchive(context.Background(), archive, false)
		if e != nil {
			t.Fatal(e)
		}
		if e = s.register(context.Background(), pkg, true, "test fixture"); e != nil {
			t.Fatal(e)
		}
	}
	if e = s.Ensure(context.Background()); e != nil {
		t.Fatal(e)
	}
	return s
}
func wantCode(t *testing.T, e error, code string) {
	t.Helper()
	var typed *apierr.Error
	if !errors.As(e, &typed) || typed.Code != code {
		t.Fatalf("want %s, got %#v", code, e)
	}
}
func TestPackageDigestMatchesExistingNodeThemes(t *testing.T) {
	b, e := os.ReadFile("testdata/builtin-digests.json")
	if e != nil {
		t.Fatal(e)
	}
	var expected map[string]string
	if e = json.Unmarshal(b, &expected); e != nil {
		t.Fatal(e)
	}
	for name, want := range expected {
		files, e := packageInventory(filepath.Join("../../../..", "themes", name), true)
		if e != nil {
			t.Fatal(e)
		}
		if got := hash(packageFilesJSON(files)); got != want {
			t.Fatalf("%s Go=%s Node=%s", name, got, want)
		}
	}
}
func TestDraftConfigAndRuntimeNeverRewritePublishedSnapshot(t *testing.T) {
	s := themeFixture(t)
	ctx := context.Background()
	published, e := s.Publishing(ctx)
	if e != nil {
		t.Fatal(e)
	}
	digest := text(published, "packageDigest")
	if _, e = s.SaveConfig(ctx, digest, 1, Object{structField("accent", "#112233")}); e != nil {
		t.Fatal(e)
	}
	next, e := s.Publishing(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !same(published, next) {
		t.Fatal("draft changed published appearance")
	}
	revision := int64(2)
	frozen, e := s.Freeze(ctx, digest, &revision)
	if e != nil {
		t.Fatal(e)
	}
	if same(frozen, published) {
		t.Fatal("draft not versioned")
	}
	_, e = s.SaveConfig(ctx, digest, 1, Object{})
	wantCode(t, e, "THEME_CONFIG_CONFLICT")
	s.RuntimeDigest = strings.Repeat("b", 64)
	next, e = s.Publishing(ctx)
	if e != nil || !same(published, next) {
		t.Fatal("runtime upgraded historical snapshot", e)
	}
	wantCode(t, s.AssertPublishingCompatibility(ctx, next, nil), "THEME_RUNTIME_UPGRADE_REQUIRED")
	s.Executors = &executor.Manager{HistoricalBuildRuntimes: map[string]executor.TemplateBinding{strings.Repeat("a", 64): {ExecutorDigest: strings.Repeat("c", 64)}}}
	if e = s.AssertPublishingCompatibility(ctx, next, nil); e != nil {
		t.Fatal("registered historical build runtime rejected", e)
	}
	currentPreview, e := s.Freeze(ctx, digest, &revision)
	if e != nil || text(currentPreview, "runtimeDigest") != s.RuntimeDigest {
		t.Fatal("new theme preview did not freeze current runtime", e)
	}
	after, e := s.Publishing(ctx)
	if e != nil || !same(published, after) {
		t.Fatal("historical build registration changed published snapshot", e)
	}

	if e = s.Disable(ctx, digest); e == nil {
		t.Fatal("selected theme disabled")
	}
	row, e := s.DB.One(ctx, "SELECT count(*) n FROM theme_configs WHERE package_digest=?", digest)
	if e != nil || row.Int("n") != 2 {
		t.Fatal("conflict saved configuration")
	}
	archive, _ := s.ArchivePath(digest)
	f, e := os.OpenFile(archive, os.O_WRONLY|os.O_APPEND, 0600)
	if e == nil {
		f.Write([]byte("tamper"))
		f.Close()
	} else {
		os.Chmod(archive, 0600)
		f, _ = os.OpenFile(archive, os.O_WRONLY|os.O_APPEND, 0600)
		f.Write([]byte("tamper"))
		f.Close()
	}
	if _, e = s.ReadPackage(ctx, digest); e == nil {
		t.Fatal("modified theme archive accepted")
	}
}
func previewFixture(t *testing.T) (*Service, string) {
	t.Helper()
	s := themeFixture(t)
	ctx := context.Background()
	s.MakeBundle = func(ctx context.Context, selections []Object, theme, identity, extensions Object) (Object, error) {
		b := Object{structField("schemaVersion", 2)}
		b = append(b, identity...)
		return append(b, structField("theme", theme), structField("contents", []any{}), structField("redirects", []any{})), nil
	}
	row, e := s.DB.One(ctx, "SELECT * FROM theme_state WHERE id=1")
	if e != nil {
		t.Fatal(e)
	}
	preview, e := s.CreatePreview(ctx, PreviewInput{row.String("selected_digest"), 1, 1, nil}, "")
	if e != nil {
		t.Fatal(e)
	}
	id := preview["id"].(string)
	directory := filepath.Join(s.DataDir, "preview-test")
	os.Mkdir(directory, 0700)
	os.WriteFile(filepath.Join(directory, "index.html"), []byte("private preview"), 0600)
	os.WriteFile(filepath.Join(directory, "video.mp4"), []byte("0123456789"), 0600)
	os.WriteFile(filepath.Join(directory, "404.html"), []byte("not found"), 0600)
	if _, e = s.DB.Exec(ctx, "UPDATE theme_previews SET state='ready',artifact_dir=? WHERE id=?", directory, id); e != nil {
		t.Fatal(e)
	}
	return s, id
}
func TestPreviewSingleUseTicketHostIsolationAndExpiry(t *testing.T) {
	s, id := previewFixture(t)
	ctx := context.Background()
	access, e := s.PreviewAccess(ctx, id, "")
	if e != nil {
		t.Fatal(e)
	}
	u, _ := url.Parse(access["url"].(string))
	ticket := u.Query().Get("ticket")
	_, _, e = s.ExchangePreviewTicket(ctx, ticket, s.PreviewOrigin("another", ""))
	wantCode(t, e, "PREVIEW_ACCESS_EXPIRED")
	session, _, e := s.ExchangePreviewTicket(ctx, ticket, s.PreviewOrigin(id, ""))
	if e != nil {
		t.Fatal(e)
	}
	_, _, e = s.ExchangePreviewTicket(ctx, ticket, s.PreviewOrigin(id, ""))
	wantCode(t, e, "PREVIEW_ACCESS_EXPIRED")
	handler := s.PreviewHandler()
	request := func(path, rangeValue string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", s.PreviewOrigin(id, "")+path, nil)
		r.AddCookie(&http.Cookie{Name: "sedge_preview", Value: session})
		if rangeValue != "" {
			r.Header.Set("Range", rangeValue)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	w := request("/", "")
	if w.Code != 200 || w.Body.String() != "private preview" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("private preview failed: %d %s", w.Code, w.Body.String())
	}
	w = request("/video.mp4", "bytes=2-4")
	if w.Code != 206 || w.Body.String() != "234" {
		t.Fatal("media range failed", w.Code, w.Body.String())
	}
	if request("/%2e%2e/site.sqlite", "").Code != 404 {
		t.Fatal("path traversal served")
	}
	r := httptest.NewRequest("GET", s.PreviewOrigin(id, "")+"/sw.js", nil)
	r.AddCookie(&http.Cookie{Name: "sedge_preview", Value: session})
	r.Header.Set("Service-Worker", "script")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("service worker permitted")
	}
	if _, e = s.DB.Exec(ctx, "UPDATE theme_preview_sessions SET expires_at=?", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)); e != nil {
		t.Fatal(e)
	}
	if request("/", "").Code != 401 {
		t.Fatal("expired preview served")
	}
}
func TestPreviewCreationRechecksChangesAfterPreparation(t *testing.T) {
	s := themeFixture(t)
	ctx := context.Background()
	row, e := s.DB.One(ctx, "SELECT selected_digest FROM theme_state WHERE id=1")
	if e != nil {
		t.Fatal(e)
	}
	digest := row.String("selected_digest")
	s.MakeBundle = func(ctx context.Context, _ []Object, theme, identity, _ Object) (Object, error) {
		if _, e := s.SaveConfig(ctx, digest, 1, Object{}); e != nil {
			return nil, e
		}
		return Object{structField("theme", theme), structField("contents", []any{})}, nil
	}
	_, e = s.CreatePreview(ctx, PreviewInput{digest, 1, 1, nil}, "")
	wantCode(t, e, "THEME_PREVIEW_STALE")
	count, e := s.DB.One(ctx, "SELECT count(*) n FROM theme_previews")
	if e != nil || count.Int("n") != 0 {
		t.Fatal("stale preparation inserted preview")
	}
}

func TestPreviewAuthorizationRecheckedAfterPreparation(t *testing.T) {
	s := themeFixture(t)
	ctx := context.Background()
	row, e := s.DB.One(ctx, "SELECT * FROM theme_state WHERE id=1")
	if e != nil {
		t.Fatal(e)
	}
	prepared := false
	s.MakeBundle = func(ctx context.Context, selections []Object, theme, identity, extensions Object) (Object, error) {
		prepared = true
		b := Object{structField("schemaVersion", 2)}
		b = append(b, identity...)
		return append(b, structField("theme", theme), structField("contents", []any{}), structField("redirects", []any{})), nil
	}
	checks := 0
	_, e = s.CreatePreviewAuthorized(ctx, PreviewInput{row.String("selected_digest"), 1, 1, nil}, "", func(context.Context) error {
		checks++
		if prepared {
			return apierr.New(401, "ACCOUNT_CHANGED", "permission revoked during preparation")
		}
		return nil
	})
	wantCode(t, e, "ACCOUNT_CHANGED")
	if checks != 2 {
		t.Fatal("missing commit-time authorization", checks)
	}
	count, e := s.DB.One(ctx, "SELECT count(*) AS n FROM theme_previews")
	if e != nil || count.Int("n") != 0 {
		t.Fatal("revoked preview committed", count, e)
	}
}

func TestOnlineUpdateConfigRejectsChangedSourceAndPreservesPublishing(t *testing.T) {
	s := themeFixture(t)
	ctx := context.Background()
	rows, e := s.DB.Query(ctx, "SELECT package_digest FROM themes ORDER BY package_digest")
	if e != nil || len(rows) < 2 {
		t.Fatal(e)
	}
	from, to := rows[0].String("package_digest"), rows[1].String("package_digest")
	before, e := s.Publishing(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SaveConfig(ctx, from, 1, Object{}); e != nil {
		t.Fatal(e)
	}
	_, e = s.CopyConfigRevision(ctx, to, from, 1, 1)
	wantCode(t, e, "THEME_CONFIG_CONFLICT")
	row, e := s.DB.One(ctx, "SELECT max(revision) revision FROM theme_configs WHERE package_digest=?", to)
	if e != nil || row.Int("revision") != 1 {
		t.Fatal("stale source changed target", e)
	}
	if _, e = s.CopyConfigRevision(ctx, to, from, 2, 1); e != nil {
		t.Fatal(e)
	}
	after, e := s.Publishing(ctx)
	if e != nil || !same(before, after) {
		t.Fatal("config migration changed published theme", e)
	}
}

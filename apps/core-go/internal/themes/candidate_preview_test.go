package themes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func candidatePreviewFixture(t *testing.T) (*Service, context.Context, string, *bool) {
	t.Helper()
	s := themeFixture(t)
	ctx := context.Background()
	id := database.MustID()
	theme, e := s.Publishing(ctx)
	if e != nil {
		t.Fatal(e)
	}
	bundle := Object{structField("releaseId", id), structField("generation", int64(1)), structField("theme", theme), structField("contents", []any{})}
	directory := filepath.Join(s.DataDir, "releases", id)
	if e = os.MkdirAll(directory, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(directory, "index.html"), []byte("<h1>Frozen candidate</h1>"), 0600); e != nil {
		t.Fatal(e)
	}
	files, e := build.Inventory(directory)
	if e != nil {
		t.Fatal(e)
	}
	encoded, e := build.FilesJSON(files)
	if e != nil {
		t.Fatal(e)
	}
	manifest := build.Manifest{SchemaVersion: 1, ReleaseID: id, Generation: 1, BundleSHA256: hash(raw(bundle)), Files: files, SHA256: hash(encoded)}
	b, _ := json.Marshal(manifest)
	if e = os.WriteFile(directory+".manifest.json", b, 0600); e != nil {
		t.Fatal(e)
	}
	artifactJSON, _ := json.Marshal(build.Artifact{Directory: directory, Manifest: manifest})
	_, e = s.DB.Exec(ctx, "INSERT INTO agent_candidates(id,grant_id,account_id,request_json,fingerprint,bundle_json,artifact_json,state,created_at,expires_at) VALUES(?,'test-grant','candidate-owner','{}',?,?,?,'ready',?,?)", id, strings.Repeat("a", 64), string(raw(bundle)), string(artifactJSON), database.Now(), time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05.000Z"))
	if e != nil {
		t.Fatal(e)
	}
	revoked := false
	s.CandidatePreviewCheck = func(ctx context.Context, candidateID string) error {
		if revoked {
			return apierr.New(403, "AGENT_REVOKED", "授权已撤销")
		}
		row, e := s.DB.One(ctx, "SELECT state,expires_at FROM agent_candidates WHERE id=?", candidateID)
		if e != nil {
			return e
		}
		if row == nil || row.String("expires_at") <= database.Now() {
			return apierr.New(401, "PREVIEW_ACCESS_EXPIRED", "候选已过期")
		}
		return nil
	}
	actor := &security.Principal{AccountID: "candidate-owner", TokenHash: "synthetic-browser-session"}
	return s, security.WithPrincipal(ctx, actor), id, &revoked
}
func TestCandidatePrivatePreviewUsesExactArtifactAndCannotPublish(t *testing.T) {
	s, ctx, id, _ := candidatePreviewFixture(t)
	s.Build = func(context.Context, Object, string) (*build.Artifact, error) {
		t.Fatal("candidate preview must never build")
		return nil, nil
	}
	checks := 0
	access, e := s.CandidatePreviewAccess(ctx, id, "http://admin.localhost:3000", func(context.Context) error { checks++; return nil })
	if e != nil {
		t.Fatal(e)
	}
	if checks != 2 {
		t.Fatal("browser permission not rechecked at commit")
	}
	u, e := url.Parse(access["url"].(string))
	if e != nil {
		t.Fatal(e)
	}
	origin := u.Scheme + "://" + u.Host
	if !strings.Contains(origin, "candidate-"+id+".preview.localhost") || strings.Contains(origin, "admin.localhost") {
		t.Fatal("preview origin not isolated")
	}
	preview, _ := s.DB.One(ctx, "SELECT * FROM theme_previews WHERE id=?", candidatePreviewPrefix+id)
	candidate, _ := s.DB.One(ctx, "SELECT bundle_json FROM agent_candidates WHERE id=?", id)
	if preview.String("bundle") != candidate.String("bundle_json") || preview.String("artifact_dir") != filepath.Join(s.DataDir, "releases", id) || preview.String("state") != "ready" {
		t.Fatal("preview changed candidate")
	}
	for _, table := range []string{"releases", "jobs", "deployments"} {
		row, _ := s.DB.One(ctx, "SELECT count(*) n FROM "+table)
		if row.Int("n") != 0 {
			t.Fatalf("preview inserted %s", table)
		}
	}
	if _, e = s.PreviewAccess(ctx, candidatePreviewPrefix+id, ""); e == nil {
		t.Fatal("generic access bypass accepted")
	}
	if _, e = s.PublishPreview(ctx, candidatePreviewPrefix+id, []string{"test"}); e == nil {
		t.Fatal("generic theme publication bypass accepted")
	}
	ticket := u.Query().Get("ticket")
	if _, _, e = s.ExchangePreviewTicket(ctx, ticket, s.PreviewOrigin("other", "")); e == nil {
		t.Fatal("cross-origin ticket accepted")
	}
	session, _, e := s.ExchangePreviewTicket(ctx, ticket, origin)
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.ExchangePreviewTicket(ctx, ticket, origin); e == nil {
		t.Fatal("ticket replay accepted")
	}
	request := httptest.NewRequest("GET", origin+"/", nil)
	request.AddCookie(&http.Cookie{Name: "sedge_preview", Value: session})
	response := httptest.NewRecorder()
	s.PreviewHandler().ServeHTTP(response, request)
	if response.Code != 200 || response.Body.String() != "<h1>Frozen candidate</h1>" {
		t.Fatalf("preview %d %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || !strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("isolation headers missing")
	}
	for _, path := range []string{"/api/admin/", "/../manifest.json", "/%2e%2e/index.html"} {
		request := httptest.NewRequest("GET", origin+path, nil)
		request.AddCookie(&http.Cookie{Name: "sedge_preview", Value: session})
		response := httptest.NewRecorder()
		s.PreviewHandler().ServeHTTP(response, request)
		if response.Code == 200 {
			t.Fatalf("unsafe preview path accepted %s", path)
		}
	}
}
func TestCandidatePreviewRevocationExpiryAndBrowserBoundary(t *testing.T) {
	s, ctx, id, revoked := candidatePreviewFixture(t)
	allow := func(context.Context) error { return nil }
	machine := &security.Principal{AccountID: "candidate-owner", AgentGrantID: "test-grant", TokenHash: "not-browser"}
	if _, e := s.CandidatePreviewAccess(security.WithPrincipal(ctx, machine), id, "", allow); e == nil {
		t.Fatal("machine issued browser ticket")
	}
	other := &security.Principal{AccountID: "other", TokenHash: "synthetic-other"}
	if _, e := s.CandidatePreviewAccess(security.WithPrincipal(ctx, other), id, "", allow); e == nil {
		t.Fatal("other account issued ticket")
	}
	if _, e := s.CandidatePreviewAccess(ctx, id, s.PreviewOrigin(candidatePreviewPrefix+id, ""), allow); e == nil {
		t.Fatal("admin-origin preview accepted")
	}
	access, e := s.CandidatePreviewAccess(ctx, id, "", allow)
	if e != nil {
		t.Fatal(e)
	}
	u, _ := url.Parse(access["url"].(string))
	origin := u.Scheme + "://" + u.Host
	session, _, e := s.ExchangePreviewTicket(ctx, u.Query().Get("ticket"), origin)
	if e != nil {
		t.Fatal(e)
	}
	*revoked = true
	if _, directory, e := s.AuthenticatedPreview(ctx, session, origin); e == nil && directory != "" {
		t.Fatal("revoked grant kept preview access")
	}
	if _, e = s.CandidatePreviewAccess(ctx, id, "", allow); e == nil {
		t.Fatal("revoked grant issued ticket")
	}
	*revoked = false
	if _, e = s.DB.Exec(ctx, "UPDATE agent_candidates SET expires_at=? WHERE id=?", time.Now().UTC().Add(-time.Minute).Format("2006-01-02T15:04:05.000Z"), id); e != nil {
		t.Fatal(e)
	}
	if _, directory, e := s.AuthenticatedPreview(ctx, session, origin); e == nil && directory != "" {
		t.Fatal("expired candidate kept preview access")
	}
}
func TestCandidatePreviewRefusesAlteredArtifact(t *testing.T) {
	s, ctx, id, _ := candidatePreviewFixture(t)
	if e := os.WriteFile(filepath.Join(s.DataDir, "releases", id, "index.html"), []byte("changed"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := s.CandidatePreviewAccess(ctx, id, "", func(context.Context) error { return nil }); e == nil {
		t.Fatal("altered artifact issued preview ticket")
	}
	row, _ := s.DB.One(ctx, "SELECT count(*) n FROM theme_preview_tickets")
	if row.Int("n") != 0 {
		t.Fatal("ticket persisted for invalid artifact")
	}
}

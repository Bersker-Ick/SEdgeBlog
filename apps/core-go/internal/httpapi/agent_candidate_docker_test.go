package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

const candidateSmokeImage = "sha256:1f0e9fbad825d878e72694d6698ce68db342dbf035d0e07fb4334cca28e0d2bc"

// TestAgentCandidateDockerHTTPApprovalAndPrivatePreview uses real render/build
// containers and the production HTTP routes. It never starts the release worker.
func TestAgentCandidateDockerHTTPApprovalAndPrivatePreview(t *testing.T) {
	if os.Getenv("SEDGE_AGENT_CANDIDATE_DOCKER_TEST") != "1" {
		t.Skip("set SEDGE_AGENT_CANDIDATE_DOCKER_TEST=1 with the pinned executor image available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	output, e := exec.CommandContext(ctx, "docker", "image", "inspect", candidateSmokeImage, "--format={{.Id}}").Output()
	if e != nil || strings.TrimSpace(string(output)) != candidateSmokeImage {
		t.Fatal("pinned installation executor unavailable")
	}
	descriptor, e := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL", "--memory", "384m", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=33554432,mode=1777", candidateSmokeImage, "--describe").Output()
	if e != nil {
		t.Fatal("executor descriptor failed", e)
	}
	var runtime struct {
		RuntimeDigest string `json:"runtimeDigest"`
	}
	if json.Unmarshal(descriptor, &runtime) != nil || len(runtime.RuntimeDigest) != 64 {
		t.Fatal("invalid runtime descriptor")
	}
	root := os.Getenv("SEDGE_AGENT_CANDIDATE_ROOT")
	if root == "" {
		root = t.TempDir()
	} else {
		root, e = filepath.Abs(root)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.MkdirAll(root, 0700); e != nil {
			t.Fatal(e)
		}
		root, e = os.MkdirTemp(root, "run-")
		if e != nil {
			t.Fatal(e)
		}
	}
	t.Log("isolated evidence directory", root)
	db, e := database.Open(filepath.Join(root, "site.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	passwordHash, e := cryptox.HashPassword(agentHTTPPassword)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "INSERT INTO admins VALUES('owner',?)", passwordHash); e != nil {
		t.Fatal(e)
	}
	res, e := resources.Resolve([]byte("profile: compact\n"), nil, false)
	if e != nil {
		t.Fatal(e)
	}
	secretBytes := make([]byte, 32)
	if _, e = rand.Read(secretBytes); e != nil {
		t.Fatal(e)
	}
	secret := base64.RawURLEncoding.EncodeToString(secretBytes)
	instance := "candidate-smoke-" + database.MustID()
	templates := map[string]runner.Template{}
	for _, kind := range []string{"build", "render"} {
		templates[kind] = runner.Template{Image: candidateSmokeImage, ExecutorDigest: runtime.RuntimeDigest}
	}
	controller, e := runner.Open(runner.Config{Root: filepath.Join(root, "controller"), Resources: res, Templates: templates, Tokens: map[string]string{instance: secret}}, runner.DockerCLI{})
	if e != nil {
		t.Fatal(e)
	}
	defer controller.Close()
	runnerHTTP := httptest.NewServer(controller.Handler())
	defer runnerHTTP.Close()
	client, e := executor.New(executor.Options{URL: runnerHTTP.URL, InstanceID: instance, Token: secret})
	if e != nil {
		t.Fatal(e)
	}
	manager := &executor.Manager{DB: db, Root: filepath.Join(root, "executions"), Bindings: map[string]executor.TemplateBinding{}}
	for _, kind := range []string{"build", "render"} {
		limits := res.Executors[kind]
		manager.Bindings[kind] = executor.TemplateBinding{Client: client, ExecutorDigest: runtime.RuntimeDigest, ResourceRevision: res.Revision(), MaxInputBytes: int64(limits.MaxInputBytes), MaxOutputBytes: int64(limits.MaxOutputBytes)}
	}
	if e = manager.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	loop, stop := context.WithCancel(ctx)
	runnerDone := make(chan error, 1)
	go func() { runnerDone <- controller.Run(loop) }()
	defer func() {
		stop()
		if e := <-runnerDone; e != nil {
			t.Error(e)
		}
	}()
	key := bytes.Repeat([]byte{83}, 32)
	target := providers.Target{ID: "candidate-local-only", Provider: "cloudflare-pages", ProjectName: "synthetic-do-not-upload", Environment: "preview", AccountID: "synthetic-no-account", TokenEnv: "SEDGE_CANDIDATE_SMOKE_NO_TOKEN"}
	if os.Getenv(target.TokenEnv) != "" {
		t.Fatal("smoke target must not have cloud credentials")
	}
	opts := Options{RequestTimeout: 5 * time.Minute, DataDir: root, Executors: manager, BuiltinThemeRoot: filepath.Join("../../../..", "themes"), ThemeRuntimeDigest: runtime.RuntimeDigest, PreviewOrigin: "http://{id}.preview.localhost:4372", AllowedOrigins: []string{agentHTTPOrigin}, ProviderTargets: []providers.Target{target}, Targets: []string{target.ID}, Security: security.Options{Origins: []string{agentHTTPOrigin}, RPID: "localhost", AgentIssuer: agentHTTPOrigin, AgentResource: agentHTTPOrigin + "/api/agent/v1", Keyring: func(context.Context) (security.Keyring, error) {
		return security.Keyring{Active: "synthetic", Keys: map[string][]byte{"synthetic": key}}, nil
	}}}
	app, e := New(db, opts)
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	f := &agentHTTPFixture{t: t, app: app, server: srv, browser: &http.Client{Jar: jar, Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	login := f.mustRequest(f.browser, "POST", "/api/auth/login", map[string]any{"username": "owner", "password": agentHTTPPassword}, "", nil, 200)
	f.csrf = login.data["csrfToken"].(string)
	setting, e := db.One(ctx, "SELECT instance_id FROM ops_settings WHERE id=1")
	if e != nil {
		t.Fatal(e)
	}
	f.instance = setting.String("instance_id")
	grant := f.mustRequest(f.browser, "POST", "/api/admin/agent-grants", map[string]any{"name": "Isolated Docker candidate smoke", "operations": []string{"context.get", "capabilities.list", "content.save", "content.get", "reviews.submit", "release.prepare", "release.get", "release.deploy.plan", "plans.get", "plans.execute", "operations.get"}, "contentScope": "all", "contentIds": []string{}, "targetIds": []string{target.ID}, "storagePolicyIds": []string{}, "maxUploadBytes": 0, "maxBatchItems": 20, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}, "", nil, 201)
	f.token = grant.data["token"].(string)
	f.grantID = grant.data["grant"].(map[string]any)["id"].(string)
	input := f.saveInput(database.MustID(), "/candidate-smoke")
	input["content"].(map[string]any)["title"] = "AI Candidate Docker Acceptance"
	input["content"].(map[string]any)["body"] = "# Frozen publication candidate\n\nThis content is created only in an isolated smoke database.\n\nThe prepared artifact must remain unchanged through approval."
	saved := f.invoke("content.save", input, 200)
	f.mustRequest(f.browser, "POST", "/api/admin/accounts", map[string]any{"username": "candidate-editor", "password": agentHTTPPassword, "currentPassword": agentHTTPPassword, "role": "editor"}, "", nil, 201)
	editorJar, _ := cookiejar.New(nil)
	editor := &agentHTTPFixture{t: t, app: app, server: srv, browser: &http.Client{Jar: editorJar, Timeout: time.Minute}}
	editorLogin := editor.mustRequest(editor.browser, "POST", "/api/auth/login", map[string]any{"username": "candidate-editor", "password": agentHTTPPassword}, "", nil, 200)
	editor.csrf = editorLogin.data["csrfToken"].(string)
	review := f.invoke("reviews.submit", map[string]any{"operationId": database.MustID(), "id": saved.data["id"], "revision": saved.data["revision"]}, 200)
	editor.mustRequest(editor.browser, "POST", "/api/admin/reviews/"+review.data["id"].(string)+"/decision", map[string]any{"operationId": database.MustID(), "baseVersion": review.data["version"], "decision": "approved", "note": "Reviewed isolated acceptance content"}, "", nil, 200)

	prepare := func() agentHTTPResult {
		t.Helper()
		return f.invoke("release.prepare", map[string]any{"operationId": database.MustID(), "selections": []map[string]any{{"id": saved.data["id"], "revision": saved.data["revision"]}}, "targets": []string{target.ID}, "reason": "Isolated local candidate smoke; no provider upload"}, 200)
	}
	first := prepare()
	if first.data["state"] != "ready" {
		t.Fatal("first candidate not ready")
	}
	firstID := first.data["id"].(string)
	row, e := db.One(ctx, "SELECT artifact_json,bundle_json FROM agent_candidates WHERE id=?", firstID)
	if e != nil {
		t.Fatal(e)
	}
	var artifact build.Artifact
	if e = json.Unmarshal([]byte(row.String("artifact_json")), &artifact); e != nil {
		t.Fatal(e)
	}
	checked, e := build.VerifyArtifact(artifact.Directory, firstID)
	if e != nil {
		t.Fatal(e)
	}
	if len(checked.Manifest.Files) < 20 {
		t.Fatal("Astro output incomplete")
	}
	actualHTML, e := os.ReadFile(filepath.Join(artifact.Directory, "candidate-smoke", "index.html"))
	if e != nil || !bytes.Contains(actualHTML, []byte("AI Candidate Docker Acceptance")) {
		t.Fatal("actual article HTML missing", e)
	}
	second := prepare()
	plan2 := f.invoke("release.deploy.plan", map[string]any{"operationId": database.MustID(), "id": second.data["id"]}, 200)
	count := func(table, where string) int64 {
		t.Helper()
		r, e := db.One(ctx, "SELECT count(*) n FROM "+table+" "+where)
		if e != nil {
			t.Fatal(e)
		}
		return r.Int("n")
	}
	beforeDeployments := count("deployments", "")
	if beforeDeployments != 0 || count("releases", "") != 0 || count("jobs", "") != 0 {
		t.Fatal("candidate preparation created deployable work")
	}
	f.mustRequest(f.server.Client(), "POST", "/api/admin/agent-candidates/"+firstID+"/preview-access", map[string]any{}, f.token, nil, 401)
	access := f.mustRequest(f.browser, "POST", "/api/admin/agent-candidates/"+firstID+"/preview-access", map[string]any{}, "", nil, 200)
	entry, e := url.Parse(access.data["url"].(string))
	if e != nil {
		t.Fatal(e)
	}
	// Send requests over actual TCP while preserving the isolated preview Host.
	previewRequest := func(path string, cookie *http.Cookie) (*http.Response, []byte) {
		t.Helper()
		req, e := http.NewRequest("GET", srv.URL+path, nil)
		if e != nil {
			t.Fatal(e)
		}
		req.Host = entry.Host
		if cookie != nil {
			req.AddCookie(cookie)
		}
		previewClient := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		response, e := previewClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		data, e := io.ReadAll(response.Body)
		response.Body.Close()
		if e != nil {
			t.Fatal(e)
		}
		return response, data
	}
	entered, _ := previewRequest(entry.RequestURI(), nil)
	if entered.StatusCode != 303 {
		t.Fatal("private entry failed", entered.StatusCode)
	}
	var previewCookie *http.Cookie
	for _, cookie := range entered.Cookies() {
		if cookie.Name == "sedge_preview" {
			previewCookie = cookie
		}
	}
	if previewCookie == nil {
		t.Fatal("private preview session cookie missing")
	}
	read, html := previewRequest("/candidate-smoke/", previewCookie)
	if read.StatusCode != 200 || !bytes.Equal(html, actualHTML) {
		t.Fatal("private preview did not serve original article bytes", read.StatusCode)
	}
	if !strings.Contains(read.Header.Get("Cache-Control"), "no-store") || !strings.Contains(read.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("preview isolation headers missing")
	}
	plan1 := f.invoke("release.deploy.plan", map[string]any{"operationId": database.MustID(), "id": firstID}, 200)
	execute := map[string]any{"operationId": database.MustID(), "planId": plan1.data["id"], "digest": plan1.data["digest"]}
	f.invoke("plans.execute", execute, 409)
	if count("deployments", "") != 0 {
		t.Fatal("unapproved plan queued deployment")
	}
	f.mustRequest(f.browser, "POST", "/api/admin/agent-plans/"+plan1.data["id"].(string)+"/approve", map[string]any{"digest": plan1.data["digest"]}, "", nil, 200)
	beforeBuilds := count("go_artifact_builds", "")
	// A rejected operation ID is retained; retry approved execution with a new
	// operation ID while the candidate and plan stay fixed.
	execute["operationId"] = database.MustID()
	deployed := f.invoke("plans.execute", execute, 200)
	if deployed.data["state"] != "deployed" {
		t.Fatal("approved candidate did not queue")
	}
	release, e := db.One(ctx, "SELECT state,artifact_dir,generation FROM releases WHERE id=?", firstID)
	if e != nil {
		t.Fatal(e)
	}
	if release.String("state") != "built" || release.String("artifact_dir") != artifact.Directory || count("deployments", "WHERE state='queued'") != 1 {
		t.Fatal("original artifact was not queued")
	}
	after, e := build.VerifyArtifact(artifact.Directory, firstID)
	if e != nil || after.Manifest.SHA256 != checked.Manifest.SHA256 {
		t.Fatal("approval changed artifact", e)
	}
	f.invoke("plans.execute", execute, 200)
	execute["operationId"] = database.MustID()
	f.invoke("plans.execute", execute, 200)
	if count("go_artifact_builds", "") != beforeBuilds || count("deployments", "") != 1 || count("releases", "") != 1 {
		t.Fatal("plan replay rebuilt or duplicated deployment")
	}
	stale := f.mustRequest(f.browser, "POST", "/api/admin/agent-plans/"+plan2.data["id"].(string)+"/approve", map[string]any{"digest": plan2.data["digest"]}, "", nil, 409)
	if stale.body["error"].(map[string]any)["code"] != "PLAN_STALE" {
		t.Fatal("new generation did not invalidate old candidate plan", stale.body["error"])
	}
	// The App release worker was never run: provider writes must still be zero.
	if count("deployments", "WHERE state IN ('uploading','unknown','verifying','succeeded')") != 0 || count("go_upload_tasks", "") != 0 {
		t.Fatal("smoke performed a provider submission")
	}
	f.mustRequest(f.browser, "DELETE", "/api/admin/agent-grants/"+f.grantID, nil, "", nil, 200)
	revoked, _ := previewRequest("/candidate-smoke/", previewCookie)
	if revoked.StatusCode == 200 {
		t.Fatal("revoked grant retained preview")
	}
	tasks, e := db.Query(ctx, "SELECT kind,state,count(*) count FROM go_executor_tasks GROUP BY kind,state ORDER BY kind,state")
	if e != nil {
		t.Fatal(e)
	}
	evidence := map[string]any{"verifiedAt": database.Now(), "image": candidateSmokeImage, "runtimeDigest": runtime.RuntimeDigest, "resourceRevision": res.Revision(), "candidateId": firstID, "secondCandidateId": second.data["id"], "artifactSha256": checked.Manifest.SHA256, "bundleSha256": checked.Manifest.BundleSHA256, "artifactFiles": len(checked.Manifest.Files), "previewHTMLBytes": len(html), "previewServedOriginalBytes": true, "deploymentsBeforeApproval": beforeDeployments, "deploymentsQueuedAfterApproval": int64(1), "artifactBuildsBeforeReplay": beforeBuilds, "artifactBuildsAfterReplay": count("go_artifact_builds", ""), "newGenerationRejected": true, "revokedPreviewStatus": revoked.StatusCode, "providerSubmissions": int64(0), "executorTasks": tasks, "scope": "isolated local build, private preview and deployment queue; no cloud upload or public availability claim"}
	raw, _ := json.MarshalIndent(evidence, "", "  ")
	if e = os.WriteFile(filepath.Join(root, "evidence.json"), append(raw, '\n'), 0600); e != nil {
		t.Fatal(e)
	}
	t.Logf("real Docker render/build: %d files, artifact %s; unapproved deployments=0; approved queued=1; replay build count=%d; provider submissions=0", len(checked.Manifest.Files), checked.Manifest.SHA256, beforeBuilds)
}

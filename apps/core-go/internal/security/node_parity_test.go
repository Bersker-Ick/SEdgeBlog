package security

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Runs both implementations on real loopback listeners and distinct synthetic
// databases. No environment secrets, production accounts or existing data enter
// the Node baseline process.
func TestNodeHTTPLoginSessionParity(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable; Go HTTP tests and crypto golden vectors still run")
	}
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "node_modules", "tsx", "package.json")); err != nil {
		t.Skip("Node development dependencies unavailable")
	}
	script := `import {serve} from '@hono/node-server';import {openDb} from './apps/server/src/db.ts';import {createApp} from './apps/server/src/app.ts';import {passwordHash} from './apps/server/src/auth.ts';const db=openDb(process.env.MIGRATION_SECURITY_DB);db.prepare('INSERT INTO admins VALUES(?,?)').run('owner',await passwordHash('synthetic-owner-password'));const app=createApp(db);const server=serve({fetch:app.fetch,hostname:'127.0.0.1',port:0},info=>process.stdout.write('http://127.0.0.1:'+info.port+'\n'));process.on('SIGTERM',()=>server.close(()=>{db.close();process.exit(0)}));`
	cmd := exec.Command(node, "--import", "tsx", "--input-type=module", "-e", script)
	cmd.Dir = repo
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "NODE_ENV=test", "SEDGE_AUTH_ORIGINS=" + authOrigin, "SEDGE_AUTH_RP_ID=localhost", "ALLOWED_ORIGINS=" + authOrigin, "MIGRATION_SECURITY_DB=" + filepath.Join(t.TempDir(), "node.sqlite")}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ready := make(chan string, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		line, _ := reader.ReadString('\n')
		ready <- strings.TrimSpace(line)
	}()
	var nodeURL string
	select {
	case nodeURL = <-ready:
	case <-time.After(15 * time.Second):
		t.Fatal("Node baseline startup timed out")
	}
	if !strings.HasPrefix(nodeURL, "http://127.0.0.1:") {
		t.Fatal("Node baseline did not start")
	}
	goFixture := newFixture(t, nil, nil)
	type flowResult struct {
		status      int
		body        map[string]any
		contentType string
		cookies     []string
	}
	run := func(baseURL string) []flowResult {
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
		out := []flowResult{}
		csrf := ""
		for _, step := range []struct{ method, path, body, csrf string }{
			{"GET", "/api/admin/session", "", ""},
			{"POST", "/api/auth/login", `{"username":"owner","password":"incorrect"}`, ""},
			{"POST", "/api/auth/login", `{"username":"owner","password":"synthetic-owner-password"}`, ""},
			{"GET", "/api/admin/session", "", ""},
			{"POST", "/api/auth/logout", "", "wrong"},
			{"POST", "/api/auth/logout", "", "current"},
			{"GET", "/api/admin/session", "", ""},
		} {
			r, err := http.NewRequest(step.method, baseURL+step.path, strings.NewReader(step.body))
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Origin", authOrigin)
			r.Header.Set("Content-Type", "application/json")
			token := step.csrf
			if token == "current" {
				token = csrf
			}
			if token != "" {
				r.Header.Set("X-CSRF-Token", token)
			}
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			body := map[string]any{}
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				response.Body.Close()
				t.Fatal(err)
			}
			response.Body.Close()
			if data, ok := body["data"].(map[string]any); ok {
				if value, ok := data["csrfToken"].(string); ok {
					if len(value) != 43 {
						t.Fatal("token encoding mismatch")
					}
					csrf = value
					data["csrfToken"] = "<csrf>"
				}
				if _, ok := data["accountId"]; ok {
					data["accountId"] = "<account>"
				}
			}
			var cookies []string
			for _, cookie := range response.Cookies() {
				if cookie.Name == "sedge_session" && cookie.Value != "" {
					cookies = append(cookies, cookie.Name, cookie.Path, fmtBool(cookie.HttpOnly), fmtBool(cookie.Secure), strconv.Itoa(int(cookie.SameSite)))
				}
			}
			out = append(out, flowResult{status: response.StatusCode, body: body, contentType: response.Header.Get("Content-Type"), cookies: cookies})
		}
		return out
	}
	nodeResults, goResults := run(nodeURL), run(goFixture.server.URL)
	for i := range nodeResults {
		if !reflect.DeepEqual(nodeResults[i], goResults[i]) {
			t.Fatalf("Node/Go HTTP difference at step %d:\nNode %#v\nGo %#v", i, nodeResults[i], goResults[i])
		}
	}
}
func fmtBool(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

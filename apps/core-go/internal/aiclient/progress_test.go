package aiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestUpdateExecutePersistsCapabilityBeforeStopAndCLIResumes(t *testing.T) {
	planID, agentID, hostID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	capability := strings.Repeat("c", 64)
	stopped, granted := false, false
	config := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/update-progress/") {
			if r.Header.Get("Authorization") != "Bearer "+capability || r.Header.Get("Cookie") != "" {
				t.Error("gateway must receive only derived capability")
			}
			fmt.Fprintf(w, `{"operationId":%q,"phase":"succeeded","sequence":8}`, hostID)
			return
		}
		if r.Header.Get("Authorization") != "Bearer private-test-token" {
			t.Error("core credential missing")
		}
		if stopped {
			http.Error(w, "offline", 503)
			return
		}
		switch r.URL.Path {
		case "/api/agent/v1/context":
			fmt.Fprint(w, `{"data":{"instanceId":"isolated","apiVersion":"1"}}`)
		case "/api/agent/v1/capabilities":
			fmt.Fprint(w, `{"data":{"operations":[{"name":"plans.execute","toolName":"sedge_execute_plan","inputSchema":{"type":"object"}},{"name":"updates.apply.plan","toolName":"sedge_updates_apply_plan","inputSchema":{"type":"object"}}]}}`)
		case "/api/agent/v1/operations/plans.get":
			fmt.Fprintf(w, `{"data":{"id":%q,"operation":"updates.apply.plan","state":"approved","digest":%q,"expiresAt":%q}}`, planID, strings.Repeat("a", 64), time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/api/agent/v1/operations/updates.status":
			fmt.Fprint(w, `{"data":{"managed":true,"enabled":true,"current":{"instanceId":"managed-host-installation"}}}`)
		case "/api/agent/v1/update-progress-grants":
			var input map[string]string
			_ = json.NewDecoder(r.Body).Decode(&input)
			if len(input) != 1 || input["agentPlanId"] != planID {
				t.Error("unexpected grant input")
			}
			granted = true
			fmt.Fprintf(w, `{"data":{"capability":%q,"operationId":%q,"instanceId":"managed-host-installation","expiresAt":%q}}`, capability, hostID, time.Now().Add(50*time.Minute).UTC().Format(time.RFC3339))
		case "/api/agent/v1/operations/plans.execute":
			if !granted {
				t.Error("apply before grant")
			}
			path := filepath.Join(filepath.Dir(config), "update-progress", hostID+".json")
			raw, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(raw, []byte(capability)) {
				t.Error("progress was not persisted before apply")
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Error("progress file is not private")
			}
			stopped = true
			http.Error(w, "core stopping", 503)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	config = configFor(t, server.URL, "isolated")
	var output, stderr bytes.Buffer
	input := fmt.Sprintf(`{"operationId":%q,"planId":%q,"digest":%q}`, agentID, planID, strings.Repeat("a", 64))
	if err := Run(context.Background(), []string{"ai", "call", "plans.execute", "--config", config, "--profile", "test"}, strings.NewReader(input), &output, &stderr); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String()+stderr.String(), capability) || strings.Contains(output.String()+stderr.String(), "private-test-token") {
		t.Fatal("credential escaped CLI")
	}
	if !strings.Contains(output.String(), `"state":"unknown"`) || !strings.Contains(output.String(), hostID) {
		t.Fatalf("missing unknown state/handle: %s", output.String())
	}
	output.Reset()
	if err := Run(context.Background(), []string{"ai", "update-progress", "--config", config, "--profile", "test", "--update-progress", hostID}, strings.NewReader(""), &output, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "succeeded") {
		t.Fatal(output.String())
	}
	c, err := Load(config, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = c.SelectProgress(hostID); err != nil {
		t.Fatal(err)
	}
	if p := c.progressRecord(); p.InstanceID != "isolated" || p.HostInstanceID != "managed-host-installation" {
		t.Fatal("machine and managed installation identities were conflated")
	}
	tools, err := c.Tools(context.Background())
	if err != nil || len(tools) != 1 || tools[0].Name != progressTool || !tools[0].ReadOnly {
		t.Fatalf("offline tools: %#v %v", tools, err)
	}
	raw, err := c.Call(context.Background(), progressTool, json.RawMessage(fmt.Sprintf(`{"operationId":%q}`, hostID)))
	if err != nil || !bytes.Contains(raw.(json.RawMessage), []byte("succeeded")) {
		t.Fatal(err)
	}
	if _, err = c.Call(context.Background(), progressTool, json.RawMessage(fmt.Sprintf(`{"operationId":%q}`, uuid.NewString()))); err == nil {
		t.Fatal("cross-operation progress allowed")
	}
}

func TestProgressRequiresMatchingManagedInstallation(t *testing.T) {
	for _, tc := range []struct {
		name, statusID, grantID string
		managed, enabled        bool
		wantGrants              int
	}{
		{"missing identity", "", "host", true, true, 0},
		{"unmanaged", "host", "host", false, true, 0},
		{"disabled", "host", "host", true, false, 0},
		{"foreign installation", "host", "another-host", true, true, 1},
		{"machine identity is not host identity", "host", "isolated", true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planID, operationID := uuid.NewString(), uuid.NewString()
			grants := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/agent/v1/operations/plans.get":
					fmt.Fprintf(w, `{"data":{"id":%q,"operation":"updates.apply.plan","state":"approved","digest":"digest","expiresAt":%q}}`, planID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
				case "/api/agent/v1/operations/updates.status":
					fmt.Fprintf(w, `{"data":{"managed":%t,"enabled":%t,"current":{"instanceId":%q}}}`, tc.managed, tc.enabled, tc.statusID)
				case "/api/agent/v1/update-progress-grants":
					grants++
					fmt.Fprintf(w, `{"data":{"capability":%q,"operationId":%q,"instanceId":%q,"expiresAt":%q}}`, strings.Repeat("x", 64), uuid.NewString(), tc.grantID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
				default:
					t.Error("unexpected request")
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			c, err := Load(configFor(t, server.URL, "isolated"), "test")
			if err != nil {
				t.Fatal(err)
			}
			input, _ := json.Marshal(map[string]string{"planId": planID, "operationId": operationID, "digest": "digest"})
			if _, err = c.prepareProgress(context.Background(), input); err == nil {
				t.Fatal("invalid managed identity accepted")
			}
			if grants != tc.wantGrants || c.progressRecord() != nil {
				t.Fatal("invalid identity reserved or persisted unexpected progress")
			}
		})
	}
}

func TestProgressRejectsExpiredForeignPublicAndSymlinkFiles(t *testing.T) {
	c, err := Load(configFor(t, "http://127.0.0.1:1", "isolated"), "test")
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	p := &progressRecord{Origin: c.base, InstanceID: c.instanceID, HostOperationID: id, Capability: strings.Repeat("c", 64), ExpiresAt: time.Now().Add(time.Minute)}
	if err = c.saveProgress(p); err != nil {
		t.Fatal(err)
	}
	path, _ := c.progressPath(id)
	for _, change := range []func(*progressRecord){func(v *progressRecord) { v.Origin = "https://other.example" }, func(v *progressRecord) { v.InstanceID = "another" }, func(v *progressRecord) { v.ExpiresAt = time.Now().Add(-time.Second) }} {
		v := *p
		change(&v)
		raw, _ := json.Marshal(v)
		_ = os.WriteFile(path, raw, 0600)
		if err = c.SelectProgress(id); err == nil {
			t.Fatal("invalid record accepted")
		}
	}
	raw, _ := json.Marshal(p)
	_ = os.WriteFile(path, raw, 0600)
	_ = os.Chmod(path, 0644)
	if err = c.SelectProgress(id); err == nil {
		t.Fatal("public file accepted")
	}
	_ = os.Chmod(path, 0600)
	_ = os.Rename(path, path+".original")
	_ = os.Symlink(path+".original", path)
	if err = c.SelectProgress(id); err == nil {
		t.Fatal("symlink accepted")
	}
	if err = c.SelectProgress("../token"); err == nil {
		t.Fatal("path traversal accepted")
	}
}

func TestProgressRejectsRedirectsAndCredentialEcho(t *testing.T) {
	contacted := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { contacted = true }))
	defer target.Close()
	id := uuid.NewString()
	secret := strings.Repeat("b", 64)
	echo := false
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if echo {
			fmt.Fprintf(w, `{"operationId":%q,"message":%q}`, id, secret)
		} else {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}
	}))
	defer origin.Close()
	c, err := Load(configFor(t, origin.URL, "isolated"), "test")
	if err != nil {
		t.Fatal(err)
	}
	c.setProgress(&progressRecord{Origin: c.base, InstanceID: c.instanceID, HostOperationID: id, Capability: secret, ExpiresAt: time.Now().Add(time.Hour)})
	if _, err = c.Progress(context.Background(), id); err == nil || contacted {
		t.Fatal("redirect followed")
	}
	echo = true
	if _, err = c.Progress(context.Background(), id); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("credential echo exposed")
	}
}

func TestUnapprovedUpdatePlanCannotAcquireProgressOrApply(t *testing.T) {
	writes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/v1/context":
			fmt.Fprint(w, `{"data":{"instanceId":"isolated","apiVersion":"1"}}`)
		case "/api/agent/v1/capabilities":
			fmt.Fprint(w, `{"data":{"operations":[{"name":"plans.execute","inputSchema":{"type":"object"}},{"name":"updates.apply.plan"}]}}`)
		case "/api/agent/v1/operations/plans.get":
			var input map[string]string
			_ = json.NewDecoder(r.Body).Decode(&input)
			fmt.Fprintf(w, `{"data":{"id":%q,"operation":"updates.apply.plan","state":"pending"}}`, input["id"])
		default:
			writes++
			_, _ = io.Copy(io.Discard, r.Body)
			http.Error(w, "unexpected", 500)
		}
	}))
	defer server.Close()
	c, err := Load(configFor(t, server.URL, "isolated"), "test")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"planId": uuid.NewString(), "operationId": uuid.NewString(), "digest": strings.Repeat("a", 64)})
	if _, err = c.Execute(context.Background(), "plans.execute", raw); err == nil || writes != 0 {
		t.Fatalf("unapproved write count %d error %v", writes, err)
	}
}

func TestActualStdioCLIReadsOnlySelectedProgressWhenCoreIsOffline(t *testing.T) {
	id := uuid.NewString()
	secret := strings.Repeat("d", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/update-progress/agent/operations/"+id {
			if r.Header.Get("Authorization") != "Bearer "+secret {
				t.Error("wrong gateway credential")
			}
			fmt.Fprintf(w, `{"operationId":%q,"phase":"migrating","sequence":4}`, id)
			return
		}
		http.Error(w, "core offline", 503)
	}))
	defer server.Close()
	config := configFor(t, server.URL, "isolated")
	c, err := Load(config, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = c.saveProgress(&progressRecord{Origin: c.base, InstanceID: c.instanceID, HostOperationID: id, Capability: secret, ExpiresAt: time.Now().Add(30 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sr, cw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer cw.Close()
	cr, sw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer cr.Close()
	defer sw.Close()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, []string{"mcp", "--stdio", "--config", config, "--profile", "test", "--update-progress", id}, sr, sw, io.Discard)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "update-progress-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: cr, Writer: cw}, nil)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil || len(listed.Tools) != 1 || listed.Tools[0].Name != progressTool {
		t.Fatalf("tools %#v %v", listed, err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: progressTool, Arguments: map[string]any{"operationId": id}})
	if err != nil || result.IsError {
		t.Fatalf("progress %#v %v", result, err)
	}
	rendered, _ := json.Marshal(result)
	if bytes.Contains(rendered, []byte(secret)) || !bytes.Contains(rendered, []byte("migrating")) {
		t.Fatal("incorrect or secret-bearing progress")
	}
	denied, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "sedge_execute_plan", Arguments: map[string]any{}})
	if err == nil && !denied.IsError {
		t.Fatal("offline write exposed")
	}
	_ = session.Close()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stdio did not stop")
	}
}

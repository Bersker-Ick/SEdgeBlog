package mcpadapter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type principalKey struct{}
type testBackend struct {
	mu      sync.Mutex
	revoked bool
	calls   int
}

func (b *testBackend) Tools(ctx context.Context) ([]Tool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.revoked || ctx.Value(principalKey{}) == "limited" {
		return []Tool{}, nil
	}
	return []Tool{{Name: "sedge_echo", Title: "Echo", ReadOnly: true, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}, "additionalProperties": false}}}, nil
}
func (b *testBackend) Call(_ context.Context, _ string, args json.RawMessage) (any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls++
	var v any
	err := json.Unmarshal(args, &v)
	return v, err
}
func TestHTTPProtocolAndPrincipalIsolation(t *testing.T) {
	b := &testBackend{}
	handler := NewHTTP(b)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, r.Header.Get("X-Test-Principal"))))
	}))
	defer server.Close()
	for _, version := range []string{"2025-11-25"} {
		body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": version, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "compat-test", "version": "1"}}}
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", server.URL, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || !bytes.Contains(data, []byte(version)) {
			t.Fatalf("%s: %d %s", version, res.StatusCode, data)
		}
	}
	for _, principal := range []string{"full", "limited", "full"} {
		req, _ := http.NewRequest("POST", server.URL, bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		req.Header.Set("X-Test-Principal", principal)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || bytes.Contains(data, []byte("sedge_echo")) != (principal == "full") {
			t.Fatalf("%s: %d %s", principal, res.StatusCode, data)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "integration", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if session.InitializeResult().ProtocolVersion != "2026-07-28" {
		t.Fatal("latest protocol was not negotiated")
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "sedge_echo", Arguments: map[string]any{"text": "hi"}})
	if err != nil || result.IsError || result.StructuredContent == nil {
		t.Fatalf("call: %#v %v", result, err)
	}
}
func TestStdioRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sr, cw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cr, sw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	b := &testBackend{}
	done := make(chan error, 1)
	go func() { done <- RunStdio(ctx, b, sr, sw) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: cr, Writer: cw}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "sedge_echo", Arguments: map[string]any{"text": "hello"}})
	if err != nil || result.IsError {
		t.Fatalf("call: %#v %v", result, err)
	}
	invalid, invalidErr := session.CallTool(ctx, &mcp.CallToolParams{Name: "sedge_echo", Arguments: map[string]any{"text": "hello", "approved": true}})
	if invalidErr != nil || !invalid.IsError {
		t.Fatalf("extra field accepted: %#v %v", invalid, invalidErr)
	}
	b.mu.Lock()
	b.revoked = true
	b.mu.Unlock()
	listed, e := session.ListTools(ctx, &mcp.ListToolsParams{})
	if e != nil || len(listed.Tools) != 0 {
		t.Fatalf("revoked list: %#v %v", listed, e)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "sedge_echo", Arguments: map[string]any{"text": "again"}})
	if err == nil && !result.IsError {
		t.Fatal("revoked grant still usable")
	}
	b.mu.Lock()
	calls := b.calls
	b.mu.Unlock()
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
	session.Close()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stdio did not stop")
	}
}

// Assert wire fields rather than decoding with the Go SDK: its string-typed
// cacheScope previously accepted an empty value rejected by other MCP clients.
func TestStdioCatalogCacheWireCompatibility(t *testing.T) {
	for _, version := range []string{"2025-06-18", "2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			sr, cw, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			cr, sw, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer sr.Close()
			defer cw.Close()
			defer cr.Close()
			defer sw.Close()
			_ = cr.SetReadDeadline(time.Now().Add(5 * time.Second))
			b := &testBackend{}
			done := make(chan error, 1)
			go func() { done <- RunStdio(ctx, b, sr, sw) }()
			encoder := json.NewEncoder(cw)
			reader := bufio.NewReader(cr)
			request := func(message map[string]any) map[string]any {
				t.Helper()
				if err := encoder.Encode(message); err != nil {
					t.Fatal(err)
				}
				line, err := reader.ReadBytes('\n')
				if err != nil {
					t.Fatal(err)
				}
				var reply map[string]any
				if err := json.Unmarshal(line, &reply); err != nil {
					t.Fatal(err)
				}
				if reply["error"] != nil {
					t.Fatalf("RPC failed: %s", line)
				}
				result, ok := reply["result"].(map[string]any)
				if !ok {
					t.Fatalf("missing result: %s", line)
				}
				return result
			}
			if version == "2026-07-28" {
				discovered := request(map[string]any{"jsonrpc": "2.0", "id": 0, "method": "server/discover", "params": map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": version, "io.modelcontextprotocol/clientCapabilities": map[string]any{}, "io.modelcontextprotocol/clientInfo": map[string]any{"name": "wire-compat", "version": "1"}}}})
				versions, _ := json.Marshal(discovered["supportedVersions"])
				if !bytes.Contains(versions, []byte(version)) {
					t.Fatalf("latest protocol unavailable: %#v", discovered)
				}
			} else {
				initialized := request(map[string]any{"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": map[string]any{"protocolVersion": version, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "wire-compat", "version": "1"}}})
				if initialized["protocolVersion"] != version {
					t.Fatalf("negotiated %#v", initialized)
				}
				if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
					t.Fatal(err)
				}
			}

			for _, revoked := range []bool{false, true} {
				b.mu.Lock()
				b.revoked = revoked
				b.mu.Unlock()
				// Exercise encoded results without the SDK client accepting invalid enum strings.
				listed := request(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": version, "io.modelcontextprotocol/clientCapabilities": map[string]any{}, "io.modelcontextprotocol/clientInfo": map[string]any{"name": "wire-compat", "version": "1"}}}})
				if listed["cacheScope"] != "private" || listed["ttlMs"] != float64(0) {
					t.Fatalf("invalid authorized catalog cache metadata: %#v", listed)
				}
				toolList, ok := listed["tools"].([]any)
				if !ok || (revoked && len(toolList) != 0) || (!revoked && len(toolList) != 1) {
					t.Fatalf("catalog did not recheck authorization: %#v", listed)
				}
			}
			cancel()
			cw.Close()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("stdio did not stop")
			}
		})
	}
}

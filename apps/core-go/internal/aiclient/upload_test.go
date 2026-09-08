package aiclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadResumesBytesWithoutExposingPath(t *testing.T) {
	data := bytes.Repeat([]byte("a"), (5<<20)+37)
	whole := sha256.Sum256(data)
	first := sha256.Sum256(data[:5<<20])
	dir := t.TempDir()
	localPath := filepath.Join(dir, "picture.bin")
	if err := os.WriteFile(localPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	received := []map[string]any{{"part": 0, "sha256": hex.EncodeToString(first[:]), "size": 5 << 20}}
	parts := 0
	completed := false
	started := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/agent/v1/context":
			fmt.Fprint(w, `{"data":{"instanceId":"isolated","apiVersion":"1"}}`)
		case "/api/agent/v1/uploads":
			started++
			raw, _ := io.ReadAll(r.Body)
			if bytes.Contains(raw, []byte(dir)) {
				t.Error("local path leaked")
			}
			var metadata map[string]any
			if json.Unmarshal(raw, &metadata) != nil || metadata["name"] != "picture.bin" {
				t.Error("bad filename")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "session-one", "state": "receiving", "size": len(data), "sha256": hex.EncodeToString(whole[:]), "partBytes": 5 << 20, "receivedParts": received}})
		case "/api/agent/v1/uploads/session-one":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "session-one", "state": "receiving", "size": len(data), "sha256": hex.EncodeToString(whole[:]), "partBytes": 5 << 20, "receivedParts": received}})
		case "/api/agent/v1/uploads/session-one/parts/1":
			parts++
			raw, _ := io.ReadAll(r.Body)
			hash := sha256.Sum256(raw)
			if !bytes.Equal(raw, data[5<<20:]) || r.Header.Get("X-Part-SHA256") != hex.EncodeToString(hash[:]) || r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("bad part")
			}
			fmt.Fprint(w, `{"data":{"received":true}}`)
		case "/api/agent/v1/uploads/session-one/complete":
			completed = true
			fmt.Fprint(w, `{"data":{"id":"session-one","state":"processing","jobId":"job-one"}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := Load(configFor(t, server.URL, "isolated"), "test")
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.Upload(context.Background(), localPath, "operation-fixed", "local", "session-one", "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if started != 0 || parts != 1 || !completed || !strings.Contains(string(result), "processing") {
		t.Fatalf("resume starts=%d parts=%d completed=%v result=%s", started, parts, completed, result)
	}
	_, err = client.Upload(context.Background(), localPath, "operation-new", "local", "", "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if started != 1 {
		t.Fatal("upload did not create metadata")
	}
}

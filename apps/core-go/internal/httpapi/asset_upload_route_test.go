package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

// Exercise the production router over TCP. Inspection execution is deliberately
// left queued here; native Docker inspection has separate integration coverage.
func TestAssetNestedRoutesReceiveResumeCompleteAndRescan(t *testing.T) {
	initial, token, csrf := themeHTTPFixture(t)
	options := initial.options
	options.AllowedOrigins = []string{"http://localhost"}
	options.Assets.Available = func(string) bool { return true }
	app, err := New(initial.DB, options)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	call := func(method, path string, input any, raw []byte, authenticated bool, expected int) map[string]any {
		t.Helper()
		var body io.Reader
		if input != nil {
			encoded, e := json.Marshal(input)
			if e != nil {
				t.Fatal(e)
			}
			body = bytes.NewReader(encoded)
		}
		if raw != nil {
			body = bytes.NewReader(raw)
		}
		r, _ := http.NewRequest(method, server.URL+path, body)
		r.Host = "localhost"
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("Content-Type", "application/json")
		if raw != nil {
			r.Header.Set("Content-Type", "application/octet-stream")
			r.Header.Set("X-Part-SHA256", cryptox.SHA256(string(raw)))
		}
		if authenticated {
			r.AddCookie(&http.Cookie{Name: "sedge_session", Value: token})
			r.Header.Set("X-CSRF-Token", csrf)
		}
		response, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		data, e := io.ReadAll(response.Body)
		response.Body.Close()
		if e != nil {
			t.Fatal(e)
		}
		if response.StatusCode != expected {
			t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, data)
		}
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		if e := json.Unmarshal(data, &envelope); e != nil {
			t.Fatalf("non-JSON %s %s: %s", method, path, data)
		}
		return envelope.Data
	}
	policy := call("POST", "/api/admin/storage-policies", map[string]any{"operationId": database.MustID(), "name": "Local attachments", "driver": "local-bundle"}, nil, true, 201)
	id := database.MustID()
	data := []byte("%PDF-1.7\nSynthetic routing fixture\n%%EOF\n")
	input := map[string]any{"operationId": id, "name": "route.pdf", "mime": "application/pdf", "size": len(data), "sha256": cryptox.SHA256(string(data)), "storagePolicyId": policy["id"]}
	call("POST", "/api/admin/assets/uploads", input, nil, true, 201)
	partPath := "/api/admin/assets/uploads/" + id + "/parts/0"
	call("PUT", partPath, nil, data, false, 401)
	call("PUT", partPath, nil, data, true, 200)
	// A resumed operation must report the original received part and accept a
	// repeat of identical bytes without adding another part or source.
	receipt := call("GET", "/api/admin/assets/uploads/"+id, nil, nil, true, 200)
	if len(receipt["receivedParts"].([]any)) != 1 {
		t.Fatal(receipt)
	}
	call("POST", "/api/admin/assets/uploads", input, nil, true, 201)
	call("PUT", partPath, nil, data, true, 200)
	complete := call("POST", "/api/admin/assets/uploads/"+id+"/complete", nil, nil, true, 200)
	repeated := call("POST", "/api/admin/assets/uploads/"+id+"/complete", nil, nil, true, 200)
	if complete["sourceId"] != repeated["sourceId"] {
		t.Fatal("completion duplicated source")
	}
	sourceID := complete["sourceId"].(string)
	call("GET", "/api/admin/assets/jobs/"+complete["jobId"].(string), nil, nil, true, 200)
	detail := call("GET", "/api/admin/assets/"+sourceID, nil, nil, true, 200)
	scanPolicy := call("GET", "/api/admin/scan-policy", nil, nil, true, 200)
	enabled := call("PATCH", "/api/admin/scan-policy", map[string]any{"operationId": database.MustID(), "baseRevision": scanPolicy["revision"], "enabled": true}, nil, true, 200)
	rescan := call("POST", "/api/admin/assets/"+sourceID+"/rescan", map[string]any{"operationId": database.MustID(), "baseRevision": detail["revision"], "basePolicyRevision": enabled["revision"]}, nil, true, 202)
	call("GET", "/api/admin/asset-rescans/"+rescan["id"].(string), nil, nil, true, 200)
	call("GET", "/api/admin/media/"+sourceID+"/references", nil, nil, true, 404)
	call("GET", "/api/admin/assets/uploads/"+id+"/nonexistent", nil, nil, true, 403)
}

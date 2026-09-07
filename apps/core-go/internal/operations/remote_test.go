package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestOSSRemoteChecksPrivateOwnershipAndDownloadedHash(t *testing.T) {
	var mu sync.Mutex
	objects := map[string][]byte{}
	metadata := map[string]http.Header{}
	public := false
	corrupt := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/backups/")
		w.Header().Set("x-oss-request-id", "synthetic-request")
		if r.URL.Query().Has("acl") {
			if public {
				io.WriteString(w, "<AccessControlPolicy><AccessControlList><Grant>public-read</Grant></AccessControlList></AccessControlPolicy>")
			} else {
				io.WriteString(w, "<AccessControlPolicy><AccessControlList><Grant>private</Grant></AccessControlList></AccessControlPolicy>")
			}
			return
		}
		if r.URL.Query().Has("policy") {
			w.WriteHeader(404)
			io.WriteString(w, "<Error><Code>NoSuchBucketPolicy</Code></Error>")
			return
		}
		switch r.Method {
		case "PUT":
			if r.Header.Get("x-oss-forbid-overwrite") != "true" || r.Header.Get("x-oss-object-acl") != "private" || r.Header.Get("Cache-Control") != "no-store" {
				t.Error("unsafe put headers")
			}
			objects[key], _ = io.ReadAll(r.Body)
			metadata[key] = r.Header.Clone()
			w.Header().Set("ETag", "\"synthetic\"")
		case "HEAD", "GET":
			data, ok := objects[key]
			if !ok {
				w.Header().Set("x-oss-err", "")
				w.WriteHeader(404)
				if r.Method == "GET" {
					io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
				}
				return
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.Header().Set("x-oss-meta-owner", metadata[key].Get("x-oss-meta-owner"))
			w.Header().Set("x-oss-meta-sha256", metadata[key].Get("x-oss-meta-sha256"))
			if r.Method == "GET" {
				if corrupt {
					data = append([]byte{}, data...)
					data[0] ^= 1
				}
				w.Write(data)
			}
		}
	}))
	defer server.Close()
	remote, e := NewBackupRemote(RemoteOptions{AccessKeyID: "synthetic", AccessKeySecret: "synthetic", Bucket: "backups", Endpoint: server.URL, MediaBucket: "media", HTTPClient: server.Client()})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if e = remote.AssertPrivate(ctx); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "backup")
	payload := []byte("synthetic archive bytes")
	if e = os.WriteFile(path, payload, 0600); e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256(payload)
	want := Expected{"operation-id", hex.EncodeToString(digest[:]), int64(len(payload))}
	if present, err := remote.Inspect(ctx, "missing", want); err != nil || present {
		t.Fatalf("missing object: %v %v", present, err)
	}
	if e = remote.Put(ctx, "key", path, want); e != nil {
		t.Fatal(e)
	}
	if ok, e := remote.Inspect(ctx, "key", want); e != nil || !ok {
		t.Fatalf("inspect=%v %v", ok, e)
	}
	mu.Lock()
	corrupt = true
	mu.Unlock()
	if _, e = remote.Inspect(ctx, "key", want); e == nil {
		t.Fatal("corrupt object accepted")
	}
	mu.Lock()
	public = true
	mu.Unlock()
	if e = remote.AssertPrivate(ctx); e == nil {
		t.Fatal("public bucket accepted")
	}
}

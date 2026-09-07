package uploadtask

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUnixBridgeTLSCredentialsAndCheckpoint(t *testing.T) {
	var tunneled atomic.Int32
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			t.Error("remote connection not TLS")
		}
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("end-to-end credentials missing")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://blocked.invalid", 302)
			return
		}
		io.WriteString(w, "encrypted payload")
	}))
	defer remote.Close()
	socketRoot, e := os.MkdirTemp("", "ub-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(socketRoot)
	socket := filepath.Join(socketRoot, "bridge.sock")
	listener, e := net.Listen("unix", socket)
	if e != nil {
		t.Fatal(e)
	}
	var checkpoint atomic.Bool
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "CONNECT":
			if r.Host != strings.TrimPrefix(remote.URL, "https://") {
				w.WriteHeader(403)
				return
			}
			upstream, e := net.Dial("tcp", r.Host)
			if e != nil {
				t.Error(e)
				w.WriteHeader(502)
				return
			}
			conn, rw, e := w.(http.Hijacker).Hijack()
			if e != nil {
				upstream.Close()
				t.Error(e)
				return
			}
			tunneled.Add(1)
			rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
			rw.Flush()
			go func() { io.Copy(upstream, rw); upstream.Close() }()
			io.Copy(conn, upstream)
			conn.Close()
		case r.URL.Path == "/credentials":
			io.WriteString(w, `{"provider":{"jwt":"synthetic"},"storage":{}}`)
		case r.URL.Path == "/checkpoint":
			var v BridgeCheckpoint
			json.NewDecoder(r.Body).Decode(&v)
			checkpoint.Store(v.UploadID == "synthetic-upload")
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	})}
	go server.Serve(listener)
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(remote.Certificate())
	bridge := Bridge{Socket: socket, TLSConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	secret, e := bridge.Credentials(context.Background())
	if e != nil || secret.Provider.JWT != "synthetic" {
		t.Fatal("credentials", e)
	}
	if e = bridge.Checkpoint(context.Background(), BridgeCheckpoint{UploadID: "synthetic-upload"}); e != nil || !checkpoint.Load() {
		t.Fatal("checkpoint", e)
	}
	client := bridge.HTTPClient()
	defer client.CloseIdleConnections()
	request, _ := http.NewRequest("GET", remote.URL+"/object", nil)
	request.Header.Set("Authorization", "Bearer synthetic")
	response, e := client.Do(request)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if string(raw) != "encrypted payload" || tunneled.Load() != 1 {
		t.Fatal("tunnel failed")
	}
	request, _ = http.NewRequest("GET", remote.URL+"/redirect", nil)
	request.Header.Set("Authorization", "Bearer synthetic")
	response, e = client.Do(request)
	if e != nil {
		t.Fatal(e)
	}
	response.Body.Close()
	if response.StatusCode != 302 {
		t.Fatal("cross-host redirect followed")
	}
	if _, e = client.Get("https://blocked.invalid"); e == nil {
		t.Fatal("bridge destination denial ignored")
	}
	untrusted := Bridge{Socket: socket}.HTTPClient()
	defer untrusted.CloseIdleConnections()
	if r, e := untrusted.Get(remote.URL); e == nil {
		r.Body.Close()
		t.Fatal("TLS certificate not verified")
	}
}

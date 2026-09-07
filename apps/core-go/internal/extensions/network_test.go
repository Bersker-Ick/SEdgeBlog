package extensions

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAddressDenyRanges(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "100.64.0.1", "169.254.169.254", "192.0.2.1", "198.18.1.1", "224.0.0.1", "::1", "fc00::1", "::ffff:8.8.8.8", "2001:db8::1", "2002::1", "3fff::1"} {
		if IsPublicAddress(ip) {
			t.Error("accepted private/special address", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if !IsPublicAddress(ip) {
			t.Error("rejected public address", ip)
		}
	}
}
func TestPinnedHTTPAndRedirectChecks(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("compression enabled")
		}
		switch r.URL.Path {
		case "/redirect":
			w.Header().Set("Location", "http://internal.example/")
			w.WriteHeader(302)
		case "/large":
			w.Write([]byte(strings.Repeat("x", 50)))
		case "/compressed":
			w.Header().Set("Content-Encoding", "gzip")
			w.Write([]byte("notdecoded"))
		default:
			w.Write([]byte("rss"))
		}
	}))
	defer server.Close()
	var pinned []string
	request := NewRequester(NetworkOptions{Lookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host == "internal.example" {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		pinned = append(pinned, address)
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}})
	res, e := request(ctx, "http://public.example/", RequestOptions{})
	if e != nil || res.Body != "rss" || len(pinned) != 1 || pinned[0] != "8.8.8.8:80" {
		t.Fatal(res, e, pinned)
	}
	_, e = request(ctx, "http://public.example/redirect", RequestOptions{})
	if e == nil || calls.Load() != 2 {
		t.Fatal("redirect reached private target", e, calls.Load())
	}
	for _, path := range []string{"/large", "/compressed"} {
		if _, e = request(ctx, "http://public.example"+path, RequestOptions{MaxBytes: 10}); e == nil {
			t.Fatal("invalid body accepted", path)
		}
	}
	if _, e = request(ctx, "http://public.example/", RequestOptions{Headers: http.Header{"Authorization": []string{"Bearer synthetic"}}}); e == nil {
		t.Fatal("plaintext credentials accepted")
	}
}
func TestAuthenticatedTLSRedirectIsNeverFollowed(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "https://elsewhere.example/")
		w.WriteHeader(307)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	request := NewRequester(NetworkOptions{Lookup: func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}, TLSConfig: &tls.Config{RootCAs: roots}})
	// httptest's certificate covers example.com, preserving hostname verification.
	_, e := request(context.Background(), "https://example.com/", RequestOptions{Method: "POST", Headers: http.Header{"Authorization": []string{"Bearer synthetic"}}})
	if e == nil || calls.Load() != 1 {
		t.Fatal(e, calls.Load())
	}
}
func TestRSSAtomAndEntityRejection(t *testing.T) {
	rss := `<rss><channel><item><guid>one</guid><title><![CDATA[<b>Hello</b>]]></title><link>/post</link><description><![CDATA[<p>Body</p>]]></description><pubDate>2024-01-01T00:00:00Z</pubDate></item><item><guid>one</guid><title>duplicate</title><link>/other</link></item></channel></rss>`
	rows, e := ParseFeed(rss, "source", "Friend", "https://example.com/rss")
	if e != nil || len(rows) != 1 || rows[0].URL != "https://example.com/post" || rows[0].Title != "Hello" || rows[0].Excerpt != "Body" || rows[0].PublishedAt != "2024-01-01T00:00:00.000Z" {
		t.Fatal(rows, e)
	}
	atom := `<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>two</id><title>A &amp; B</title><link rel="self" href="/xml"/><link rel="alternate" href="/article"/><summary>Summary</summary></entry></feed>`
	rows, e = ParseFeed(atom, "source", "Friend", "https://example.com/feed")
	if e != nil || len(rows) != 1 || rows[0].URL != "https://example.com/article" || rows[0].Title != "A & B" {
		t.Fatal(rows, e)
	}
	for _, invalid := range []string{`<!DOCTYPE x><rss/>`, `<rss><bad></rss>`, `<html/>`, `<rss/><rss/>`} {
		if _, e = ParseFeed(invalid, "source", "Friend", "https://example.com/feed"); e == nil {
			t.Fatal("invalid XML accepted", invalid)
		}
	}
}

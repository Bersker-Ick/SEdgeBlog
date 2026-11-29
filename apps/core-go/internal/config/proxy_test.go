package config

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveClientIPPreventsSpoofedLeftmostXFF(t *testing.T) {
	trusted, strictDefault := parseTrustedProxyCIDRs("")

	// Behind a trusted loopback reverse proxy, attacker prepends a fake IP.
	// Proxy appends the real client IP (203.0.113.9) on the right.
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("X-Forwarded-For", "198.51.100.77, 203.0.113.9")
	if got := resolveClientIP(req, true, trusted, strictDefault); got != "203.0.113.9" {
		t.Fatalf("expected rightmost untrusted hop 203.0.113.9, got %q", got)
	}

	// Multiple trusted proxies in chain: skip trusted hops from right to left.
	req2 := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req2.RemoteAddr = "172.18.0.2:12345"
	req2.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.42, 10.0.0.5")
	if got := resolveClientIP(req2, true, trusted, strictDefault); got != "203.0.113.42" {
		t.Fatalf("expected 203.0.113.42 after skipping 10.0.0.5, got %q", got)
	}

	// When TRUSTED_PROXY_CIDRS is explicitly configured, an untrusted direct peer must ignore XFF.
	explicitTrusted, strictExplicit := parseTrustedProxyCIDRs("127.0.0.1/32,172.16.0.0/12")
	req3 := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req3.RemoteAddr = "198.51.100.50:5555"
	req3.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := resolveClientIP(req3, true, explicitTrusted, strictExplicit); got != "198.51.100.50" {
		t.Fatalf("untrusted direct peer must not be allowed to spoof XFF, got %q", got)
	}

	// TRUST_PROXY disabled always returns RemoteAddr host.
	if got := resolveClientIP(req, false, trusted, strictDefault); got != "127.0.0.1" {
		t.Fatalf("expected direct peer 127.0.0.1 when trustProxy=false, got %q", got)
	}
}

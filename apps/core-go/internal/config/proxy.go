package config

import (
	"net"
	"net/http"
	"strings"
)

var defaultTrustedProxyCIDRs = []string{
	"127.0.0.1/32",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
}

func parseTrustedProxyCIDRs(raw string) ([]*net.IPNet, bool) {
	explicit := strings.TrimSpace(raw) != ""
	items := defaultTrustedProxyCIDRs
	if explicit {
		items = strings.Split(raw, ",")
	}
	out := make([]*net.IPNet, 0, len(items))
	for _, entry := range items {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)
			if ip == nil {
				continue
			}
			bits := 128
			if ip.To4() != nil {
				ip = ip.To4()
				bits = 32
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		_, cidr, err := net.ParseCIDR(entry)
		if err == nil && cidr != nil {
			out = append(out, cidr)
		}
	}
	return out, explicit
}

func ipInCIDRs(ip net.IP, cidrs []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, cidr := range cidrs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

func peerIPFromRemoteAddr(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return strings.Trim(strings.TrimSpace(remoteAddr), "[]")
	}
	return strings.Trim(host, "[]")
}

// resolveClientIP extracts the client IP for rate limiting and audit events.
// When trustProxy is enabled:
//   - If strictPeer is true (TRUSTED_PROXY_CIDRS configured), X-Forwarded-For
//     is ignored unless the direct TCP peer belongs to trustedProxies.
//   - Hops are walked from right to left, skipping trustedProxies, so a client
//     cannot spoof the leftmost XFF entry to bypass rate limits.
func resolveClientIP(r *http.Request, trustProxy bool, trustedProxies []*net.IPNet, strictPeer bool) string {
	peerHost := peerIPFromRemoteAddr(r.RemoteAddr)
	if !trustProxy {
		return peerHost
	}
	peerIP := net.ParseIP(peerHost)
	if strictPeer && peerIP != nil && !ipInCIDRs(peerIP, trustedProxies) {
		return peerIP.String()
	}
	xff := r.Header.Get("X-Forwarded-For")
	if strings.TrimSpace(xff) == "" {
		if peerIP != nil {
			return peerIP.String()
		}
		return "unknown"
	}
	parts := strings.Split(xff, ",")
	var leftmostValid string
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(parts[i])
		ip := net.ParseIP(candidate)
		if ip == nil {
			return "unknown"
		}
		leftmostValid = ip.String()
		if !ipInCIDRs(ip, trustedProxies) {
			return ip.String()
		}
	}
	if leftmostValid != "" {
		return leftmostValid
	}
	return "unknown"
}

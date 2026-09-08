package runner

import (
	"context"
	"net"
	"net/netip"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

// UploadPolicy is operator configuration. Task input cannot add destinations.
type UploadPolicy struct {
	InstanceIDs    []string           `json:"instanceIds"`
	Hosts          []string           `json:"hosts"`
	PrivateCIDRs   []string           `json:"privateCidrs,omitempty"`
	MaxConnections int                `json:"maxConnections"`
	MaxBytes       int64              `json:"maxBytes"`
	MaxDuration    resources.Duration `json:"maxDuration"`
}
type FrozenUploadPolicy struct {
	UploadPolicy
	Addresses map[string][]string `json:"addresses"`
}

func uploadAuthority(s string) bool {
	host, port, err := net.SplitHostPort(s)
	n, pe := strconv.Atoi(port)
	if err != nil || pe != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port || host == "" || strings.ToLower(host) != host || strings.HasSuffix(host, ".") || len(host) > 253 {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && ip.String() == host
	}
	for _, part := range strings.Split(host, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, ch := range part {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}
func validateUploadPolicy(p UploadPolicy) error {
	if len(p.InstanceIDs) < 1 || len(p.InstanceIDs) > 100 || len(p.Hosts) < 1 || len(p.Hosts) > 32 || p.MaxConnections < 1 || p.MaxConnections > 32 || p.MaxBytes < 1 || p.MaxBytes > 100<<30 || time.Duration(p.MaxDuration) <= 0 || time.Duration(p.MaxDuration) > 15*time.Minute {
		return fail(400, "INVALID_UPLOAD_POLICY")
	}
	seen := map[string]bool{}
	for _, id := range p.InstanceIDs {
		if !identifier.MatchString(id) {
			return fail(400, "INVALID_UPLOAD_POLICY")
		}
	}
	for _, host := range p.Hosts {
		if !uploadAuthority(host) || seen[host] {
			return fail(400, "INVALID_UPLOAD_HOST")
		}
		seen[host] = true
	}
	if len(p.PrivateCIDRs) > 32 {
		return fail(400, "INVALID_PRIVATE_UPLOAD_CIDR")
	}
	for _, s := range p.PrivateCIDRs {
		p, e := netip.ParsePrefix(s)
		if e != nil || p != p.Masked() || !privatePrefix(p) {
			return fail(400, "INVALID_PRIVATE_UPLOAD_CIDR")
		}
	}
	return nil
}
func privatePrefix(p netip.Prefix) bool {
	for _, s := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"} {
		q := netip.MustParsePrefix(s)
		if p.Bits() >= q.Bits() && q.Contains(p.Addr()) {
			return true
		}
	}
	return false
}
func validateUploadConfig(cfg Config) error {
	for ref, p := range cfg.UploadPolicies {
		if !identifier.MatchString(ref) {
			return fail(400, "INVALID_UPLOAD_POLICY_REF")
		}
		if e := validateUploadPolicy(p); e != nil {
			return e
		}
	}
	if _, ok := cfg.Templates["upload"]; !ok {
		return nil
	}
	if runtime.GOOS != "linux" {
		return fail(400, "UPLOAD_BRIDGE_REQUIRES_LINUX")
	}
	// An empty destination allowlist is a valid new installation. Upload
	// submission still fails closed in freezeUploadPolicy until authorized.
	if !filepath.IsAbs(cfg.UploadBridgeRoot) || !filepath.IsAbs(cfg.UploadBridgeHostRoot) || cfg.UploadBridgeRoot == "/" || cfg.UploadBridgeHostRoot == "/" || strings.ContainsAny(cfg.UploadBridgeHostRoot, ",\n\r") {
		return fail(400, "UPLOAD_BRIDGE_NOT_CONFIGURED")
	}
	return nil
}
func uploadAllowedIP(ip netip.Addr, private []string) bool {
	ip = ip.Unmap()
	if ip.Zone() != "" || ip == netip.MustParseAddr("fd00:ec2::254") || ip == netip.MustParseAddr("168.63.129.16") {
		return false
	}
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return false
	}
	// Deny non-public special-use ranges, including metadata, transition and
	// documentation ranges. Operator exceptions are limited to RFC1918/ULA.
	if ip.IsPrivate() {
		for _, s := range private {
			p, e := netip.ParsePrefix(s)
			if e == nil && privatePrefix(p) && p.Contains(ip) {
				return true
			}
		}
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20"} {
		if netip.MustParsePrefix(s).Contains(ip) {
			return false
		}
	}
	return true
}
func freezeUploadPolicy(cfg Config, r Request) (*FrozenUploadPolicy, error) {
	p, ok := cfg.UploadPolicies[r.UploadPolicyRef]
	if !ok {
		return nil, fail(403, "UPLOAD_POLICY_UNAVAILABLE")
	}
	authorized := false
	for _, id := range p.InstanceIDs {
		if id == r.InstanceID {
			authorized = true
		}
	}
	if !authorized {
		return nil, fail(403, "UPLOAD_POLICY_INSTANCE_MISMATCH")
	}
	p.InstanceIDs = append([]string{}, p.InstanceIDs...)
	p.Hosts = append([]string{}, p.Hosts...)
	p.PrivateCIDRs = append([]string{}, p.PrivateCIDRs...)
	f := &FrozenUploadPolicy{UploadPolicy: p, Addresses: map[string][]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, authority := range p.Hosts {
		host, _, _ := net.SplitHostPort(authority)
		ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if e != nil || len(ips) == 0 || len(ips) > 16 {
			return nil, fail(409, "UPLOAD_DNS_UNAVAILABLE")
		}
		for _, ip := range ips {
			if !uploadAllowedIP(ip, p.PrivateCIDRs) {
				return nil, fail(403, "UPLOAD_DESTINATION_FORBIDDEN")
			}
			f.Addresses[authority] = append(f.Addresses[authority], ip.Unmap().String())
		}
	}
	return f, nil
}
func validateFrozenUpload(r Record, cfg Config) error {
	if r.Request.Kind != "upload" {
		if r.UploadPolicy != nil || r.UploadBridgeHostPath != "" || r.UploadCheckpoint != nil || r.UploadBytesUsed != 0 {
			return fail(500, "INVALID_UPLOAD_RECEIPT")
		}
		return nil
	}
	f := r.UploadPolicy
	if r.Network != "none" || f == nil || validateUploadPolicy(f.UploadPolicy) != nil || r.UploadBridgeHostPath != filepath.Join(cfg.UploadBridgeHostRoot, r.Key) || r.UploadBytesUsed < 0 || r.UploadBytesUsed > f.MaxBytes || len(f.Addresses) != len(f.Hosts) {
		return fail(500, "INVALID_UPLOAD_RECEIPT")
	}
	allowed := false
	for _, id := range f.InstanceIDs {
		if id == r.Request.InstanceID {
			allowed = true
		}
	}
	if !allowed {
		return fail(500, "INVALID_UPLOAD_RECEIPT")
	}
	for _, host := range f.Hosts {
		ips := f.Addresses[host]
		if len(ips) == 0 || len(ips) > 16 {
			return fail(500, "INVALID_UPLOAD_RECEIPT")
		}
		for _, s := range ips {
			ip, e := netip.ParseAddr(s)
			if e != nil || !uploadAllowedIP(ip, f.PrivateCIDRs) {
				return fail(500, "INVALID_UPLOAD_RECEIPT")
			}
		}
	}
	if r.UploadCheckpoint != nil {
		return validateCheckpoint(r, *r.UploadCheckpoint)
	}
	return nil
}

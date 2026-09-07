package storage

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var blockedNetworks = func() []netip.Prefix {
	out := []netip.Prefix{}
	for _, v := range strings.Fields("0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 192.0.0.0/24 192.0.2.0/24 192.168.0.0/16 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 224.0.0.0/4 240.0.0.0/4 ::/128 ::1/128 ::ffff:0:0/96 64:ff9b::/96 100::/64 2001::/23 2001:db8::/32 2002::/16 3fff::/20 fc00::/7 fe80::/10 ff00::/8") {
		out = append(out, netip.MustParsePrefix(v))
	}
	return out
}()

func AllowedAddress(address string, privateAllowed bool, cidrs string) bool {
	ip, e := netip.ParseAddr(address)
	if e != nil {
		return false
	}
	public := ip.Is4() || netip.MustParsePrefix("2000::/3").Contains(ip)
	for _, p := range blockedNetworks {
		if p.Contains(ip) {
			public = false
		}
	}
	if public {
		return true
	}
	if !privateAllowed || ip.Is4In6() || ip.IsLinkLocalUnicast() || ip.String() == "100.100.100.200" || ip.String() == "fd00:ec2::254" {
		return false
	}
	for _, c := range strings.Split(cidrs, ",") {
		p, e := netip.ParsePrefix(strings.TrimSpace(c))
		if e != nil {
			continue
		}
		minimum := 32
		if p.Addr().Is4() {
			minimum = 8
		}
		if p.Bits() >= minimum && p.Contains(ip) {
			return true
		}
	}
	return false
}
func ValidateURL(raw string, privateAllowed, allowPath bool, cidrs string) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" {
		return nil, fail(400, "STORAGE_URL", "存储地址必须是有效 HTTPS 地址")
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	if u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (!allowPath && u.Path != "" && u.Path != "/") || (ip != nil && !AllowedAddress(host, privateAllowed, cidrs)) || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.Contains(raw, "\\") {
		return nil, fail(400, "STORAGE_URL", "存储地址必须是允许访问的独立 HTTPS 来源")
	}
	return u, nil
}
func HTTPClient(privateAllowed bool, cidrs string) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, MaxIdleConns: 8, MaxIdleConnsPerHost: 2, IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 10 * time.Second, DisableCompression: true}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		if e != nil {
			return nil, e
		}
		ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if e != nil || len(ips) == 0 {
			return nil, errors.New("存储地址解析不可用")
		}
		for _, ip := range ips {
			if !AllowedAddress(ip.String(), privateAllowed, cidrs) {
				return nil, errors.New("存储地址解析不可用")
			}
		}
		var last error
		for _, ip := range ips {
			c, e := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if e == nil {
				return c, nil
			}
			last = e
		}
		return nil, last
	}
	return &http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("存储重定向不可用") }}
}

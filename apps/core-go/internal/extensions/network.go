package extensions

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
)

type RequestOptions struct {
	Method, Body string
	Headers      http.Header
	MaxBytes     int64
	Timeout      time.Duration
	Redirects    *int
}
type Response struct {
	Status    int
	Body, URL string
	Headers   http.Header
}
type Requester func(context.Context, string, RequestOptions) (*Response, error)
type NetworkOptions struct {
	Lookup      func(context.Context, string) ([]net.IPAddr, error)
	DialContext func(context.Context, string, string) (net.Conn, error)
	TLSConfig   *tls.Config
}

var blockedPrefixes = func() []netip.Prefix {
	out := []netip.Prefix{}
	for _, p := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20"} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

func IsPublicAddress(input string) bool {
	ip, e := netip.ParseAddr(input)
	if e != nil || ip.Zone() != "" || ip.Is4In6() {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}
func networkError() error {
	return apierr.New(502, "FETCH_FAILED", "远端请求未完成，请核对地址或稍后重试")
}

// NewRequester pins every DNS hop to the checked address. It does not use
// ambient proxies and never follows an authenticated or POST redirect.
func NewRequester(o NetworkOptions) Requester {
	return func(ctx context.Context, input string, opt RequestOptions) (*Response, error) {
		timeout := opt.Timeout
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		if timeout > 30*time.Second {
			timeout = 30 * time.Second
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		max := opt.MaxBytes
		if max <= 0 {
			max = 2 * 1024 * 1024
		}
		if max > 4*1024*1024 {
			max = 4 * 1024 * 1024
		}
		redirects := 3
		if opt.Redirects != nil {
			redirects = *opt.Redirects
		}
		if redirects > 3 {
			redirects = 3
		}
		if redirects < 0 {
			redirects = 0
		}
		method := opt.Method
		if method == "" {
			method = "GET"
		}
		authenticated := false
		for key := range opt.Headers {
			switch strings.ToLower(key) {
			case "authorization", "proxy-authorization", "cookie":
				authenticated = true
			}
		}
		u, e := url.Parse(input)
		if e != nil {
			return nil, apierr.New(400, "UNSAFE_URL", "抓取地址必须使用公开 HTTP(S) 标准端口")
		}
		for hop := 0; hop <= redirects; hop++ {
			if authenticated && u.Scheme != "https" {
				return nil, apierr.New(400, "HTTPS_REQUIRED", "包含身份凭据的请求必须使用 HTTPS")
			}
			if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || (u.Port() != "" && u.Port() != "80" && u.Port() != "443") {
				return nil, apierr.New(400, "UNSAFE_URL", "抓取地址必须使用公开 HTTP(S) 标准端口")
			}
			host := u.Hostname()
			var addresses []net.IPAddr
			if ip := net.ParseIP(host); ip != nil {
				addresses = []net.IPAddr{{IP: ip}}
			} else {
				lookup := o.Lookup
				if lookup == nil {
					lookup = net.DefaultResolver.LookupIPAddr
				}
				addresses, e = lookup(ctx, host)
				if e != nil {
					return nil, networkError()
				}
			}
			if len(addresses) == 0 {
				return nil, apierr.New(400, "UNSAFE_ADDRESS", "抓取地址不能指向内部网络")
			}
			for _, a := range addresses {
				if !IsPublicAddress(a.IP.String()) || a.Zone != "" {
					return nil, apierr.New(400, "UNSAFE_ADDRESS", "抓取地址不能指向内部网络")
				}
			}
			port := u.Port()
			if port == "" {
				port = "80"
				if u.Scheme == "https" {
					port = "443"
				}
			}
			pinned := net.JoinHostPort(addresses[0].IP.String(), port)
			dial := o.DialContext
			if dial == nil {
				dial = (&net.Dialer{}).DialContext
			}
			tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
			if o.TLSConfig != nil {
				tc = o.TLSConfig.Clone()
				tc.ServerName = host
				if tc.MinVersion < tls.VersionTLS12 {
					tc.MinVersion = tls.VersionTLS12
				}
			}
			if tc.InsecureSkipVerify {
				return nil, networkError()
			}
			transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				return dial(ctx, network, pinned)
			}, TLSClientConfig: tc, DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 64 * 1024}
			client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			req, e := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewBufferString(opt.Body))
			if e != nil {
				return nil, networkError()
			}
			req.Header = opt.Headers.Clone()
			if req.Header == nil {
				req.Header = http.Header{}
			}
			req.Header.Set("User-Agent", "SEdgeBlog/1.0")
			req.Header.Set("Accept-Encoding", "identity")
			res, e := client.Do(req)
			if e != nil {
				transport.CloseIdleConnections()
				return nil, networkError()
			}
			encoding := res.Header.Get("Content-Encoding")
			if encoding != "" && encoding != "identity" {
				res.Body.Close()
				transport.CloseIdleConnections()
				return nil, networkError()
			}
			body, e := io.ReadAll(io.LimitReader(res.Body, max+1))
			res.Body.Close()
			transport.CloseIdleConnections()
			if e != nil {
				return nil, networkError()
			}
			if int64(len(body)) > max {
				return nil, apierr.New(502, "FETCH_TOO_LARGE", "远端内容超过大小限制")
			}
			response := &Response{res.StatusCode, string(body), u.String(), res.Header}
			switch res.StatusCode {
			case 301, 302, 303, 307, 308:
				if authenticated || method == "POST" || res.Header.Get("Location") == "" || hop == redirects {
					return nil, networkError()
				}
				next, e := url.Parse(res.Header.Get("Location"))
				if e != nil {
					return nil, networkError()
				}
				u = u.ResolveReference(next)
			default:
				return response, nil
			}
		}
		return nil, networkError()
	}
}

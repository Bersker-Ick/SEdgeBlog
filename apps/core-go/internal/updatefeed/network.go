package updatefeed

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/theupdateframework/go-tuf/v2/metadata"
)

type budget struct {
	mu              sync.Mutex
	remaining, used int64
}

func (b *budget) take(n int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n < 0 || n > b.remaining {
		return errors.New("download budget exceeded")
	}
	b.remaining -= n
	b.used += n
	return nil
}

type transport struct {
	ctx         context.Context
	client      *http.Client
	origins     map[string]bool
	credentials map[string]Credential
	budget      *budget
	tokens      map[string]string
	cache       *responseCache
}

func origin(u *url.URL) string { return strings.ToLower(u.Scheme + "://" + u.Host) }
func validURL(raw string) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || strings.Contains(u.Path, "..") || strings.ContainsAny(u.Path, "\\{}") || strings.Contains(strings.ToLower(u.EscapedPath()), "%2") {
		return nil, errors.New("invalid update endpoint")
	}
	return u, nil
}
func allowedIP(ip net.IP, rule NetworkRule) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	if len(rule.CIDRs) > 0 {
		for _, s := range rule.CIDRs {
			_, n, e := net.ParseCIDR(s)
			if e == nil && n.Contains(ip) {
				return true
			}
		}
		return false
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !(&net.IPNet{IP: net.ParseIP("100.64.0.0"), Mask: net.CIDRMask(10, 32)}).Contains(ip)
}
func newTransport(ctx context.Context, c Config, origins []string, b *budget) (*transport, error) {
	t := &transport{ctx: ctx, origins: map[string]bool{}, credentials: map[string]Credential{}, budget: b, tokens: map[string]string{}, cache: c.cache}
	if t.cache == nil {
		t.cache = newResponseCache()
	}
	rules := map[string]NetworkRule{}
	for _, o := range origins {
		u, e := validURL(o)
		if e != nil || u.Path != "" && u.Path != "/" {
			return nil, errors.New("invalid allowed origin")
		}
		t.origins[origin(u)] = true
		rules[origin(u)] = NetworkRule{Origin: origin(u)}
	}
	for _, r := range c.Network.Rules {
		if t.origins[r.Origin] {
			rules[r.Origin] = r
		}
	}
	for k, v := range c.Credentials {
		t.credentials[k] = v
	}
	lookup := c.Network.LookupIP
	if lookup == nil {
		lookup = func(ctx context.Context, h string) ([]net.IPAddr, error) {
			return net.DefaultResolver.LookupIPAddr(ctx, h)
		}
	}
	tr := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.Network.RootCAs}, DisableCompression: true, MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		if e != nil {
			return nil, errors.New("invalid connection address")
		}
		o := "https://" + host
		if port != "443" {
			o = "https://" + net.JoinHostPort(host, port)
		}
		r, ok := rules[o]
		if !ok {
			return nil, errors.New("connection origin not registered")
		}
		ips, e := lookup(ctx, host)
		if e != nil || len(ips) == 0 {
			return nil, errors.New("update DNS unavailable")
		}
		for _, a := range ips {
			if !allowedIP(a.IP, r) {
				return nil, errors.New("update network address denied")
			}
		}
		var last error
		for _, a := range ips {
			conn, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(a.IP.String(), port))
			if e == nil {
				return conn, nil
			}
			last = e
		}
		_ = last
		return nil, errors.New("update connection failed")
	}
	t.client = &http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !t.origins[origin(req.URL)] || req.URL.Scheme != "https" || req.URL.User != nil {
			return errors.New("update redirect denied")
		}
		if origin(req.URL) != origin(via[0].URL) {
			req.Header.Del("Authorization")
		}
		return nil
	}}
	return t, nil
}
func (t *transport) get(raw, credential string, max int64, headers http.Header) ([]byte, http.Header, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil || !t.origins[origin(u)] {
		return nil, nil, errors.New("update origin denied")
	}
	if max < 1 {
		return nil, nil, errors.New("invalid download limit")
	}
	cacheKey := raw + "\x00" + credential
	cached, hasCache := t.cache.get(cacheKey)
	if t.cache.limited(origin(u)) {
		return nil, nil, errors.New("update endpoint is rate limited")
	}
	for attempt := 0; attempt < 2; attempt++ {
		req, e := http.NewRequestWithContext(t.ctx, "GET", raw, nil)
		if e != nil {
			return nil, nil, errors.New("invalid update request")
		}
		for k, v := range headers {
			req.Header[k] = v
		}
		if c, ok := t.credentials[credential]; ok {
			if c.Origin != origin(u) {
				return nil, nil, errors.New("credential origin mismatch")
			}
			req.Header.Set("Authorization", c.Authorization)
		}
		if hasCache {
			req.Header.Set("If-None-Match", cached.etag)
		}
		resp, e := t.client.Do(req)
		if e != nil {
			if attempt == 0 && t.ctx.Err() == nil {
				continue
			}
			return nil, nil, errors.New("update request failed")
		}
		if resp.StatusCode == http.StatusNotModified && hasCache {
			resp.Body.Close()
			if int64(len(cached.body)) > max {
				return nil, nil, errors.New("cached object exceeds limit")
			}
			return append([]byte{}, cached.body...), resp.Header, nil
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			if attempt == 0 && (resp.StatusCode == 403 || resp.StatusCode == 429 || resp.StatusCode >= 500) {
				delay := retryDelay(resp.Header)
				t.cache.limit(origin(u), time.Now().Add(delay))
				if delay > 30*time.Second {
					return nil, resp.Header, errors.New("update endpoint rate limited")
				}
				select {
				case <-time.After(delay):
					continue
				case <-t.ctx.Done():
					return nil, nil, t.ctx.Err()
				}
			}
			return nil, resp.Header, &metadata.ErrDownloadHTTP{StatusCode: resp.StatusCode, URL: "registered update endpoint"}
		}
		if resp.ContentLength > max {
			resp.Body.Close()
			return nil, nil, errors.New("update object too large")
		}
		var out []byte
		buf := make([]byte, 64*1024)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				if int64(len(out)+n) > max || t.budget.take(int64(n)) != nil {
					resp.Body.Close()
					return nil, nil, errors.New("update download limit exceeded")
				}
				out = append(out, buf[:n]...)
			}
			if err != nil {
				resp.Body.Close()
				if err != io.EOF {
					return nil, nil, errors.New("update object incomplete")
				}
				break
			}
		}
		t.cache.put(cacheKey, resp.Header.Get("ETag"), out)
		return out, resp.Header, nil
	}
	return nil, nil, fmt.Errorf("update candidates exhausted")
}

type tufFetcher struct {
	t          *transport
	credential string
	rewrite    func(string) string
}

func (f tufFetcher) DownloadFile(raw string, max int64, _ time.Duration) ([]byte, error) {
	if f.rewrite != nil {
		raw = f.rewrite(raw)
	}
	b, _, e := f.t.get(raw, f.credential, max, http.Header{"Accept": {"application/vnd.github.raw+json"}})
	return b, e
}

// toFile streams large verified OCI blobs into private staging. It deliberately
// does not use a response-supplied filename or Content-Disposition.
func (t *transport) toFile(raw, credential string, max int64, headers http.Header, dest string) error {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil || !t.origins[origin(u)] || max < 1 {
		return errors.New("update blob request denied")
	}
	if t.cache.limited(origin(u)) {
		return errors.New("update endpoint is rate limited")
	}
	req, e := http.NewRequestWithContext(t.ctx, "GET", raw, nil)
	if e != nil {
		return errors.New("invalid update blob request")
	}
	for k, v := range headers {
		req.Header[k] = v
	}
	if c, ok := t.credentials[credential]; ok {
		if c.Origin != origin(u) {
			return errors.New("credential origin mismatch")
		}
		req.Header.Set("Authorization", c.Authorization)
	}
	resp, e := t.client.Do(req)
	if e != nil {
		return errors.New("update blob request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 403 || resp.StatusCode == 429 || resp.StatusCode >= 500 {
			t.cache.limit(origin(u), time.Now().Add(retryDelay(resp.Header)))
		}
		return &metadata.ErrDownloadHTTP{StatusCode: resp.StatusCode, URL: "registered OCI endpoint"}
	}
	if resp.ContentLength > max {
		return errors.New("OCI blob length exceeded")
	}
	f, e := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	buf := make([]byte, 128<<10)
	var total int64
	for {
		n, er := resp.Body.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > max || t.budget.take(int64(n)) != nil {
				return errors.New("OCI download budget exceeded")
			}
			if _, e = f.Write(buf[:n]); e != nil {
				return e
			}
		}
		if er == io.EOF {
			break
		}
		if er != nil {
			return errors.New("OCI blob incomplete")
		}
	}
	if total != max {
		return errors.New("OCI blob length mismatch")
	}
	return f.Sync()
}

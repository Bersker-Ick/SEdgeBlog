// Package executor is the core's bounded streaming client. A missing response
// never authorizes a new attempt: callers query the same durable execution key.
package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
)

type Client struct {
	http                  *http.Client
	base, instance, token string
	control               time.Duration
}
type Options struct {
	URL, Socket, InstanceID, Token string
	// ControlTimeout bounds every non-streaming executor call. Streaming
	// transfers deliberately keep the caller's context: an overall client
	// deadline would abort valid large uploads and downloads.
	ControlTimeout time.Duration
}

func New(o Options) (*Client, error) {
	if len(o.Token) < 32 || o.InstanceID == "" {
		return nil, errors.New("executor identity and token required")
	}
	if o.URL == "" {
		o.URL = "http://localhost"
	}
	if o.ControlTimeout == 0 {
		o.ControlTimeout = 30 * time.Second
	}
	if o.ControlTimeout < time.Millisecond {
		return nil, errors.New("invalid executor control timeout")
	}
	u, e := url.Parse(o.URL)
	if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return nil, errors.New("invalid executor URL")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxConnsPerHost = 4
	transport.ResponseHeaderTimeout = 30 * time.Second
	if o.Socket != "" {
		if u.Scheme != "http" {
			return nil, errors.New("unix executor URL must be HTTP")
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", o.Socket)
		}
	} else if u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback()) {
		return nil, errors.New("remote executor requires HTTPS")
	}
	return &Client{&http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, strings.TrimRight(o.URL, "/"), o.InstanceID, o.Token, o.ControlTimeout}, nil
}
func (c *Client) request(ctx context.Context, method, path string, body io.Reader, size int64, contentType string) (*http.Response, error) {
	r, e := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if e != nil {
		return nil, e
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("X-Sedge-Instance", c.instance)
	r.Header.Set("Content-Type", contentType)
	r.ContentLength = size
	response, e := c.http.Do(r)
	if e != nil {
		if errors.Is(e, context.DeadlineExceeded) {
			return nil, errors.New("executor call timed out; query existing execution before retry")
		}
		return nil, errors.New("executor response unavailable; query existing execution before retry")
	}
	return response, nil
}
func (c *Client) json(ctx context.Context, method, path string, input, out any) error {
	var body []byte
	var e error
	if input != nil {
		body, e = json.Marshal(input)
		if e != nil {
			return e
		}
	}
	defer clear(body)
	ctx, cancel := context.WithTimeout(ctx, c.control)
	defer cancel()
	r, e := c.request(ctx, method, path, bytes.NewReader(body), int64(len(body)), "application/json")
	if e != nil {
		return e
	}
	defer r.Body.Close()
	b, e := io.ReadAll(io.LimitReader(r.Body, 1024*1024+1))
	if e != nil || len(b) > 1024*1024 {
		return errors.New("executor receipt invalid")
	}
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		return fmt.Errorf("executor rejected request (HTTP %d)", r.StatusCode)
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if e = json.Unmarshal(b, &envelope); e != nil {
		return errors.New("executor receipt invalid")
	}
	if out != nil {
		return json.Unmarshal(envelope.Data, out)
	}
	return nil
}
func (c *Client) RegisterEpoch(ctx context.Context, epoch, previous string) error {
	return c.json(ctx, "POST", "/v2/instances/"+url.PathEscape(c.instance)+"/epochs", map[string]string{"executionEpoch": epoch, "previousEpoch": previous}, nil)
}
func (c *Client) PutFile(ctx context.Context, path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	stat, e := f.Stat()
	if e != nil || !stat.Mode().IsRegular() {
		return "", errors.New("executor input must be regular file")
	}
	hash := sha256.New()
	if _, e = io.Copy(hash, f); e != nil {
		return "", e
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if _, e = f.Seek(0, 0); e != nil {
		return "", e
	}
	r, e := c.request(ctx, "PUT", "/v2/instances/"+url.PathEscape(c.instance)+"/blobs/"+digest, f, stat.Size(), "application/octet-stream")
	if e != nil {
		return "", e
	}
	defer r.Body.Close()
	if r.StatusCode != 201 {
		return "", fmt.Errorf("executor input rejected (HTTP %d)", r.StatusCode)
	}
	io.Copy(io.Discard, io.LimitReader(r.Body, 16384))
	return digest, nil
}
func (c *Client) Submit(ctx context.Context, r runner.Request) (*runner.Record, error) {
	if r.InstanceID != c.instance {
		return nil, errors.New("executor instance mismatch")
	}
	if e := r.Validate(); e != nil {
		return nil, e
	}
	var result runner.Record
	e := c.json(ctx, "POST", "/v2/tasks", r, &result)
	if e != nil {
		return nil, e
	}
	if result.Key != r.Key() || result.Request != r {
		return nil, errors.New("executor receipt identity mismatch")
	}
	return &result, nil
}
func (c *Client) Get(ctx context.Context, key string) (*runner.Record, error) {
	var r runner.Record
	e := c.json(ctx, "GET", "/v2/tasks/"+url.PathEscape(key), nil, &r)
	if e != nil {
		return nil, e
	}
	if r.Key != key || r.Request.InstanceID != c.instance {
		return nil, errors.New("executor receipt identity mismatch")
	}
	return &r, nil
}
func (c *Client) Output(ctx context.Context, record runner.Record, path string, maxBytes int64) error {
	if record.State != runner.Succeeded || record.OutputSize < 0 || record.OutputSize > maxBytes || record.Request.InstanceID != c.instance {
		return errors.New("executor output not accepted")
	}
	r, e := c.request(ctx, "GET", "/v2/tasks/"+url.PathEscape(record.Key)+"/output", nil, 0, "application/octet-stream")
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode != 200 || r.ContentLength != record.OutputSize || r.Header.Get("X-Content-SHA256") != record.OutputDigest {
		return errors.New("executor output receipt mismatch")
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	success := false
	defer func() {
		f.Close()
		if !success {
			os.Remove(path)
		}
	}()
	hash := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, hash), io.LimitReader(r.Body, record.OutputSize+1))
	if e != nil {
		return e
	}
	if n != record.OutputSize || hex.EncodeToString(hash.Sum(nil)) != record.OutputDigest {
		return errors.New("executor output checksum mismatch")
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	success = true
	return nil
}

// PutSecrets transmits credentials separately from the durable input archive.
func (c *Client) PutSecrets(ctx context.Context, request runner.Request, credentials json.RawMessage, expires time.Time) error {
	if request.InstanceID != c.instance || request.Kind != "upload" {
		return errors.New("upload identity mismatch")
	}
	return c.json(ctx, "PUT", "/v2/tasks/"+url.PathEscape(request.Key())+"/secrets", runner.SecretRequest{ExecutionEpoch: request.ExecutionEpoch, Fence: request.Fence, SecretRef: request.SecretRef, ExpiresAt: expires, Credentials: credentials}, nil)
}

func (c *Client) Cancel(ctx context.Context, request runner.Request) error {
	if request.InstanceID != c.instance {
		return errors.New("executor instance mismatch")
	}
	return c.json(ctx, "POST", "/v2/tasks/"+url.PathEscape(request.Key())+"/cancel", map[string]any{"executionEpoch": request.ExecutionEpoch, "fence": request.Fence}, nil)
}

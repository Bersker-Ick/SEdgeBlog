// Package aiclient is a bounded HTTP client for the SEdgeBlog agent API.
package aiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/mcpadapter"
)

const maxBody = 4 << 20

type RequestError struct {
	Status  int
	Message string
}

func (e *RequestError) Error() string { return e.Message }

type Profile struct {
	URL            string `json:"url"`
	InstanceID     string `json:"instanceId"`
	CredentialFile string `json:"credentialFile"`
}
type Config struct {
	Profiles map[string]Profile `json:"profiles"`
}
type Operation struct {
	Name        string         `json:"name"`
	ToolName    string         `json:"toolName"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	ReadOnly    bool           `json:"readOnly"`
	Approval    string         `json:"approval"`
}
type Client struct {
	progressDir string
	progressMu  sync.RWMutex
	progress    *progressRecord
	base        string
	instanceID  string
	token       string
	http        *http.Client
}

func readPrivate(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, errors.New("cannot read private configuration file")
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 64<<10 {
		return nil, errors.New("configuration and credentials must be regular private files (chmod 600), at most 64 KiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open private configuration file")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("private file changed while opening")
	}
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

func Load(configPath, profileName string) (*Client, error) {
	data, err := readPrivate(configPath)
	if err != nil {
		return nil, err
	}
	var config Config
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&config) != nil {
		return nil, errors.New("invalid profile configuration")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, errors.New("invalid profile configuration")
	}
	p, ok := config.Profiles[profileName]
	if !ok {
		return nil, errors.New("profile not found")
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return nil, errors.New("profile URL must be an origin without credentials, query or path")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "localhost" || ip != nil && ip.IsLoopback())) {
		return nil, errors.New("HTTPS is required except for explicit loopback profiles")
	}
	if p.InstanceID == "" || strings.ContainsAny(p.InstanceID, "\r\n") || p.CredentialFile == "" {
		return nil, errors.New("instanceId and credentialFile are required")
	}
	credentialPath := p.CredentialFile
	if !filepath.IsAbs(credentialPath) {
		credentialPath = filepath.Join(filepath.Dir(configPath), credentialPath)
	}
	secret, err := readPrivate(credentialPath)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(string(secret))
	if token == "" || strings.ContainsAny(token, "\r\n\t ") {
		return nil, errors.New("invalid credential file")
	}
	return &Client{progressDir: filepath.Join(filepath.Dir(configPath), "update-progress"), base: strings.TrimSuffix(u.String(), "/"), instanceID: p.InstanceID, token: token, http: &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader) (json.RawMessage, error) {
	return c.requestContent(ctx, method, path, body, "application/json", nil)
}
func (c *Client) requestContent(ctx context.Context, method, path string, body io.Reader, contentType string, headers map[string]string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/agent/v1"+path, body)
	if err != nil {
		return nil, errors.New("invalid request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-SEdge-Instance-ID", c.instanceID)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, &RequestError{Message: "agent request failed; query the original operation receipt before retrying a write"}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, &RequestError{Message: "agent response interrupted; query the original operation receipt"}
	}
	if len(raw) > maxBody {
		return nil, errors.New("response exceeds output budget; use pagination")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &envelope)
		// Never include raw bodies, signed URLs or transport errors in diagnostics.
		code := envelope.Error.Code
		for _, r := range code {
			if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
				code = ""
				break
			}
		}
		if len(code) > 80 {
			code = ""
		}
		if p := c.progressRecord(); p != nil {
			code = strings.ReplaceAll(code, p.Capability, "[redacted]")
		}
		return nil, &RequestError{Status: res.StatusCode, Message: fmt.Sprintf("agent request rejected (HTTP %d, %s)", res.StatusCode, strings.ReplaceAll(code, c.token, "[redacted]"))}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || len(envelope.Data) == 0 {
		return nil, errors.New("invalid agent response")
	}
	// A credential is never meaningful response data.
	if p := c.progressRecord(); p != nil && bytes.Contains(envelope.Data, []byte(p.Capability)) {
		return nil, errors.New("response contains credential material")
	}
	if bytes.Contains(envelope.Data, []byte(c.token)) {
		return nil, errors.New("response contains credential material")
	}
	return envelope.Data, nil
}
func (c *Client) Context(ctx context.Context) (json.RawMessage, error) {
	raw, err := c.request(ctx, "GET", "/context", nil)
	if err != nil {
		return nil, err
	}
	var identity struct {
		InstanceID string `json:"instanceId"`
		APIVersion string `json:"apiVersion"`
	}
	if json.Unmarshal(raw, &identity) != nil || identity.InstanceID != c.instanceID || identity.APIVersion != "1" {
		return nil, errors.New("instance identity or API version mismatch; verify the profile with the instance owner")
	}
	return raw, nil
}
func (c *Client) Capabilities(ctx context.Context) ([]Operation, error) {
	if _, err := c.Context(ctx); err != nil {
		return nil, err
	}
	raw, err := c.request(ctx, "GET", "/capabilities", nil)
	if err != nil {
		return nil, err
	}
	var catalog struct {
		Operations []Operation `json:"operations"`
	}
	if json.Unmarshal(raw, &catalog) != nil {
		return nil, errors.New("invalid capability response")
	}
	return catalog.Operations, nil
}
func (c *Client) Tools(ctx context.Context) ([]mcpadapter.Tool, error) {
	ops, err := c.Capabilities(ctx)
	if err != nil {
		if fallback := c.progressTools(); len(fallback) > 0 {
			return fallback, nil
		}
		return nil, err
	}
	out := make([]mcpadapter.Tool, 0, len(ops))
	for _, op := range ops {
		out = append(out, mcpadapter.Tool{Name: op.ToolName, Title: op.Title, Description: op.Description, InputSchema: op.InputSchema, ReadOnly: op.ReadOnly, Destructive: !op.ReadOnly, Idempotent: !op.ReadOnly})
	}
	return out, nil
}
func (c *Client) Call(ctx context.Context, name string, input json.RawMessage) (any, error) {
	if name == progressTool && c.progressRecord() != nil {
		return c.progressInput(ctx, input)
	}
	ops, err := c.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		if op.ToolName == name {
			return c.Execute(ctx, op.Name, input)
		}
	}
	return nil, errors.New("operation unavailable in this grant")
}
func (c *Client) Execute(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error) {
	if name == "updates.operation.get" && c.progressRecord() != nil {
		return c.progressInput(ctx, input)
	}
	ops, err := c.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	found := false
	var schema map[string]any
	for _, op := range ops {
		if op.Name == name {
			found = true
			schema = op.InputSchema
			break
		}
	}
	if !found {
		return nil, errors.New("operation unavailable in this grant")
	}
	if !json.Valid(input) || len(input) > 2<<20 {
		return nil, errors.New("input must be valid JSON within 2 MiB")
	}
	if err := mcpadapter.ValidateInput(schema, input); err != nil {
		return nil, err
	}
	var progress *progressRecord
	hasUpdates := false
	for _, op := range ops {
		if op.Name == "updates.apply.plan" {
			hasUpdates = true
		}
	}
	if name == "plans.execute" && hasUpdates {
		progress, err = c.prepareProgress(ctx, input)
		if err != nil {
			return nil, err
		}
	}
	raw, err := c.request(ctx, "POST", "/operations/"+url.PathEscape(name), bytes.NewReader(input))
	if progress != nil {
		if err == nil {
			return progressResult(raw, progress, progress.AgentOperationID, false), nil
		}
		var requestErr *RequestError
		if !errors.As(err, &requestErr) || requestErr.Status == 0 || requestErr.Status >= 500 {
			return progressResult(nil, progress, progress.AgentOperationID, true), nil
		}
	}
	return raw, err
}
func (c *Client) Receipt(ctx context.Context, id string) (json.RawMessage, error) {
	if _, err := c.Context(ctx); err != nil {
		return nil, err
	}
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\?#") {
		return nil, errors.New("invalid operation ID")
	}
	return c.request(ctx, "GET", "/operations/"+url.PathEscape(id), nil)
}

// Package providers submits immutable static artifacts using native HTTP and
// official storage SDKs. A deployment POST is never retried after ambiguity.
package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
)

type Target struct {
	originalJSON string
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	ProjectName  string `json:"projectName"`
	Environment  string `json:"environment"`
	Branch       string `json:"branch,omitempty"`
	AccountID    string `json:"accountId,omitempty"`
	ProjectID    string `json:"projectId,omitempty"`
	ProjectURL   string `json:"projectUrl,omitempty"`
	TokenEnv     string `json:"tokenEnv,omitempty"`
	Region       string `json:"region,omitempty"`
}
type Result struct {
	State        string  `json:"state"`
	DeploymentID *string `json:"deploymentId"`
	URL          *string `json:"url"`
	Error        string  `json:"error,omitempty"`
}
type Error struct {
	Code, Message string
	Uncertain     bool
}

func (e *Error) Error() string                       { return e.Message }
func (e *Error) HTTPStatus() int                     { return 409 }
func (e *Error) ErrorCode() string                   { return e.Code }
func (e *Error) ErrorDetails() any                   { return nil }
func failure(code, msg string, uncertain bool) error { return &Error{code, msg, uncertain} }
func unknown(id string, msg string) Result {
	r := Result{State: "unknown", Error: msg}
	if id != "" {
		r.DeploymentID = &id
	}
	return r
}
func result(state, id, origin string) Result {
	r := Result{State: state}
	if id != "" {
		r.DeploymentID = &id
	}
	if origin != "" {
		r.URL = &origin
	}
	return r
}

type Client struct {
	Transfer Transfer
	HTTP     *http.Client
	Token    func(string) string
	// BeforeSubmit rechecks the durable worker fence and current publication grant
	// after uploads, immediately before the sole externally visible mutation.
	BeforeSubmit func(context.Context) error
}

func (c *Client) httpClient() *http.Client {
	var base http.Client
	if c.HTTP != nil {
		base = *c.HTTP
	}
	if base.Timeout == 0 {
		base.Timeout = 30 * time.Second
	}
	base.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &base
}

var projectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
var accountPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func (t Target) Validate() error {
	if t.ID == "" || !projectPattern.MatchString(t.ProjectName) || (t.Environment != "production" && t.Environment != "preview") || (t.Provider != "cloudflare-pages" && t.Provider != "edgeone") {
		return failure("TARGET_INVALID", "发布项目配置错误", false)
	}
	if t.Provider == "cloudflare-pages" && !accountPattern.MatchString(t.AccountID) {
		return failure("ACCOUNT_INVALID", "Cloudflare 账户配置错误", false)
	}
	if t.Region != "" && t.Region != "china" && t.Region != "global" {
		return failure("TARGET_INVALID", "发布区域配置错误", false)
	}
	return nil
}
func (c *Client) token(t Target) (string, error) {
	key := t.TokenEnv
	if key == "" {
		if t.Provider == "cloudflare-pages" {
			key = "CLOUDFLARE_API_TOKEN"
		} else {
			key = "EDGEONE_PAGES_API_TOKEN"
		}
	}
	lookup := c.Token
	if lookup == nil {
		lookup = os.Getenv
	}
	v := lookup(key)
	if v == "" || strings.ContainsAny(v, "\r\n") {
		return "", failure("TOKEN_MISSING", "缺少发布目标的服务端密钥", false)
	}
	return v, nil
}
func cfBase(t Target) string {
	return "https://api.cloudflare.com/client/v4/accounts/" + t.AccountID + "/pages/projects/" + url.PathEscape(t.ProjectName)
}
func (c *Client) request(ctx context.Context, method, uri, token, contentType string, body io.Reader, uncertain bool) (any, error) {
	req, e := http.NewRequestWithContext(ctx, method, uri, body)
	if e != nil {
		return nil, failure("PROVIDER_REQUEST", "平台请求无效", false)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	response, e := c.httpClient().Do(req)
	if e != nil {
		return nil, failure("PROVIDER_UNREACHABLE", "无法确认平台响应", uncertain)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, failure(fmt.Sprintf("PROVIDER_HTTP_%d", response.StatusCode), "平台拒绝请求或暂不可用", uncertain && response.StatusCode >= 500)
	}
	raw, e := io.ReadAll(io.LimitReader(response.Body, 16*1024*1024+1))
	if e != nil || len(raw) > 16*1024*1024 {
		return nil, failure("PROVIDER_RESPONSE", "平台响应无法解析", uncertain)
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, failure("PROVIDER_RESPONSE", "平台响应无法解析", uncertain)
	}
	return v, nil
}
func object(v any) map[string]any      { o, _ := v.(map[string]any); return o }
func text(v any, key string) string    { s, _ := object(v)[key].(string); return s }
func number(v any, key string) float64 { n, _ := object(v)[key].(float64); return n }
func list(v any) []any                 { a, _ := v.([]any); return a }
func (c *Client) cf(ctx context.Context, t Target, path, method string, body io.Reader, contentType string, uncertain bool) (any, error) {
	token, e := c.token(t)
	if e != nil {
		return nil, e
	}
	v, e := c.request(ctx, method, cfBase(t)+path, token, contentType, body, uncertain)
	if e != nil {
		return nil, e
	}
	o := object(v)
	if o["success"] != true {
		return nil, failure("PROVIDER_REJECTED", "Cloudflare 请求未被接受", uncertain)
	}
	return o["result"], nil
}
func (c *Client) eo(ctx context.Context, t Target, action string, data map[string]any, mutation bool) (map[string]any, error) {
	token, e := c.token(t)
	if e != nil {
		return nil, e
	}
	payload := map[string]any{"Action": action}
	for k, v := range data {
		payload[k] = v
	}
	raw, e := json.Marshal(payload)
	if e != nil {
		return nil, e
	}
	endpoint := "https://pages-api.cloud.tencent.com/v1"
	if t.Region == "global" {
		endpoint = "https://pages-api.edgeone.ai/v1"
	}
	v, e := c.request(ctx, http.MethodPost, endpoint, token, "application/json", bytes.NewReader(raw), mutation)
	if e != nil {
		return nil, e
	}
	o := object(v)
	response := object(object(o["Data"])["Response"])
	if o["Code"] != float64(0) || response == nil || response["Error"] != nil {
		return nil, failure("PROVIDER_REJECTED", "EdgeOne 请求未被接受", mutation)
	}
	return response, nil
}
func (c *Client) eoProject(ctx context.Context, t Target) (map[string]any, error) {
	r, e := c.eo(ctx, t, "DescribePagesProjects", map[string]any{"Filters": []any{map[string]any{"Name": "Name", "Values": []string{t.ProjectName}}}, "Offset": 0, "Limit": 10, "OrderBy": "CreatedOn"}, false)
	if e != nil {
		return nil, e
	}
	for _, p := range list(r["Projects"]) {
		if text(p, "Name") == t.ProjectName && text(p, "Provider") == "Upload" && (t.ProjectID == "" || text(p, "ProjectId") == t.ProjectID) {
			return object(p), nil
		}
	}
	return nil, failure("PROJECT_MISMATCH", "EdgeOne 项目不存在或身份、类型不匹配", false)
}
func publicURL(v string) string {
	if v == "" {
		return ""
	}
	if !strings.HasPrefix(v, "https://") {
		v = "https://" + v
	}
	u, e := url.Parse(v)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return "https://" + u.Host
}
func (c *Client) Inspect(ctx context.Context, t Target) (map[string]any, error) {
	if e := t.Validate(); e != nil {
		return nil, e
	}
	if t.Provider == "cloudflare-pages" {
		p, e := c.cf(ctx, t, "", http.MethodGet, nil, "", false)
		if e != nil {
			return nil, e
		}
		if text(p, "name") != t.ProjectName || (t.ProjectID != "" && text(p, "id") != t.ProjectID) {
			return nil, failure("PROJECT_MISMATCH", "Cloudflare 项目身份不匹配", false)
		}
		return map[string]any{"projectId": text(p, "id"), "projectName": text(p, "name"), "url": publicURL(text(p, "subdomain")), "productionBranch": text(p, "production_branch")}, nil
	}
	p, e := c.eoProject(ctx, t)
	if e != nil {
		return nil, e
	}
	return map[string]any{"projectId": text(p, "ProjectId"), "projectName": text(p, "Name"), "url": publicURL(text(p, "PresetDomain")), "requiresAccessToken": number(p, "IsTld") != 1}, nil
}
func (c *Client) Deploy(ctx context.Context, t Target, directory, releaseID string) (Result, error) {
	if e := t.Validate(); e != nil {
		return Result{}, e
	}
	artifact, e := build.VerifyArtifact(directory, releaseID)
	if e != nil {
		return Result{}, e
	}
	maxFile := int64(25 * 1024 * 1024)
	if t.Provider == "edgeone" {
		maxFile = 25000000
	}
	if len(artifact.Manifest.Files) > 20000 {
		return Result{}, failure("DEPLOYMENT_CAPACITY_BLOCKED", "站点文件数量超过平台限制", false)
	}
	for _, f := range artifact.Manifest.Files {
		if f.Bytes > maxFile {
			return Result{}, failure("DEPLOYMENT_CAPACITY_BLOCKED", "文件超过平台单文件上限，请转存到对象存储", false)
		}
	}
	if t.Provider == "cloudflare-pages" {
		return c.cfDeploy(ctx, t, artifact, releaseID)
	}
	return c.eoDeploy(ctx, t, artifact, releaseID)
}
func (c *Client) beforeSubmit(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if c.BeforeSubmit != nil {
		return c.BeforeSubmit(ctx)
	}
	return nil
}
func uncertain(e error) bool { var pe *Error; return errors.As(e, &pe) && pe.Uncertain }

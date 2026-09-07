package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type ResourceOptions struct {
	Method, Range string
	MaxBytes      int64
}
type Resource struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    []byte            `json:"body"`
}

var rangePattern = regexp.MustCompile(`^bytes=(?:[0-9]+-[0-9]*|-[0-9]+)$`)

func (c *Client) remote(ctx context.Context, t Target, origin, resourcePath string, requiresToken bool, opt ResourceOptions) (*Resource, error) {
	if !strings.HasPrefix(resourcePath, "/") || strings.HasPrefix(resourcePath, "//") || strings.ContainsAny(resourcePath, "\\\r\n") {
		return nil, failure("RESOURCE_PATH", "无效的部署资源路径", false)
	}
	base, e := url.Parse(origin)
	if e != nil || publicURL(origin) != origin {
		return nil, failure("RESOURCE_ORIGIN", "部署访问地址无效", false)
	}
	relative, e := url.Parse(resourcePath)
	if e != nil {
		return nil, failure("RESOURCE_PATH", "无效的部署资源路径", false)
	}
	u := base.ResolveReference(relative)
	if u.Scheme+"://"+u.Host != origin {
		return nil, failure("RESOURCE_PATH", "资源必须位于指定部署", false)
	}
	query := u.Query()
	query.Del("eo_token")
	query.Del("eo_time")
	u.RawQuery = query.Encode()
	method := opt.Method
	if method == "" {
		method = "GET"
	}
	if method != "GET" && method != "HEAD" {
		return nil, failure("RESOURCE_METHOD", "只支持读取部署资源", false)
	}
	req, e := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Cache-Control", "no-cache")
	if opt.Range != "" {
		if !rangePattern.MatchString(opt.Range) {
			return nil, failure("RESOURCE_RANGE", "资源读取范围无效", false)
		}
		req.Header.Set("Range", opt.Range)
	}
	if requiresToken {
		token, e := c.eo(ctx, t, "DescribePagesEncipherToken", map[string]any{"Text": u.Hostname()}, false)
		if e != nil {
			return nil, e
		}
		value := text(token, "Token")
		stamp := ""
		switch n := token["Timestamp"].(type) {
		case float64:
			stamp = strconv.FormatInt(int64(n), 10)
		case string:
			if _, e := strconv.ParseInt(n, 10, 64); e == nil {
				stamp = n
			}
		}
		if value == "" || stamp == "" {
			return nil, failure("ACCESS_TOKEN", "无法获取测试域访问凭据", false)
		}
		req.Header.Set("Cookie", "eo_token="+url.QueryEscape(value)+"; eo_time="+stamp)
	}
	response, e := c.httpClient().Do(req)
	if e != nil {
		return nil, failure("RESOURCE_UNREACHABLE", "部署资源暂不可读取", false)
	}
	defer response.Body.Close()
	max := opt.MaxBytes
	if max <= 0 {
		max = 201 * 1024 * 1024
	}
	if max > 201*1024*1024 {
		max = 201 * 1024 * 1024
	}
	raw, e := io.ReadAll(io.LimitReader(response.Body, max+1))
	if e != nil || int64(len(raw)) > max {
		return nil, failure("RESOURCE_LIMIT", "部署资源超过读取上限", false)
	}
	out := &Resource{Status: response.StatusCode, Headers: map[string]string{}, Body: raw}
	for _, key := range []string{"content-type", "cache-control", "etag", "last-modified", "content-length", "content-range", "accept-ranges", "content-disposition", "x-content-type-options", "content-security-policy", "referrer-policy"} {
		if v := response.Header.Get(key); v != "" {
			out.Headers[key] = v
		}
	}
	if location := response.Header.Get("Location"); location != "" {
		next, e := u.Parse(location)
		if e != nil || next.Scheme+"://"+next.Host != origin {
			return nil, failure("RESOURCE_REDIRECT", "部署资源重定向到不同来源", false)
		}
		query := next.Query()
		query.Del("eo_token")
		query.Del("eo_time")
		next.RawQuery = query.Encode()
		out.Headers["location"] = next.RequestURI()
	}
	return out, nil
}
func (c *Client) ReadResource(ctx context.Context, t Target, path, deploymentID string, opt ResourceOptions) (*Resource, error) {
	if e := t.Validate(); e != nil {
		return nil, e
	}
	if t.Provider == "cloudflare-pages" {
		suffix := ""
		if deploymentID != "" {
			suffix = "/deployments/" + url.PathEscape(deploymentID)
		}
		data, e := c.cf(ctx, t, suffix, http.MethodGet, nil, "", false)
		if e != nil {
			return nil, e
		}
		origin := publicURL(text(data, "url"))
		if deploymentID == "" {
			raw := t.ProjectURL
			if raw == "" {
				raw = text(data, "subdomain")
			}
			origin = publicURL(raw)
		}
		if origin == "" {
			return nil, failure("RESOURCE_ORIGIN", "部署访问地址无效", false)
		}
		return c.remote(ctx, t, origin, path, false, opt)
	}
	project, e := c.eoProject(ctx, t)
	if e != nil {
		return nil, e
	}
	raw := t.ProjectURL
	if raw == "" {
		raw = text(project, "PresetDomain")
	}
	origin := publicURL(raw)
	if deploymentID != "" {
		data, e := c.eo(ctx, t, "DescribePagesDeployments", map[string]any{"ProjectId": text(project, "ProjectId"), "Offset": 0, "Limit": 50, "OrderBy": "CreatedOn", "Order": "Desc"}, false)
		if e != nil {
			return nil, e
		}
		found := false
		for _, d := range list(data["Deployments"]) {
			if text(d, "DeploymentId") == deploymentID {
				origin = publicURL(text(d, "PreviewUrl"))
				found = true
				break
			}
		}
		if !found {
			return nil, failure("DEPLOYMENT_MISSING", "未找到指定项目中的部署", false)
		}
	}
	if origin == "" {
		return nil, failure("RESOURCE_ORIGIN", "部署访问地址无效", false)
	}
	return c.remote(ctx, t, origin, path, number(project, "IsTld") != 1, opt)
}
func (c *Client) matches(ctx context.Context, t Target, origin, releaseID string, access bool) bool {
	r, e := c.remote(ctx, t, origin, "/release.json", access, ResourceOptions{MaxBytes: 65536})
	if e != nil || r.Status != 200 {
		return false
	}
	var value map[string]any
	return json.Unmarshal(r.Body, &value) == nil && value["releaseId"] == releaseID
}
func (c *Client) Reconcile(ctx context.Context, t Target, deploymentID, releaseID string) Result {
	if e := t.Validate(); e != nil {
		return unknown(deploymentID, e.Error())
	}
	out, e := c.reconcile(ctx, t, deploymentID, releaseID)
	if e != nil {
		return unknown(deploymentID, "平台核对暂不可用；保持目标阻塞")
	}
	return out
}
func (c *Client) reconcile(ctx context.Context, t Target, deploymentID, releaseID string) (Result, error) {
	if t.Provider == "cloudflare-pages" {
		var rows []any
		if deploymentID != "" {
			d, e := c.cf(ctx, t, "/deployments/"+url.PathEscape(deploymentID), http.MethodGet, nil, "", false)
			if e != nil {
				return Result{}, e
			}
			rows = []any{d}
		} else {
			data, e := c.cf(ctx, t, "/deployments?per_page=100", http.MethodGet, nil, "", false)
			if e != nil {
				return Result{}, e
			}
			rows = list(data)
		}
		for _, d := range rows {
			metadata := object(object(object(d)["deployment_trigger"])["metadata"])
			if text(metadata, "commit_message") != "sedge:"+releaseID || (deploymentID != "" && text(d, "id") != deploymentID) {
				continue
			}
			id := text(d, "id")
			if env := text(d, "environment"); env != "" && env != t.Environment {
				return unknown(id, "部署环境与目标不匹配"), nil
			}
			status := text(object(d)["latest_stage"], "status")
			if status == "failure" || status == "canceled" {
				r := result("failed", id, "")
				r.Error = "平台部署未成功"
				return r, nil
			}
			if status != "success" {
				return result("verifying", id, ""), nil
			}
			if t.Environment == "production" {
				p, e := c.cf(ctx, t, "", http.MethodGet, nil, "", false)
				if e != nil {
					return Result{}, e
				}
				if text(object(p)["canonical_deployment"], "id") != id {
					return unknown(id, "此部署尚未成为当前生产版本"), nil
				}
			}
			origin := publicURL(text(d, "url"))
			if origin == "" || !c.matches(ctx, t, origin, releaseID, false) {
				return unknown(id, "部署状态与公开产物尚未核对一致"), nil
			}
			return result("succeeded", id, origin), nil
		}
		return unknown(deploymentID, "平台中尚未找到本次发布，保持阻塞并继续核对"), nil
	}
	project, e := c.eoProject(ctx, t)
	if e != nil {
		return Result{}, e
	}
	data, e := c.eo(ctx, t, "DescribePagesDeployments", map[string]any{"ProjectId": text(project, "ProjectId"), "Offset": 0, "Limit": 50, "OrderBy": "CreatedOn", "Order": "Desc"}, false)
	if e != nil {
		return Result{}, e
	}
	for _, d := range list(data["Deployments"]) {
		id := text(d, "DeploymentId")
		if deploymentID != "" && id != deploymentID {
			continue
		}
		status := text(d, "Status")
		if deploymentID != "" {
			switch status {
			case "Fail", "Failed", "Failure", "Canceled":
				r := result("failed", id, "")
				r.Error = "平台部署未成功"
				return r, nil
			}
		}
		if status != "Success" {
			if deploymentID != "" {
				return result("verifying", id, ""), nil
			}
			continue
		}
		production := object(d)["UsedInProd"] == true || number(d, "UsedInProd") == 1
		if t.Environment == "production" && !production {
			continue
		}
		origin := publicURL(text(d, "PreviewUrl"))
		if origin == "" && t.Environment == "production" && production {
			raw := t.ProjectURL
			if raw == "" {
				raw = text(project, "PresetDomain")
			}
			origin = publicURL(raw)
		}
		if origin != "" && c.matches(ctx, t, origin, releaseID, number(project, "IsTld") != 1) {
			return result("succeeded", id, origin), nil
		}
	}
	return unknown(deploymentID, "平台部署或公开产物尚未核对一致；保持目标阻塞"), nil
}

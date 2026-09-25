package providers

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

type RemovalVerification struct {
	URL   string
	Paths []string
}
type RemovalResult struct {
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

func (c *Client) Remove(ctx context.Context, t Target, deploymentID, releaseID string, verification *RemovalVerification) RemovalResult {
	if e := t.Validate(); e != nil {
		return RemovalResult{"blocked", e.Error()}
	}
	if t.Provider == "edgeone" {
		return RemovalResult{"blocked", "EdgeOne 当前适配器没有已验证的历史部署删除接口，需要在对应项目控制台删除并核对"}
	}
	out, e := c.remove(ctx, t, deploymentID, releaseID, verification)
	if e != nil {
		return RemovalResult{"unknown", "历史部署清理结果待核对"}
	}
	return out
}
func (c *Client) remove(ctx context.Context, t Target, deploymentID, releaseID string, verification *RemovalVerification) (RemovalResult, error) {
	d, e := c.cf(ctx, t, "/deployments/"+url.PathEscape(deploymentID), http.MethodGet, nil, "", false)
	if e != nil {
		var p *Error
		if !errors.As(e, &p) || p.Code != "PROVIDER_HTTP_404" {
			return RemovalResult{}, e
		}
	}
	if d != nil {
		metadata := object(object(object(d)["deployment_trigger"])["metadata"])
		if text(metadata, "commit_message") != "sedge:"+releaseID {
			return RemovalResult{"blocked", "历史部署不属于指定发布"}, nil
		}
		if !cloudflareDeploymentMatches(t, t.Branch, d) {
			return RemovalResult{"blocked", "历史部署身份与目标不匹配"}, nil
		}
		project, e := c.cf(ctx, t, "", http.MethodGet, nil, "", false)
		if e != nil {
			return RemovalResult{}, e
		}
		if text(object(project)["canonical_deployment"], "id") == deploymentID {
			return RemovalResult{"blocked", "先完成清理发布，再删除历史部署"}, nil
		}
		if e = c.beforeSubmit(ctx); e != nil {
			return RemovalResult{}, e
		}
		if _, e = c.cf(ctx, t, "/deployments/"+url.PathEscape(deploymentID), http.MethodDelete, nil, "", true); e != nil {
			return RemovalResult{}, e
		}
	}
	origin := publicURL(text(d, "url"))
	if verification != nil && verification.URL != "" {
		origin = publicURL(verification.URL)
	}
	if origin == "" || verification == nil {
		return RemovalResult{"unknown", "缺少历史访问地址或正文路径，无法确认旧副本已不可读"}, nil
	}
	seen := map[string]bool{}
	for _, initial := range append([]string{"/release.json"}, verification.Paths...) {
		if seen[initial] {
			continue
		}
		seen[initial] = true
		path := initial
		gone := false
		for redirects := 0; redirects < 4; redirects++ {
			r, e := c.remote(ctx, t, origin, path, false, ResourceOptions{MaxBytes: 1024 * 1024})
			if e != nil {
				return RemovalResult{}, e
			}
			if r.Status == 404 || r.Status == 410 {
				gone = true
				break
			}
			if r.Status != 301 && r.Status != 302 && r.Status != 303 && r.Status != 307 && r.Status != 308 {
				break
			}
			path = r.Headers["location"]
			if path == "" {
				break
			}
		}
		if !gone {
			return RemovalResult{"unknown", "历史地址仍可访问或状态未明，等待平台缓存失效后再核对"}, nil
		}
	}
	return RemovalResult{State: "deleted"}, nil
}

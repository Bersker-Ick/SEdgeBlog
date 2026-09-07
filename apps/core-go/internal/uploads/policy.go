package uploads

import (
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploadtask"
	"net"
	"net/url"
	"sort"
	"strings"
)

func destination(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", errors.New("upload requires HTTPS destination")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port), nil
}
func (s *Service) Policy(plan uploadtask.Plan) (string, error) {
	hosts := map[string]bool{}
	add := func(raw string) error {
		h, e := destination(raw)
		if e == nil {
			hosts[h] = true
		}
		return e
	}
	if p := plan.Storage; p != nil {
		if e := add(p.Config.Endpoint); e != nil {
			return "", e
		}
		endpoint, _ := url.Parse(p.Config.Endpoint)
		if p.Driver == "oss" || p.Driver == "s3" && !p.Config.ForcePathStyle && net.ParseIP(endpoint.Hostname()) == nil {
			host := endpoint.Hostname()
			if !strings.HasPrefix(host, p.Config.Bucket+".") {
				host = p.Config.Bucket + "." + host
			}
			port := endpoint.Port()
			if port == "" {
				port = "443"
			}
			hosts[net.JoinHostPort(host, port)] = true
		}
		if p.VerifyDelivery {
			if e := add(p.URL); e != nil {
				return "", e
			}
		}
	} else if p := plan.Provider; p != nil {
		switch p.Operation {
		case "cloudflare-assets":
			hosts["api.cloudflare.com:443"] = true
		case "edgeone-assets":
			if e := add("https://" + p.Bucket + ".cos.accelerate.myqcloud.com"); e != nil {
				return "", e
			}
		default:
			return "", errors.New("upload operation unsupported")
		}
	} else {
		return "", errors.New("upload plan missing")
	}
	refs := []string{}
	for ref := range s.Policies {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		allowed := map[string]bool{}
		for _, h := range s.Policies[ref] {
			allowed[h] = true
		}
		match := true
		for h := range hosts {
			if !allowed[h] {
				match = false
				break
			}
		}
		if match {
			return ref, nil
		}
	}
	return "", failure("UPLOAD_POLICY_UNAVAILABLE", "上传目标尚未配置执行器访问策略")
}

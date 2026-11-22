package searchsubmit

import (
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strings"
)

type bundleContent struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Kind        string `json:"kind"`
	Revision    int    `json:"revision"`
	PublishedAt string `json:"publishedAt"`
}

type bundleShape struct {
	Settings struct {
		SiteURL string `json:"siteUrl"`
	} `json:"settings"`
	Contents []bundleContent `json:"contents"`
}

// CollectURLs returns the absolute URLs that appeared or changed between the
// previous bundle and this one. An empty previous bundle means "first publish",
// in which case every content page in the bundle is new.
//
// The result is capped at MaxURLsPerRelease. The truncation flag is surfaced so
// the release detail can say so instead of silently dropping entries.
func CollectURLs(current, previous string) (urls []string, siteURL string, truncated bool, err error) {
	var now bundleShape
	if err = json.Unmarshal([]byte(current), &now); err != nil {
		return nil, "", false, errors.New("发布包无法解析")
	}
	siteURL = strings.TrimSpace(now.Settings.SiteURL)
	if siteURL == "" {
		return nil, "", false, errors.New("发布包缺少站点地址")
	}
	base, err := url.Parse(siteURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, "", false, errors.New("站点地址不是有效的 HTTP(S) 地址")
	}

	seen := map[string]bundleContent{}
	if previous != "" {
		var before bundleShape
		if err = json.Unmarshal([]byte(previous), &before); err != nil {
			// A previous bundle we cannot read is treated as empty: pushing a few
			// extra URLs is harmless, skipping a changed one is not.
			previous = ""
		} else {
			for _, content := range before.Contents {
				seen[content.ID] = content
			}
		}
	}

	changed := make([]bundleContent, 0, len(now.Contents))
	for _, content := range now.Contents {
		if content.Path == "" {
			continue
		}
		if old, ok := seen[content.ID]; ok && old.Revision == content.Revision && old.Path == content.Path {
			continue
		}
		changed = append(changed, content)
	}
	// Newest first keeps the cap meaningful when a release carries more than one
	// push's worth of changes.
	sort.SliceStable(changed, func(i, j int) bool {
		return changed[i].PublishedAt > changed[j].PublishedAt
	})
	if len(changed) > MaxURLsPerRelease {
		changed = changed[:MaxURLsPerRelease]
		truncated = true
	}
	for _, content := range changed {
		if absolute, e := joinURL(base, content.Path); e == nil {
			urls = append(urls, absolute)
		}
	}
	return urls, siteURL, truncated, nil
}

// joinURL appends a site-relative path to the site origin. Paths may contain
// non-ASCII characters; url.URL encodes them, and the encoded form is also what
// the engines see.
func joinURL(base *url.URL, path string) (string, error) {
	if !strings.HasPrefix(path, "/") {
		return "", errors.New("路径必须以 / 开头")
	}
	out := *base
	out.Path = strings.TrimRight(out.Path, "/") + path
	out.RawQuery = ""
	out.Fragment = ""
	out.RawPath = ""
	return out.String(), nil
}

// HostOf returns the bare host for IndexNow and Baidu's site parameter.
func HostOf(siteURL string) string {
	u, err := url.Parse(siteURL)
	if err != nil {
		return ""
	}
	return u.Host
}

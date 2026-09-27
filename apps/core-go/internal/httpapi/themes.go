package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/archiveio"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/themes"
)

func themeInput(r *http.Request, name string) (content.Object, error) {
	raw, e := body(r)
	if e != nil {
		return nil, e
	}
	return contracts.ParseObject(name, raw)
}
func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
func (a *App) themeGuard(ctx context.Context, p *security.Principal) error {
	_, e := a.Security.Authorize(ctx, p, "settings.manage", security.Resource{})
	return e
}
func (a *App) themeMutation(r *http.Request, fn func(context.Context) (any, error)) (response, error) {
	if e := a.Themes.Ensure(r.Context()); e != nil {
		return response{}, e
	}
	var result any
	e := a.DB.Tx(r.Context(), func(ctx context.Context) error {
		if e := a.themeGuard(ctx, security.FromContext(r.Context())); e != nil {
			return e
		}
		var e error
		result, e = fn(ctx)
		return e
	})
	return response{Data: result}, e
}
func (a *App) registerThemes() {
	a.route("GET /api/admin/themes", true, func(r *http.Request) (response, error) {
		v, e := a.Themes.State(r.Context(), requestOrigin(r))
		return response{Data: v}, e
	})
	a.route("POST /api/admin/themes/install", true, func(r *http.Request) (response, error) {
		actor := security.FromContext(r.Context())
		if e := a.themeGuard(r.Context(), actor); e != nil {
			return response{}, e
		}
		if e := a.Themes.Ensure(r.Context()); e != nil {
			return response{}, e
		}
		path, e := receiveThemeArchive(r, a.Themes.Root)
		if e != nil {
			return response{}, e
		}
		defer os.Remove(path)
		// The multipart reader stops at the archive boundary, so the deferred
		// session recheck must be requested before the install commits.
		if e = security.FinishRecheck(r); e != nil {
			return response{}, e
		}
		v, e := a.Themes.Install(r.Context(), path, actor.Username, func(ctx context.Context) error { return a.themeGuard(ctx, actor) })
		return response{Data: v, Status: 201}, e
	})
	a.route("PUT /api/admin/themes/selection", true, func(r *http.Request) (response, error) {
		v, e := themeInput(r, "ThemeSelectionInputSchema")
		if e != nil {
			return response{}, e
		}
		return a.themeMutation(r, func(ctx context.Context) (any, error) {
			return a.Themes.Select(ctx, content.Text(v, "packageDigest"), content.Number(content.Value(v, "baseRevision")))
		})
	})
	a.route("PUT /api/admin/themes/{digest}/config", true, func(r *http.Request) (response, error) {
		v, e := themeInput(r, "ThemeConfigInputSchema")
		if e != nil {
			return response{}, e
		}
		return a.themeMutation(r, func(ctx context.Context) (any, error) {
			return a.Themes.SaveConfig(ctx, r.PathValue("digest"), content.Number(content.Value(v, "baseRevision")), content.Value(v, "options"))
		})
	})
	a.route("POST /api/admin/themes/{digest}/copy-config", true, func(r *http.Request) (response, error) {
		v, e := themeInput(r, "ThemeCopyConfigInputSchema")
		if e != nil {
			return response{}, e
		}
		return a.themeMutation(r, func(ctx context.Context) (any, error) {
			return a.Themes.CopyConfig(ctx, r.PathValue("digest"), content.Text(v, "fromDigest"), content.Number(content.Value(v, "baseRevision")))
		})
	})
	a.route("DELETE /api/admin/themes/{digest}", true, func(r *http.Request) (response, error) {
		return a.themeMutation(r, func(ctx context.Context) (any, error) {
			e := a.Themes.Disable(ctx, r.PathValue("digest"))
			return map[string]bool{"disabled": true}, e
		})
	})
	a.route("POST /api/admin/themes/restore", true, func(r *http.Request) (response, error) {
		v, e := themeInput(r, "ThemeRestoreInputSchema")
		if e != nil {
			return response{}, e
		}
		return a.themeMutation(r, func(ctx context.Context) (any, error) {
			return a.Themes.Restore(ctx, content.Text(v, "releaseId"), content.Number(content.Value(v, "baseRevision")))
		})
	})
	a.mux.Handle("GET /api/admin/themes/{digest}/screenshot", a.Security.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, mime, e := a.Themes.Screenshot(r.Context(), r.PathValue("digest"))
		if e != nil {
			writeError(w, e)
			return
		}
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != "HEAD" {
			_, _ = w.Write(data)
		}
	})))
	a.route("POST /api/admin/theme-previews", true, func(r *http.Request) (response, error) {
		v, e := themeInput(r, "ThemePreviewInputSchema")
		if e != nil {
			return response{}, e
		}
		input := themes.PreviewInput{PackageDigest: content.Text(v, "packageDigest"), ConfigRevision: content.Number(content.Value(v, "configRevision")), SelectionRevision: content.Number(content.Value(v, "selectionRevision"))}
		if selections, ok := content.Value(v, "selections").([]any); ok {
			input.Selections = []themes.Object{}
			for _, item := range selections {
				o, e := toObject(item)
				if e != nil {
					return response{}, e
				}
				input.Selections = append(input.Selections, o)
			}
		}
		actor := security.FromContext(r.Context())
		authorize := func(ctx context.Context) error { return a.themeGuard(ctx, actor) }
		result, e := a.Themes.CreatePreviewAuthorized(r.Context(), input, requestOrigin(r), authorize)
		return response{Data: result, Status: 202}, e
	})
	a.route("GET /api/admin/theme-previews/{id}", true, func(r *http.Request) (response, error) {
		v, e := a.Themes.Preview(r.Context(), r.PathValue("id"))
		return response{Data: v}, e
	})
	a.route("POST /api/admin/theme-previews/{id}/access", true, func(r *http.Request) (response, error) {
		return a.themeMutation(r, func(ctx context.Context) (any, error) {
			return a.Themes.PreviewAccess(ctx, r.PathValue("id"), requestOrigin(r))
		})
	})
	a.route("POST /api/admin/theme-previews/{id}/publish", true, a.publishThemePreview)
}
func (a *App) publishThemePreview(r *http.Request) (response, error) {
	input, e := themeInput(r, "ThemePublishInputSchema")
	if e != nil {
		return response{}, e
	}
	targets := append([]string{}, a.options.Targets...)
	if raw, ok := content.Value(input, "targets").([]any); ok {
		targets = []string{}
		for _, v := range raw {
			targets = append(targets, v.(string))
		}
	}
	configured := map[string]bool{}
	for _, target := range a.options.Targets {
		configured[target] = true
	}
	seen := map[string]bool{}
	for _, target := range targets {
		if !configured[target] || seen[target] {
			return response{}, apierr.New(400, "TARGET_UNKNOWN", "发布目标未配置或重复")
		}
		seen[target] = true
	}
	var result any
	e = a.DB.Tx(r.Context(), func(ctx context.Context) error {
		actor := security.FromContext(r.Context())
		if e := a.themeGuard(ctx, actor); e != nil {
			return e
		}
		row, e := a.DB.One(ctx, "SELECT bundle,published_release_id FROM theme_previews WHERE id=?", r.PathValue("id"))
		if e != nil {
			return e
		}
		if row == nil {
			return apierr.New(404, "NOT_FOUND", "预览不存在")
		}
		if row.String("published_release_id") != "" {
			result, e = a.Themes.PublishPreview(ctx, r.PathValue("id"), targets)
			return e
		}
		var bundle struct {
			Contents []publishing.Selection `json:"contents"`
		}
		if e = json.Unmarshal([]byte(row.String("bundle")), &bundle); e != nil {
			return e
		}
		grant, e := a.Publishing.CreatePublicationGrant(ctx, actor, bundle.Contents, targets, content.Text(input, "reason"), nil)
		if e != nil {
			return e
		}
		published, e := a.Themes.PublishPreview(ctx, r.PathValue("id"), targets)
		if e != nil {
			return e
		}
		if _, e = a.DB.Exec(ctx, "INSERT INTO release_review_links VALUES(?,?)", content.Text(published, "releaseId"), grant); e != nil {
			return e
		}
		result = published
		return nil
	})
	return response{Data: result, Status: 202}, e
}

// Preview hosts are dispatched before API middleware: a preview cookie never
// grants an admin session, and /api stays denied by PreviewHandler itself.
func (a *App) serveThemePreview(w http.ResponseWriter, r *http.Request) bool {
	if a.Themes == nil {
		return false
	}
	sample, e := url.Parse(a.Themes.PreviewOrigin("example", ""))
	if e != nil || sample.Host == "" {
		return false
	}
	if !a.Themes.IsPreviewOrigin(sample.Scheme + "://" + strings.ToLower(r.Host)) {
		return false
	}
	a.Themes.PreviewHandler().ServeHTTP(w, r)
	return true
}
func receiveThemeArchive(r *http.Request, root string) (path string, err error) {
	reader, e := r.MultipartReader()
	if e != nil {
		return "", apierr.New(400, "FILE_REQUIRED", "请选择主题文件")
	}
	// Bound the whole multipart body as well as each individual file. Authentication
	// was checked before spooling and is checked again before registration.
	bounded := &io.LimitedReader{R: r.Body, N: archiveio.ThemeLimits.Archive + (64 << 10) + 1}
	reader = multipart.NewReader(bounded, readerBoundary(r))
	trusted := false
	seenTrust, seenFile := false, false
	defer func() {
		if err != nil && path != "" {
			os.Remove(path)
		}
	}()
	for count := 0; ; count++ {
		if count > 4 {
			return path, apierr.New(400, "THEME_FORM_INVALID", "主题上传格式无效")
		}
		part, e := reader.NextPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			if bounded.N <= 0 {
				return path, apierr.New(413, "THEME_ARCHIVE_TOO_LARGE", "主题包超过大小限制")
			}
			return path, apierr.New(400, "THEME_FORM_INVALID", "主题上传格式无效")
		}
		switch part.FormName() {
		case "trusted":
			if seenTrust || part.FileName() != "" {
				part.Close()
				return path, apierr.New(400, "THEME_FORM_INVALID", "主题上传格式无效")
			}
			seenTrust = true
			v, e := io.ReadAll(io.LimitReader(part, 6))
			part.Close()
			if e != nil {
				return path, e
			}
			trusted = string(v) == "true"
		case "file":
			if seenFile || part.FileName() == "" {
				part.Close()
				return path, apierr.New(400, "FILE_REQUIRED", "请选择主题文件")
			}
			seenFile = true
			if !strings.HasSuffix(part.FileName(), ".sedge-theme.zip") {
				part.Close()
				return path, apierr.New(400, "THEME_ARCHIVE_REQUIRED", "请选择 .sedge-theme.zip 主题包")
			}
			f, e := os.CreateTemp(root, ".incoming-theme-*.zip")
			if e != nil {
				part.Close()
				return path, e
			}
			path = f.Name()
			n, e := io.Copy(f, io.LimitReader(part, archiveio.ThemeLimits.Archive+1))
			closeError := f.Close()
			part.Close()
			if e != nil {
				return path, e
			}
			if closeError != nil {
				return path, closeError
			}
			if n > archiveio.ThemeLimits.Archive {
				return path, apierr.New(413, "THEME_ARCHIVE_TOO_LARGE", "主题包超过大小限制")
			}
		default:
			part.Close()
			return path, apierr.New(400, "THEME_FORM_INVALID", "主题上传格式无效")
		}
	}
	if !seenFile {
		return path, apierr.New(400, "FILE_REQUIRED", "请选择主题文件")
	}
	if !trusted {
		return path, apierr.New(400, "THEME_TRUST_REQUIRED", "安装前请确认你信任此主题的来源")
	}
	if filepath.Dir(path) != filepath.Clean(root) {
		return path, apierr.New(500, "THEME_STORAGE_UNAVAILABLE", "主题存储暂时不可用")
	}
	return path, nil
}

func readerBoundary(r *http.Request) string {
	_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return params["boundary"]
}

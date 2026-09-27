package assets

import (
	"fmt"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var uuidPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func routeID(r *http.Request, key string) (string, error) {
	id := r.PathValue(key)
	if !uuidPattern.MatchString(id) {
		return "", fail(400, "VALIDATION", "请检查输入内容")
	}
	return id, nil
}
func queryStrings(r *http.Request) map[string]string {
	out := map[string]string{}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}
func queryObject(r *http.Request) map[string]any {
	out := map[string]any{}
	for k, v := range queryStrings(r) {
		out[k] = v
	}
	return out
}
func (s *Service) RegisterRoutes(registerMux func(string, bool, func(*http.Request) (any, int, error))) {
	type endpoint struct {
		parts   []string
		handler func(*http.Request) (any, int, error)
	}
	groups := map[string][]endpoint{}
	register := func(pattern string, admin bool, h func(*http.Request) (any, int, error)) {
		method, path, _ := strings.Cut(pattern, " ")
		parts := strings.Split(path, "/")
		group := method + " " + strings.Join(parts[:4], "/")
		groups[group] = append(groups[group], endpoint{parts, h})
	}

	for _, spec := range []struct {
		pattern, action string
		status          int
	}{
		{"GET /api/admin/assets", "list", 200}, {"POST /api/admin/assets/uploads", "upload", 201},
		{"PUT /api/admin/assets/uploads/{id}/parts/{part}", "part", 200}, {"GET /api/admin/assets/uploads/{id}", "receipt", 200},
		{"POST /api/admin/assets/uploads/{id}/complete", "complete", 200}, {"DELETE /api/admin/assets/uploads/{id}", "cancel", 200},
		{"GET /api/admin/assets/jobs/{id}", "job", 200}, {"POST /api/admin/assets/jobs/{id}/retry", "retry", 200}, {"POST /api/admin/assets/jobs/{id}/reconcile", "reconcile", 200},
		{"GET /api/admin/assets/{id}", "asset", 200}, {"PATCH /api/admin/assets/{id}", "patch", 200}, {"PATCH /api/admin/assets/{id}/share", "share", 200},
		{"POST /api/admin/assets/{id}/versions", "version", 201}, {"POST /api/admin/assets/{id}/versions/{versionId}/transfer", "transfer", 201},
		{"GET /api/admin/media", "media-all", 200}, {"POST /api/admin/media", "image", 201}, {"GET /api/admin/media/query", "media-query", 200},
		{"GET /api/admin/media/groups", "groups", 200}, {"GET /api/admin/media/uploads/{id}", "image-receipt", 200}, {"POST /api/admin/media/batch", "batch", 200},
		{"GET /api/admin/media/{id}/references", "references", 200}, {"PATCH /api/admin/media/{id}", "media-patch", 200},
		{"POST /api/admin/assets/{id}/rescan", "rescan", 202}, {"GET /api/admin/asset-rescans/{id}", "rescan-job", 200}, {"POST /api/admin/assets/jobs/{id}/retry-scan-policy", "retry-scan-policy", 200},
		{"GET /api/admin/scan-policy", "scan-policy", 200}, {"PATCH /api/admin/scan-policy", "scan-policy-patch", 200},
	} {
		register(spec.pattern, true, func(r *http.Request) (any, int, error) {
			ctx := r.Context()
			p := security.FromContext(ctx)
			var id string
			var e error
			if r.PathValue("id") != "" {
				id, e = routeID(r, "id")
				if e != nil {
					return nil, 0, e
				}
			}
			var raw any
			switch spec.action {
			case "upload", "patch", "share", "version", "transfer", "batch", "media-patch", "scan-policy-patch", "rescan", "retry-scan-policy":
				raw, e = readJSON(r)
				if e != nil {
					return nil, 0, e
				}
			}
			var out any
			switch spec.action {
			case "list":
				out, e = s.List(ctx, p, queryStrings(r))
			case "upload":
				out, e = s.CreateUpload(ctx, p, raw)
			case "part":
				var part int64
				part, e = strconv.ParseInt(r.PathValue("part"), 10, 64)
				if e != nil || part < 0 {
					return nil, 0, fail(400, "VALIDATION_ERROR", "分片编号无效")
				}
				out, e = s.ReceivePart(ctx, p, id, part, r.Header.Get("X-Part-SHA256"), r.Body)
				if e == nil {
					// A fixed-size part never reaches EOF, so the deferred
					// session recheck is triggered explicitly here.
					e = security.FinishRecheck(r)
					if e != nil {
						out = nil
					}
				}
			case "receipt":
				out, e = s.UploadReceipt(ctx, p, id)
			case "complete":
				out, e = s.CompleteUpload(ctx, p, id)
			case "cancel":
				out, e = s.CancelUpload(ctx, p, id)
			case "job":
				out, e = s.Job(ctx, p, id)
			case "retry", "reconcile":
				out, e = s.RetryJob(ctx, p, id, spec.action == "reconcile")
			case "asset":
				out, e = s.Get(ctx, p, id)
			case "patch":
				out, e = s.Patch(ctx, p, id, raw)
			case "share":
				out, e = s.Share(ctx, p, id, raw)
			case "version":
				out, e = s.CreateVersion(ctx, p, id, raw)
			case "transfer":
				var version string
				version, e = routeID(r, "versionId")
				if e == nil {
					out, e = s.TransferVersion(ctx, p, id, version, raw)
				}
			case "media-all":
				items := []any{}
				for page := 1; ; page++ {
					var result map[string]any
					result, e = s.QueryMedia(ctx, p, map[string]any{"page": page, "pageSize": 100})
					if e != nil {
						break
					}
					items = append(items, result["items"].([]any)...)
					if fmt.Sprint(result["totalPages"]) == strconv.Itoa(page) || len(result["items"].([]any)) == 0 {
						break
					}
				}
				out = items
			case "media-query":
				out, e = s.QueryMedia(ctx, p, queryObject(r))
			case "image":
				out, e = s.UploadImageRequest(r, p)
			case "groups":
				out, e = s.MediaGroups(ctx, p)
			case "image-receipt":
				out, e = s.ImageUploadReceipt(ctx, p, id)
			case "batch":
				out, e = s.BatchMedia(ctx, p, raw)
			case "references":
				out, e = s.MediaReferences(ctx, p, id)
			case "media-patch":
				out, e = s.UpdateMedia(ctx, p, id, raw)
			case "rescan":
				out, e = s.Rescan(ctx, p, id, raw)
			case "rescan-job":
				out, e = s.RescanJob(ctx, p, id)
			case "retry-scan-policy":
				out, e = s.RetryScanPolicy(ctx, p, id, raw)
			case "scan-policy":
				if e = s.authorize(ctx, p, "storage.manage"); e == nil {
					out, e = s.ScanPolicy(ctx)
				}
			case "scan-policy-patch":
				out, e = s.SetScanPolicy(ctx, p, raw)
			}
			return out, spec.status, e
		})
	}
	// The historical URLs contain crossed parameter patterns (for example
	// /media/uploads/{id} and /media/{id}/references). ServeMux considers these
	// ambiguous, so each small module dispatches its fixed paths below one prefix.
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		entries := groups[key]
		dispatch := func(r *http.Request) (any, int, error) {
			actual := strings.Split(r.URL.Path, "/")
			for _, entry := range entries {
				if len(actual) != len(entry.parts) {
					continue
				}
				params := map[string]string{}
				match := true
				for i, part := range entry.parts {
					if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
						if actual[i] == "" {
							match = false
							break
						}
						params[strings.Trim(part, "{}")] = actual[i]
					} else if part != actual[i] {
						match = false
						break
					}
				}
				if match {
					for k, v := range params {
						r.SetPathValue(k, v)
					}
					return entry.handler(r)
				}
			}
			return nil, 0, fail(404, "NOT_FOUND", "未找到此操作")
		}
		registerMux(key, true, dispatch)
		registerMux(key+"/{assetPath...}", true, dispatch)
	}

}

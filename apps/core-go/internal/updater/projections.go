package updater

import (
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
)

type Check struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	State   string `json:"state"`
	Message string `json:"message"`
}

func releaseProjection(r updatefeed.Release) map[string]any {
	b, _ := json.Marshal(r.Descriptor)
	var out map[string]any
	json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	out["releaseId"] = r.ID
	out["kind"] = r.Kind
	out["version"] = r.Version
	out["manifestDigest"] = r.ManifestDigest
	return out
}
func catalogProjection(releases []updatefeed.Release) []any {
	out := []any{}
	for _, r := range releases {
		out = append(out, releaseProjection(r))
	}
	return out
}
func probeProjection(r updatefeed.ProbeResult) map[string]any {
	checks := []Check{}
	parts := []struct {
		id, label string
		p         updatefeed.ProbePart
	}{{"metadata", "版本目录", r.Metadata}, {"artifacts", "发行附件", r.Artifacts}, {"images", "系统镜像", r.Images}}
	var total int64
	for _, part := range parts {
		state := "error"
		message := "暂不可用"
		if part.p.Available {
			state = "ok"
			message = "检查通过"
		}
		checks = append(checks, Check{part.id, part.label, state, message})
		total += part.p.Bytes
	}
	return map[string]any{"probeId": r.ProbeID, "profileRevision": r.ProfileRevision, "publisherId": r.PublisherID, "observedAt": r.ObservedAt, "expiresAt": r.ExpiresAt, "checks": checks, "downloadedBytes": total, "elapsedMs": 0}
}

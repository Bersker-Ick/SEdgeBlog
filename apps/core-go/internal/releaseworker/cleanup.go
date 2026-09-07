package releaseworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"net/url"
	"strings"
	"time"
)

func (s *Service) leaseUntil() int64 { return time.Now().UnixMilli() + 45000 }
func (s *Service) cleanup(ctx context.Context, owns func() bool, targets map[string]providers.Target) (bool, error) {
	rows, e := s.DB.Query(ctx, "SELECT c.*,d.provider_id,d.url,d.generation,r.bundle,r.artifact_dir FROM cleanup_jobs c JOIN deployments d ON d.id=c.deployment_id JOIN releases r ON r.id=c.release_id WHERE c.state IN ('waiting','unknown') ORDER BY c.updated_at")
	if e != nil {
		return false, e
	}
	for _, r := range rows {
		if !owns() {
			return false, nil
		}
		target, ok := targets[r.String("target")]
		if !ok {
			continue
		}
		match, e := s.targetMatches(ctx, r.String("deployment_id"), r.String("release_id"), target, false)
		if e != nil {
			return false, e
		}
		message := ""
		if !match {
			message = "历史发布目标身份已改变或快照缺失，请从备份恢复原目标快照与配置后再清理"
		} else if r.String("provider_id") == "" {
			message = "先核对原发布身份，再清理历史副本"
		}
		if message != "" {
			if _, e = s.DB.Exec(ctx, "UPDATE cleanup_jobs SET error=?,updated_at=? WHERE id=?", message, database.Now(), r.String("id")); e != nil {
				return false, e
			}
			continue
		}
		current, e := s.DB.One(ctx, "SELECT d.id FROM deployments d JOIN releases r ON r.id=d.release_id WHERE d.target=? AND d.generation>? AND d.state='succeeded' AND r.revoked=0 ORDER BY d.generation DESC LIMIT 1", target.ID, r.Int("generation"))
		if e != nil {
			return false, e
		}
		if current == nil {
			continue
		}
		paths := []string{}
		if target.Provider == "cloudflare-pages" {
			artifact, e := build.VerifyArtifact(r.String("artifact_dir"), r.String("release_id"))
			digest := sha256.Sum256([]byte(r.String("bundle")))
			if e != nil || artifact.Manifest.Generation != r.Int("generation") || artifact.Manifest.BundleSHA256 != hex.EncodeToString(digest[:]) {
				if _, e = s.DB.Exec(ctx, "UPDATE cleanup_jobs SET state='unknown',error='原发布文件清单缺失或校验失败，请从备份恢复该清单后重试清理',updated_at=? WHERE id=?", database.Now(), r.String("id")); e != nil {
					return false, e
				}
				continue
			}
			seen := map[string]bool{}
			add := func(p string) {
				if !seen[p] {
					seen[p] = true
					paths = append(paths, p)
				}
			}
			for _, f := range artifact.Manifest.Files {
				parts := strings.Split(f.Path, "/")
				for i := range parts {
					parts[i] = url.PathEscape(parts[i])
				}
				p := "/" + strings.Join(parts, "/")
				add(p)
				if strings.HasSuffix(p, "/index.html") {
					directory := strings.TrimSuffix(p, "index.html")
					add(directory)
					trimmed := strings.TrimSuffix(directory, "/")
					if trimmed == "" {
						trimmed = "/"
					}
					add(trimmed)
				}
			}
		}
		client := s.Client
		client.BeforeSubmit = func(ctx context.Context) error {
			if !owns() {
				return unavailable()
			}
			live, e := s.Targets(ctx)
			if e != nil {
				return e
			}
			for _, t := range live {
				if t.ID == target.ID && targetIdentity(t) == targetIdentity(target) {
					return nil
				}
			}
			return unavailable()
		}
		result := client.Remove(ctx, target, r.String("provider_id"), r.String("release_id"), &providers.RemovalVerification{URL: r.String("url"), Paths: paths})
		if !owns() {
			return true, nil
		}
		_, e = s.DB.Exec(ctx, "UPDATE cleanup_jobs SET state=?,error=?,updated_at=? WHERE id=?", result.State, nullable(result.Error), database.Now(), r.String("id"))
		return true, e
	}
	return false, nil
}

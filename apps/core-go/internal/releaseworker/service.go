// Package releaseworker advances frozen releases and serializes cloud targets.
package releaseworker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploads"
	"path/filepath"
	"time"
)

type Service struct {
	CheckBundleScan func(context.Context, cryptox.OrderedObject) error
	CandidateCheck  func(context.Context, string) error
	DB              *database.Store
	Publishing      *publishing.Service
	Builder         *build.Service
	Uploads         *uploads.Service
	DataDir         string
	Targets         func(context.Context) ([]providers.Target, error)
	Client          providers.Client
	Capacity        func(context.Context, string, []providers.Target, func() bool) (bool, error)
	Preflight       func(context.Context, cryptox.OrderedObject, []providers.Target) error
	// Build overrides are confined to isolated integration fixtures; production uses Builder.
	Build func(context.Context, cryptox.OrderedObject, string) (*build.Artifact, error)
	// AfterReleaseSucceeded fires when every target of a release has deployed.
	// It is best-effort: a failure here never changes the deployment result.
	AfterReleaseSucceeded func(context.Context, string) error
}

func (s *Service) RunOne(ctx context.Context, owner string, owns func() bool) (bool, error) {
	if !owns() {
		return false, nil
	}
	targets, e := s.Targets(ctx)
	if e != nil {
		return false, e
	}
	// Only the global lease owner may classify interrupted work.
	if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='unknown',error='进程中断后需要核对远端结果',lease_owner=NULL WHERE state='uploading' AND (lease_owner IS NULL OR lease_owner!=?)", owner); e != nil {
		return false, e
	}
	if _, e = s.DB.Exec(ctx, "UPDATE jobs SET state='queued',lease_owner=NULL WHERE state='running' AND (lease_owner IS NULL OR lease_owner!=?)", owner); e != nil {
		return false, e
	}
	job, e := s.DB.One(ctx, "SELECT j.id,j.release_id,j.attempts,r.bundle,r.revoked,r.targets FROM jobs j JOIN releases r ON r.id=j.release_id WHERE j.state='queued' AND j.next_attempt<=? ORDER BY r.generation LIMIT 1", time.Now().UnixMilli())
	if e != nil {
		return false, e
	}
	if job != nil {
		return true, s.build(ctx, owner, owns, job, targets)
	}
	return s.deploy(ctx, owner, owns, targets)
}
func (s *Service) build(ctx context.Context, owner string, owns func() bool, job database.Row, targets []providers.Target) error {
	if job.Bool("revoked") {
		_, e := s.DB.Exec(ctx, "UPDATE jobs SET state='cancelled' WHERE id=?", job.String("id"))
		return e
	}
	state := "building"
	if s.Builder != nil && s.Builder.Placement != nil {
		if placement, placementError := s.Builder.Placement(ctx); placementError == nil && placement == "builder" {
			state = "awaiting_builder"
		}
	}
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		if !owns() {
			return errors.New("worker lease lost")
		}
		if _, e := s.DB.Exec(ctx, "UPDATE jobs SET state='running',attempts=attempts+1,lease_owner=?,lease_until=? WHERE id=?", owner, time.Now().UnixMilli()+45000, job.String("id")); e != nil {
			return e
		}
		_, e := s.DB.Exec(ctx, "UPDATE releases SET state=?,error=NULL WHERE id=?", state, job.String("release_id"))
		return e
	})
	if e != nil {
		return e
	}
	raw, e := contracts.DecodeJSON([]byte(job.String("bundle")))
	bundle, ok := raw.(cryptox.OrderedObject)
	if e == nil && !ok {
		e = errors.New("release bundle invalid")
	}
	var selected []string
	if e == nil {
		e = json.Unmarshal([]byte(job.String("targets")), &selected)
	}
	filtered := []providers.Target{}
	for _, t := range targets {
		if contains(selected, t.ID) {
			filtered = append(filtered, t)
		}
	}
	if e == nil && s.CheckBundleScan != nil {
		e = s.CheckBundleScan(ctx, bundle)
	}
	if e == nil && s.Preflight != nil {
		e = s.Preflight(ctx, bundle, filtered)
	}
	var artifact *build.Artifact
	if e == nil {
		directory := filepath.Join(s.DataDir, "releases", job.String("release_id"))
		if s.Build != nil {
			artifact, e = s.Build(ctx, bundle, directory)
		} else {
			artifact, e = s.Builder.Build(ctx, bundle, directory)
		}
	}
	if e == nil && s.CheckBundleScan != nil {
		e = s.CheckBundleScan(ctx, bundle)
	}
	if !owns() {
		return nil
	}
	if e != nil {
		// A transport interruption is not evidence that the frozen build failed.
		pending, lookupErr := s.DB.One(ctx, `SELECT 1 FROM go_artifact_builds b LEFT JOIN go_executor_tasks x ON x.id=b.executor_task_id LEFT JOIN builder_tasks t ON t.id=b.builder_task_id WHERE b.release_id=? AND ((x.state IS NOT NULL AND x.state NOT IN ('accepted','failed','cancelled','released')) OR (t.state IS NOT NULL AND t.state NOT IN ('verified','failed','cancelled','expired')))`, job.String("release_id"))
		if lookupErr != nil {
			return lookupErr
		}
		var status interface{ ErrorCode() string }
		unresolved := errors.As(e, &status) && (status.ErrorCode() == "EXECUTOR_UNKNOWN" || status.ErrorCode() == "BUILD_RESULT_PENDING" || status.ErrorCode() == "BUILDER_PENDING")
		if pending != nil || unresolved {
			_, updateErr := s.DB.Exec(ctx, "UPDATE jobs SET state='queued',lease_owner=NULL,next_attempt=?,error='构建结果正在核对' WHERE id=?", time.Now().UnixMilli()+5000, job.String("id"))
			return updateErr
		}
		message := "构建未完成，请查看构建诊断后重试"
		var public interface {
			error
			ErrorCode() string
		}
		if errors.As(e, &public) {
			message = public.Error()
		}
		return s.DB.Tx(ctx, func(ctx context.Context) error {
			if _, e := s.DB.Exec(ctx, "UPDATE releases SET state='failed',error=? WHERE id=?", message, job.String("release_id")); e != nil {
				return e
			}
			_, e := s.DB.Exec(ctx, "UPDATE jobs SET state='failed',lease_owner=NULL,error=? WHERE id=?", message, job.String("id"))
			return e
		})
	}
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if !owns() {
			return errors.New("worker lease lost")
		}
		release, e := s.DB.One(ctx, "SELECT revoked,generation FROM releases WHERE id=?", job.String("release_id"))
		if e != nil {
			return e
		}
		if release.Bool("revoked") {
			if _, e = s.DB.Exec(ctx, "UPDATE releases SET state='failed',error='构建期间内容已撤回' WHERE id=?", job.String("release_id")); e != nil {
				return e
			}
			_, e = s.DB.Exec(ctx, "UPDATE jobs SET state='cancelled',lease_owner=NULL WHERE id=?", job.String("id"))
			return e
		}
		if s.CheckBundleScan != nil {
			if scanErr := s.CheckBundleScan(ctx, bundle); scanErr != nil {
				if _, e = s.DB.Exec(ctx, "UPDATE releases SET state='failed',error='文件检查结果已改变，请处理对应素材后重新发布' WHERE id=?", job.String("release_id")); e != nil {
					return e
				}
				_, e = s.DB.Exec(ctx, "UPDATE jobs SET state='failed',lease_owner=NULL,error='文件检查结果已改变' WHERE id=?", job.String("id"))
				return e
			}
		}
		if _, e = s.DB.Exec(ctx, "UPDATE releases SET state='built',artifact_dir=? WHERE id=?", artifact.Directory, job.String("release_id")); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE jobs SET state='succeeded',lease_owner=NULL,error=NULL WHERE id=?", job.String("id")); e != nil {
			return e
		}
		for _, target := range selected {
			deployment, e := database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO deployments(id,release_id,target,generation) VALUES(?,?,?,?)", deployment, job.String("release_id"), target, release.Int("generation")); e != nil {
				return e
			}
		}
		return nil
	})
}
func contains(values []string, key string) bool {
	for _, v := range values {
		if v == key {
			return true
		}
	}
	return false
}
func unavailable() error {
	return apierr.New(409, "PUBLISH_RECONFIRM", "发布授权或任务归属已改变，请重新确认发布")
}

func (s *Service) checkReleaseScan(ctx context.Context, id string) error {
	if s.CheckBundleScan == nil {
		return nil
	}
	row, e := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", id)
	if e != nil {
		return e
	}
	if row == nil {
		return errors.New("release missing")
	}
	raw, e := contracts.DecodeJSON([]byte(row.String("bundle")))
	if e != nil {
		return e
	}
	bundle, ok := raw.(cryptox.OrderedObject)
	if !ok {
		return errors.New("release bundle invalid")
	}
	return s.CheckBundleScan(ctx, bundle)
}

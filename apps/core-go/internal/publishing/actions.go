package publishing

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (s *Service) BundleSelections(ctx context.Context, id string) ([]Selection, error) {
	row, e := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, apierr.New(404, "NOT_FOUND", "发布记录不存在")
	}
	bundle, e := decode([]byte(row.String("bundle")))
	if e != nil {
		return nil, e
	}
	out := []Selection{}
	for _, c := range objects(get(bundle, "contents")) {
		out = append(out, Selection{ID: str(c, "id"), Revision: num(c, "revision")})
	}
	return out, nil
}
func (s *Service) linkGrant(ctx context.Context, actor *security.Principal, releaseID string, targets []string, reason string) error {
	selected, e := s.BundleSelections(ctx, releaseID)
	if e != nil {
		return e
	}
	grant, e := s.CreatePublicationGrant(ctx, actor, selected, targets, reason, nil)
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT OR REPLACE INTO release_review_links VALUES(?,?)", releaseID, grant)
	return e
}
func (s *Service) AuthorizedWithdraw(ctx context.Context, actor *security.Principal, id string, targets []string) (result Object, err error) {
	if _, err = s.Security.Authorize(ctx, actor, "content.override", security.Resource{}); err != nil {
		return nil, err
	}
	if s.Prepare != nil {
		ctx, err = s.Prepare(ctx, nil)
		if err != nil {
			return nil, err
		}
	}
	copy := *s
	copy.Prepare = nil
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Security.Authorize(ctx, actor, "content.override", security.Resource{}); e != nil {
			return e
		}
		var e error
		result, e = copy.Withdraw(ctx, id, targets)
		if e != nil {
			return e
		}
		return s.linkGrant(ctx, actor, str(result, "releaseId"), targets, "")
	})
	return
}
func (s *Service) AuthorizedRollback(ctx context.Context, actor *security.Principal, id string, targets []string, reason string) (result Object, err error) {
	if _, err = s.Security.Authorize(ctx, actor, "content.override", security.Resource{}); err != nil {
		return nil, err
	}
	selected, e := s.BundleSelections(ctx, id)
	if e != nil {
		return nil, e
	}
	if s.Prepare != nil {
		ctx, err = s.Prepare(ctx, selected)
		if err != nil {
			return nil, err
		}
	}
	copy := *s
	copy.Prepare = nil
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Security.Authorize(ctx, actor, "content.override", security.Resource{}); e != nil {
			return e
		}
		grant, e := s.CreatePublicationGrant(ctx, actor, selected, targets, reason, nil)
		if e != nil {
			return e
		}
		result, e = copy.Rollback(ctx, id, targets)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO release_review_links VALUES(?,?)", str(result, "releaseId"), grant)
		return e
	})
	return
}

// RetryRelease is an explicit operator action. Unknown writes and older target
// generations remain fenced; the worker never interprets them as retryable.
func (s *Service) RetryRelease(ctx context.Context, actor *security.Principal, id string, targets []string, reason string, resetBuild func(context.Context, string) error) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT * FROM releases WHERE id=?", id)
		if e != nil {
			return e
		}
		if row == nil {
			return apierr.New(404, "NOT_FOUND", "发布不存在")
		}
		if row.Bool("revoked") {
			return apierr.New(409, "REVOKED_RELEASE", "此发布包含已撤回内容")
		}
		unknown, e := s.DB.One(ctx, "SELECT 1 FROM deployments WHERE release_id=? AND state IN ('unknown','uploading','verifying')", id)
		if e != nil {
			return e
		}
		if unknown != nil {
			return apierr.New(409, "DEPLOYMENT_UNKNOWN", "发布结果仍在核对，不能重复上传")
		}
		if e = s.linkGrant(ctx, actor, id, targets, reason); e != nil {
			return e
		}
		if row.String("state") == "failed" || row.String("state") == "built" && row.String("artifact_dir") == "" {
			if resetBuild != nil {
				if e = resetBuild(ctx, id); e != nil {
					return e
				}
			}
			if _, e = s.DB.Exec(ctx, "UPDATE releases SET state='queued',error=NULL WHERE id=?", id); e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "UPDATE jobs SET state='queued',attempts=0,next_attempt=0,error=NULL WHERE release_id=?", id); e != nil {
				return e
			}
		}
		if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='queued',error=NULL WHERE release_id=? AND state IN ('failed','blocked') AND generation=(SELECT max(generation) FROM deployments d2 WHERE d2.target=deployments.target)", id); e != nil {
			return e
		}
		// Consumer-approved new transfer keys retain every prior execution receipt.
		if _, e = s.DB.Exec(ctx, "DELETE FROM go_upload_tasks WHERE task_key LIKE ? AND executor_task_id IN (SELECT id FROM go_executor_tasks WHERE state IN ('accepted','failed','cancelled','released'))", "provider:"+id+":%"); e != nil {
			return e
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "release.retry", id, database.Now())
		return e
	})
}

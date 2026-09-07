package publishing

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func (s *Service) Invalidate(ctx context.Context, kind, entityID string) error {
	if kind != "content" && kind != "comment" {
		return apierr.New(400, "INVALID_WITHDRAWAL", "撤回类型无效")
	}
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.DB.Exec(ctx, "INSERT OR IGNORE INTO withdrawals VALUES(?,?,?)", kind, entityID, database.Now()); e != nil {
			return e
		}
		rows, e := s.DB.Query(ctx, "SELECT id,bundle FROM releases WHERE revoked=0")
		if e != nil {
			return e
		}
		for _, r := range rows {
			bundle, e := decode([]byte(r.String("bundle")))
			if e != nil {
				return e
			}
			contains := false
			for _, c := range objects(get(bundle, "contents")) {
				if kind == "content" && str(c, "id") == entityID {
					contains = true
				}
				if kind == "comment" {
					for _, comment := range objects(get(get(c, "snapshot"), "comments")) {
						if str(comment, "id") == entityID {
							contains = true
						}
					}
				}
			}
			if !contains {
				continue
			}
			id := r.String("id")
			if _, e = s.DB.Exec(ctx, "UPDATE releases SET revoked=1 WHERE id=?", id); e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, `INSERT OR IGNORE INTO cleanup_jobs(id,deployment_id,release_id,target,updated_at) SELECT lower(hex(randomblob(16))),id,release_id,target,? FROM deployments WHERE release_id=? AND state IN ('succeeded','uploading','verifying','unknown')`, database.Now(), id); e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='blocked',error='内容已撤回，禁止继续部署' WHERE release_id=? AND state='queued'", id); e != nil {
				return e
			}
		}
		return nil
	})
}
func (s *Service) Withdraw(ctx context.Context, id string, targets []string) (result Object, err error) {
	// Any executor preparation precedes the outer transaction, including nested Queue.
	if s.Prepare != nil {
		ctx, err = s.Prepare(ctx, nil)
		if err != nil {
			return nil, err
		}
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Content.Row(ctx, id); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "UPDATE contents SET withdrawn=1,selected_revision=NULL WHERE id=?", id); e != nil {
			return e
		}
		if e := s.Invalidate(ctx, "content", id); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", database.ID(), "content.withdraw", id, database.Now()); e != nil {
			return e
		}
		var e error
		result, e = s.Queue(ctx, nil, targets)
		return e
	})
	return
}
func (s *Service) Rollback(ctx context.Context, releaseID string, targets []string) (result Object, err error) {
	load := func(ctx context.Context) (Object, []Selection, error) {
		row, e := s.DB.One(ctx, "SELECT bundle,revoked FROM releases WHERE id=?", releaseID)
		if e != nil {
			return nil, nil, e
		}
		if row == nil {
			return nil, nil, apierr.New(404, "NOT_FOUND", "发布记录不存在")
		}
		if row.Bool("revoked") {
			return nil, nil, apierr.New(409, "REVOKED_RELEASE", "此版本包含已撤回内容，不能回滚")
		}
		old, e := decode([]byte(row.String("bundle")))
		if e != nil {
			return nil, nil, e
		}
		ss := []Selection{}
		for _, c := range objects(get(old, "contents")) {
			r, e := s.Content.Row(ctx, str(c, "id"))
			if e != nil {
				return nil, nil, e
			}
			if r.Bool("withdrawn") {
				return nil, nil, apierr.New(409, "REVOKED_RELEASE", "此版本包含已撤回内容，不能回滚")
			}
			ss = append(ss, Selection{ID: str(c, "id"), Revision: num(c, "revision")})
		}
		return old, ss, nil
	}
	_, selected, e := load(ctx)
	if e != nil {
		return nil, e
	}
	if s.Prepare != nil {
		ctx, err = s.Prepare(ctx, selected)
		if err != nil {
			return nil, err
		}
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		old, ss, e := load(ctx)
		if e != nil {
			return e
		}
		extensions, _ := get(old, "extensions").(Object)
		if extensions != nil {
			current, e := s.FreezeExtensions(ctx)
			if e != nil {
				return e
			}
			enabled := map[string]bool{}
			for _, p := range objects(get(current, "plugins")) {
				enabled[str(p, "id")] = true
			}
			for _, p := range objects(get(extensions, "plugins")) {
				if !enabled[str(p, "id")] {
					return apierr.New(409, "PLUGIN_DISABLED", "历史版本包含已停用功能，请启用后再恢复")
				}
			}
		}
		if _, e = s.DB.Exec(ctx, "UPDATE contents SET selected_revision=NULL"); e != nil {
			return e
		}
		theme, e := s.PublishingTheme(ctx)
		if e != nil {
			return e
		}
		identity, e := s.Identity(ctx)
		if e != nil {
			return e
		}
		bundle, e := s.MakeBundle(ctx, ss, theme, identity, extensions, extensions == nil)
		if e != nil {
			return e
		}
		result, e = s.Persist(ctx, bundle, targets, true)
		return e
	})
	return
}

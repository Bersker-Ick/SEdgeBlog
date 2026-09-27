package assets

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

func bindingObject(b storage.Binding) cryptox.OrderedObject {
	return cryptox.OrderedObject{{Name: "policyId", Value: b.PolicyID}, {Name: "policyRevision", Value: b.PolicyRevision}, {Name: "driver", Value: b.Driver}, {Name: "identity", Value: b.Identity}}
}
func (s *Service) enqueueVersion(ctx context.Context, p *security.Principal, source database.Row, recipe any, b storage.Binding, policy ScanPolicy) (map[string]any, error) {
	if e := s.Storage.AuthorizeBinding(ctx, p, b, "", false); e != nil {
		return nil, e
	}
	o, e := contracts.ParseObject("ImageRecipeSchema", recipe)
	if e != nil {
		return nil, e
	}
	widths := []int{}
	seen := map[int]bool{}
	for _, v := range contracts.Get(o, "widths").([]any) {
		b, _ := json.Marshal(v)
		var n int
		_ = json.Unmarshal(b, &n)
		if !seen[n] {
			seen[n] = true
			widths = append(widths, n)
		}
	}
	sort.Ints(widths)
	for i := range o {
		if o[i].Name == "widths" {
			values := []any{}
			for _, w := range widths {
				values = append(values, w)
			}
			o[i].Value = values
		}
	}
	processor := s.options.ImageProcessorVersion
	if source.String("kind") != "image" {
		processor = "go-inspect-recipe-2"
	}
	if processor == "" {
		return nil, fail(503, "EXECUTOR_UNAVAILABLE", "此任务的执行服务尚未配置")
	}
	identity, e := cryptox.LegacyJSONHash([]any{source["id"], source["sha256"], o, processor, bindingObject(b)})
	if e != nil {
		return nil, e
	}
	prior, e := s.DB.One(ctx, "SELECT v.id,j.id job_id FROM asset_versions v JOIN asset_jobs j ON j.version_id=v.id WHERE v.identity=?", identity)
	if e != nil {
		return nil, e
	}
	if prior != nil {
		return map[string]any{"versionId": prior["id"], "jobId": prior["job_id"]}, nil
	}
	version, e := database.NewID()
	if e != nil {
		return nil, e
	}
	job, e := database.NewID()
	if e != nil {
		return nil, e
	}
	stamp := s.now()
	encoded, e := cryptox.EncodeLegacyJSON(o)
	if e != nil {
		return nil, e
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO asset_versions VALUES(?,?,?,?,?,'processing',NULL,?,NULL)", version, source["id"], string(encoded), processor, identity, stamp); e != nil {
		return nil, e
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO asset_jobs(id,version_id,actor_id,username,security_version,permissions_version,state,created_at,updated_at) VALUES(?,?,?,?,?,?,'processing',?,?)", job, version, p.AccountID, p.Username, p.SecurityVersion, p.PermissionsVersion, stamp, stamp); e != nil {
		return nil, e
	}
	if e = s.Security.BindAgentJob(ctx, p, "asset", job); e != nil {
		return nil, e
	}
	if e = s.bindStorage(ctx, "version", version, b); e != nil {
		return nil, e
	}
	if e = s.bindScan(ctx, "version", version, policy.Revision); e != nil {
		return nil, e
	}
	return map[string]any{"versionId": version, "jobId": job}, nil
}
func (s *Service) request(ctx context.Context, p *security.Principal, op string, value any, execute func(context.Context) (any, error)) (out any, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "media.write"); e != nil {
			return e
		}
		hash, e := cryptox.LegacyJSONHash(value)
		if e != nil {
			return e
		}
		prior, e := s.DB.One(ctx, "SELECT * FROM asset_requests WHERE actor_id=? AND operation_id=?", p.AccountID, op)
		if e != nil {
			return e
		}
		if prior != nil {
			if prior.String("request_hash") != hash {
				return fail(409, "ASSET_OPERATION_CONFLICT", "此操作已用于其他内容，请重新操作")
			}
			return json.Unmarshal([]byte(prior.String("result")), &out)
		}
		out, e = execute(ctx)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO asset_requests VALUES(?,?,?,?)", p.AccountID, op, hash, jsonText(out))
		return e
	})
	return
}
func (s *Service) CreateVersion(ctx context.Context, p *security.Principal, id string, raw any) (any, error) {
	source, e := s.AuthorizeAsset(ctx, p, id, true)
	if e != nil {
		return nil, e
	}
	o, e := contracts.ParseObject("AssetVersionInputSchema", raw)
	if e != nil {
		return nil, e
	}
	if source.String("kind") != "image" {
		return nil, fail(400, "ASSET_NOT_IMAGE", "只有图片可以编辑版本")
	}
	if source.Bool("animated") {
		return nil, fail(409, "ANIMATION_EDIT_UNAVAILABLE", "动图暂不支持裁剪或旋转，请上传编辑后的文件")
	}
	request := append(cryptox.OrderedObject{{Name: "id", Value: id}}, o...)
	return s.request(ctx, p, contracts.Get(o, "operationId").(string), request, func(ctx context.Context) (any, error) {
		source, e := s.AuthorizeAsset(ctx, p, id, true)
		if e != nil {
			return nil, e
		}
		latest, e := s.DB.One(ctx, "SELECT id FROM asset_versions WHERE source_id=? ORDER BY created_at DESC,rowid DESC LIMIT 1", id)
		if e != nil {
			return nil, e
		}
		var b storage.Binding
		if latest != nil {
			b, e = s.Binding(ctx, "version", latest.String("id"))
		} else {
			b, e = s.Storage.LegacyBinding(ctx)
		}
		if e != nil {
			return nil, e
		}
		policy, e := s.ScanPolicy(ctx)
		if e != nil {
			return nil, e
		}
		return s.enqueueVersion(ctx, p, source, contracts.Get(o, "recipe"), b, policy)
	})
}
func (s *Service) TransferVersion(ctx context.Context, p *security.Principal, id, version string, raw any) (any, error) {
	var input struct {
		OperationID     string `json:"operationId"`
		StoragePolicyID string `json:"storagePolicyId"`
	}
	o, e := parse("AssetTransferInputSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	if _, e = s.AuthorizeAsset(ctx, p, id, true); e != nil {
		return nil, e
	}
	request := append(cryptox.OrderedObject{{Name: "id", Value: id}, {Name: "versionId", Value: version}}, o...)
	return s.request(ctx, p, input.OperationID, request, func(ctx context.Context) (any, error) {
		source, e := s.AuthorizeAsset(ctx, p, id, true)
		if e != nil {
			return nil, e
		}
		from, e := s.DB.One(ctx, "SELECT * FROM asset_versions WHERE id=? AND source_id=? AND state='ready'", version, id)
		if e != nil {
			return nil, e
		}
		if from == nil {
			return nil, fail(409, "ASSET_TRANSFER_SOURCE", "请选择处理完成的素材版本")
		}
		binding, e := s.Storage.Select(ctx, p, input.StoragePolicyID, source.String("kind"), false)
		if e != nil {
			return nil, e
		}
		identity, e := cryptox.LegacyJSONHash([]any{"transfer", version, bindingObject(binding)})
		if e != nil {
			return nil, e
		}
		prior, e := s.DB.One(ctx, "SELECT j.id FROM asset_versions v JOIN asset_jobs j ON j.version_id=v.id WHERE v.identity=?", identity)
		if e != nil {
			return nil, e
		}
		if prior != nil {
			return s.Job(ctx, p, prior.String("id"))
		}
		next, e := database.NewID()
		if e != nil {
			return nil, e
		}
		job, e := database.NewID()
		if e != nil {
			return nil, e
		}
		stamp := s.now()
		if _, e = s.DB.Exec(ctx, "INSERT INTO asset_versions VALUES(?,?,?,?,?,'processing',NULL,?,NULL)", next, id, from["recipe"], from["processor_version"], identity, stamp); e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO asset_jobs(id,version_id,actor_id,username,security_version,permissions_version,state,action,created_at,updated_at) VALUES(?,?,?,?,?,?,'processing','transfer',?,?)", job, next, p.AccountID, p.Username, p.SecurityVersion, p.PermissionsVersion, stamp, stamp); e != nil {
			return nil, e
		}
		if e = s.Security.BindAgentJob(ctx, p, "asset", job); e != nil {
			return nil, e
		}
		if e = s.bindStorage(ctx, "version", next, binding); e != nil {
			return nil, e
		}
		policy, e := s.scanBinding(ctx, "version", version)
		if e != nil {
			return nil, e
		}
		if e = s.bindScan(ctx, "version", next, policy.Revision); e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO asset_transfers VALUES(?,?)", next, version); e != nil {
			return nil, e
		}
		if e = s.audit(ctx, "asset.version.transfer", next); e != nil {
			return nil, e
		}
		return s.Job(ctx, p, job)
	})
}
func (s *Service) Patch(ctx context.Context, p *security.Principal, id string, raw any) (out map[string]any, err error) {
	var input struct {
		BaseRevision  int64   `json:"baseRevision"`
		Name          *string `json:"name"`
		Alt           *string `json:"alt"`
		Group         *string `json:"group"`
		Archived      *bool   `json:"archived"`
		PosterMediaID *string `json:"posterMediaId"`
	}
	o, e := parse("AssetPatchSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		source, e := s.AuthorizeAsset(ctx, p, id, true)
		if e != nil {
			return e
		}
		if source.Int("revision") != input.BaseRevision {
			return fail(409, "ASSET_CONFLICT", "素材已被修改，请刷新后再编辑")
		}
		if input.PosterMediaID != nil && *input.PosterMediaID != "" {
			if _, e = s.Security.Authorize(ctx, p, "media.read", security.Resource{MediaID: *input.PosterMediaID}); e != nil {
				return e
			}
			if _, e = s.Media(ctx, *input.PosterMediaID); e != nil {
				return e
			}
			if source.String("kind") != "video" {
				return fail(400, "ASSET_POSTER", "只有视频可以设置封面")
			}
		}
		name, alt, group, archived, poster := source["name"], source["alt"], source["group_name"], source.Bool("archived"), source["poster_media_id"]
		if input.Name != nil {
			name = *input.Name
		}
		if input.Alt != nil {
			alt = *input.Alt
		}
		if input.Group != nil {
			group = *input.Group
		}
		if input.Archived != nil {
			archived = *input.Archived
		}
		if _, ok := contracts.Map(o)["posterMediaId"]; ok {
			poster = nil
			if input.PosterMediaID != nil {
				poster = *input.PosterMediaID
			}
		}
		if _, e = s.DB.Exec(ctx, "UPDATE asset_sources SET name=?,alt=?,group_name=?,archived=?,poster_media_id=?,revision=revision+1 WHERE id=?", name, alt, group, archived, poster, id); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE media SET name=? WHERE id IN (SELECT media_id FROM asset_versions WHERE source_id=?)", name, id); e != nil {
			return e
		}
		var archivedAt any
		if archived {
			archivedAt = s.now()
		}
		if _, e = s.DB.Exec(ctx, "UPDATE media_details SET alt=?,group_name=?,archived_at=?,revision=revision+1,updated_at=? WHERE media_id IN (SELECT media_id FROM asset_versions WHERE source_id=?)", alt, group, archivedAt, s.now(), id); e != nil {
			return e
		}
		if e = s.audit(ctx, "asset.update", id); e != nil {
			return e
		}
		out, e = s.Get(ctx, p, id)
		return e
	})
	return
}
func (s *Service) Share(ctx context.Context, p *security.Principal, id string, raw any) (out map[string]any, err error) {
	var input struct {
		BaseRevision int64 `json:"baseRevision"`
		Shared       bool  `json:"shared"`
	}
	if _, e := parse("AssetShareInputSchema", raw, &input); e != nil {
		return nil, e
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		source, e := s.AuthorizeAsset(ctx, p, id, true)
		if e != nil {
			return e
		}
		if source.Int("revision") != input.BaseRevision {
			return fail(409, "ASSET_CONFLICT", "素材已被修改，请刷新")
		}
		if _, e = s.DB.Exec(ctx, "UPDATE asset_sources SET shared=?,revision=revision+1 WHERE id=?", input.Shared, id); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE media_ownership SET shared=? WHERE media_id IN (SELECT media_id FROM asset_versions WHERE source_id=?)", input.Shared, id); e != nil {
			return e
		}
		if e = s.audit(ctx, "asset.share", id); e != nil {
			return e
		}
		out, e = s.Get(ctx, p, id)
		return e
	})
	return
}
func (s *Service) Job(ctx context.Context, p *security.Principal, id string) (map[string]any, error) {
	row, e := s.DB.One(ctx, "SELECT j.*,v.source_id FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE j.id=?", id)
	if e != nil {
		return nil, e
	}
	if row == nil {
		return nil, fail(404, "ASSET_JOB_MISSING", "处理记录不存在")
	}
	if _, e = s.AuthorizeAsset(ctx, p, row.String("source_id"), false); e != nil {
		return nil, e
	}
	state := row.String("state")
	return map[string]any{"id": row["id"], "sourceId": row["source_id"], "versionId": row["version_id"], "state": state, "progress": row["progress"], "attempts": row["attempts"], "createdAt": row["created_at"], "error": row["error"], "canRetry": (state == "failed" || state == "scanning") && row["lease_owner"] == nil, "canReconcile": state == "unknown"}, nil
}
func (s *Service) RetryJob(ctx context.Context, p *security.Principal, id string, reconcile bool) (out map[string]any, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		job, e := s.Job(ctx, p, id)
		if e != nil {
			return e
		}
		if _, e = s.AuthorizeAsset(ctx, p, job["sourceId"].(string), true); e != nil {
			return e
		}
		allowed := job["canRetry"] == true
		if reconcile {
			allowed = job["canReconcile"] == true
		}
		if !allowed {
			return fail(409, "ASSET_JOB_STATE", "此任务当前不能执行该操作，请刷新状态")
		}
		action := "process"
		if reconcile {
			action = "reconcile"
		}
		if e = s.Security.BindAgentJob(ctx, p, "asset", id); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE asset_jobs SET state='processing',action=?,error=NULL,actor_id=?,username=?,security_version=?,permissions_version=?,lease_owner=NULL,lease_until=NULL,updated_at=? WHERE id=?", action, p.AccountID, p.Username, p.SecurityVersion, p.PermissionsVersion, s.now(), id); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE asset_versions SET state='processing',error=NULL WHERE id=?", job["versionId"]); e != nil {
			return e
		}
		// A failed/unavailable executor receipt is immutable. Explicit user retry
		// creates a new execution only for that stage; completed stage files remain.
		if !reconcile {
			if _, e = s.DB.Exec(ctx, "DELETE FROM asset_executor_jobs WHERE asset_job_id=? AND (execution_job_id IN (SELECT id FROM go_executor_tasks WHERE state IN ('failed','cancelled')) OR (stage='scan' AND execution_job_id IN (SELECT id FROM go_executor_tasks WHERE state='accepted')))", id); e != nil {
				return e
			}
		}
		out, e = s.Job(ctx, p, id)
		return e
	})
	return
}
func (s *Service) SourceDownload(ctx context.Context, p *security.Principal, id string) (path, name string, size int64, err error) {
	source, e := s.AuthorizeAsset(ctx, p, id, true)
	if e != nil {
		return "", "", 0, e
	}
	if e = s.checkSourceScan(ctx, id); e != nil {
		return "", "", 0, e
	}
	path, e = s.path(source.String("path"))
	if e != nil {
		return "", "", 0, e
	}
	actual, digest, e := DigestFile(path)
	if e != nil {
		return "", "", 0, e
	}
	if _, e = s.AuthorizeAsset(ctx, p, id, true); e != nil {
		return "", "", 0, e
	}
	if actual != source.Int("size") || digest != source.String("sha256") {
		return "", "", 0, fail(409, "ASSET_SOURCE_CHANGED", "原始文件已缺失或改变，请从备份恢复")
	}
	return path, source.String("name"), source.Int("size"), nil
}
func (s *Service) setJobStateIn(ctx context.Context, id, state string, message any, progress int64) error {
	job, e := s.DB.One(ctx, "SELECT version_id FROM asset_jobs WHERE id=?", id)
	if e != nil {
		return e
	}
	if job == nil {
		return fail(404, "ASSET_JOB_MISSING", "处理记录不存在")
	}
	if _, e = s.DB.Exec(ctx, "UPDATE asset_jobs SET state=?,error=?,progress=?,updated_at=? WHERE id=?", state, message, progress, s.now(), id); e != nil {
		return e
	}
	if _, e = s.DB.Exec(ctx, "UPDATE asset_versions SET state=?,error=? WHERE id=?", state, message, job["version_id"]); e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "UPDATE asset_uploads SET state=?,error=? WHERE job_id=?", state, message, id)
	return e
}
func (s *Service) jobActor(ctx context.Context, row database.Row) (*security.Principal, error) {
	p, e := s.Security.ResolveActor(ctx, row.String("username"))
	if e != nil {
		return nil, e
	}
	if p.AccountID != row.String("actor_id") || p.SecurityVersion != row.Int("security_version") || p.PermissionsVersion != row.Int("permissions_version") {
		return nil, fail(401, "ASSET_AUTH_CHANGED", "上传者的账号权限已改变，请由有权人员重新确认")
	}
	p, e = s.Security.RecheckAgentJob(ctx, p, "asset", row.String("id"))
	if e != nil {
		return nil, e
	}
	source, e := s.AuthorizeAsset(ctx, p, row.String("source_id"), true)
	if e != nil {
		return nil, e
	}
	b, e := s.Binding(ctx, "version", row.String("version_id"))
	if e != nil {
		return nil, e
	}
	if e = s.Storage.AuthorizeBinding(ctx, p, b, source.String("kind"), false); e != nil {
		return nil, e
	}
	return p, nil
}
func isLegacyProcessor(version string) bool { return strings.HasPrefix(version, "sharp-") }

func (s *Service) setJobState(ctx context.Context, id, state string, message any, progress int64) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error { return s.setJobStateIn(ctx, id, state, message, progress) })
}

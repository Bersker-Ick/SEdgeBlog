package publishing

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (s *Service) revisionDigest(ctx context.Context, id string, revision int64) (Object, string, error) {
	raw, e := s.Content.Revision(ctx, id, revision)
	if e != nil {
		return nil, "", e
	}
	o, e := decode(raw)
	if e != nil {
		return nil, "", e
	}
	digest, e := cryptox.LegacyJSONHash(o)
	return o, digest, e
}
func (s *Service) visibleReview(ctx context.Context, actor *security.Principal, id string) (database.Row, error) {
	r, e := s.DB.One(ctx, "SELECT * FROM review_requests WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, apierr.New(404, "NOT_FOUND", "投稿不存在")
	}
	_, e = s.Security.Authorize(ctx, actor, "content.read", security.Resource{ContentID: r.String("content_id")})
	return r, e
}
func (s *Service) reviewView(ctx context.Context, r database.Row) (Object, error) {
	content, _, e := s.revisionDigest(ctx, r.String("content_id"), r.Int("revision"))
	if e != nil {
		return nil, e
	}
	return Object{{Name: "id", Value: r["id"]}, {Name: "contentId", Value: r["content_id"]}, {Name: "revision", Value: r["revision"]}, {Name: "title", Value: get(content, "title")}, {Name: "state", Value: r["state"]}, {Name: "submittedBy", Value: r["submitted_by"]}, {Name: "reviewedBy", Value: r["reviewed_by"]}, {Name: "reviewedAt", Value: r["reviewed_at"]}, {Name: "decisionNote", Value: r["decision_note"]}, {Name: "version", Value: r["version"]}, {Name: "createdAt", Value: r["created_at"]}}, nil
}
func (s *Service) operateReview(ctx context.Context, actor *security.Principal, input Object, run func(context.Context) (Object, error)) (result Object, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Security.Authorize(ctx, actor, "content.read", security.Resource{}); e != nil {
			return e
		}
		digest, e := cryptox.LegacyJSONHash(input)
		if e != nil {
			return e
		}
		old, e := s.DB.One(ctx, "SELECT * FROM review_operations WHERE actor_id=? AND operation_id=?", actor.AccountID, str(input, "operationId"))
		if e != nil {
			return e
		}
		if old != nil {
			if old.String("request_hash") != digest {
				return apierr.New(409, "OPERATION_CONFLICT", "同一次操作的内容已改变")
			}
			result, e = decode([]byte(old.String("result")))
			return e
		}
		result, e = run(ctx)
		if e != nil {
			return e
		}
		raw, e := cryptox.EncodeLegacyJSON(result)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO review_operations VALUES(?,?,?,?)", actor.AccountID, str(input, "operationId"), digest, string(raw))
		return e
	})
	return
}
func (s *Service) SubmitReview(ctx context.Context, actor *security.Principal, contentID string, raw any) (Object, error) {
	input, e := contracts.ParseObject("ReviewSubmitInputSchema", raw)
	if e != nil {
		return nil, e
	}
	if _, e = s.Security.Authorize(ctx, actor, "content.write", security.Resource{ContentID: contentID}); e != nil {
		return nil, e
	}
	input = set(input, "contentId", contentID)
	return s.operateReview(ctx, actor, input, func(ctx context.Context) (Object, error) {
		if _, e := s.Security.Authorize(ctx, actor, "content.write", security.Resource{ContentID: contentID}); e != nil {
			return nil, e
		}
		current, e := s.Content.Row(ctx, contentID)
		if e != nil {
			return nil, e
		}
		if current.Bool("withdrawn") || current.Int("revision") != num(input, "revision") {
			return nil, apierr.New(409, "REVISION_CONFLICT", "请先保存并读取当前修订，再提交审核")
		}
		if _, e = s.DB.Exec(ctx, "UPDATE review_requests SET state='superseded',version=version+1 WHERE content_id=? AND state IN ('submitted','approved')", contentID); e != nil {
			return nil, e
		}
		id, e := database.NewID()
		if e != nil {
			return nil, e
		}
		_, digest, e := s.revisionDigest(ctx, contentID, num(input, "revision"))
		if e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO review_requests(id,content_id,revision,content_digest,submitted_by,state,created_at) VALUES(?,?,?,?,?,'submitted',?)", id, contentID, num(input, "revision"), digest, actor.AccountID, database.Now()); e != nil {
			return nil, e
		}
		r, e := s.visibleReview(ctx, actor, id)
		if e != nil {
			return nil, e
		}
		return s.reviewView(ctx, r)
	})
}
func (s *Service) DecideReview(ctx context.Context, actor *security.Principal, id string, raw any) (Object, error) {
	input, e := contracts.ParseObject("ReviewDecisionInputSchema", raw)
	if e != nil {
		return nil, e
	}
	row, e := s.visibleReview(ctx, actor, id)
	if e != nil {
		return nil, e
	}
	if _, e = s.Security.Authorize(ctx, actor, "content.review", security.Resource{ContentID: row.String("content_id")}); e != nil {
		return nil, e
	}
	input = set(input, "id", id)
	return s.operateReview(ctx, actor, input, func(ctx context.Context) (Object, error) {
		current, e := s.visibleReview(ctx, actor, id)
		if e != nil {
			return nil, e
		}
		fresh, e := s.Security.Authorize(ctx, actor, "content.review", security.Resource{ContentID: current.String("content_id")})
		if e != nil {
			return nil, e
		}
		if current.String("state") != "submitted" || current.Int("version") != num(input, "baseVersion") {
			return nil, apierr.New(409, "REVIEW_CHANGED", "投稿状态已改变，请重新读取")
		}
		if current.String("submitted_by") == actor.AccountID {
			return nil, apierr.New(403, "SELF_REVIEW", "不能审核自己提交的稿件，请由其他编辑处理")
		}
		content, e := s.Content.Row(ctx, current.String("content_id"))
		if e != nil {
			return nil, e
		}
		_, digest, e := s.revisionDigest(ctx, current.String("content_id"), current.Int("revision"))
		if e != nil {
			return nil, e
		}
		if content.Bool("withdrawn") || digest != current.String("content_digest") {
			return nil, apierr.New(409, "REVIEW_CHANGED", "稿件已撤回或修订不一致")
		}
		if _, e = s.DB.Exec(ctx, "UPDATE review_requests SET state=?,reviewed_by=?,reviewed_at=?,decision_note=?,reviewer_permissions_version=?,version=version+1 WHERE id=?", str(input, "decision"), actor.AccountID, database.Now(), str(input, "note"), fresh.PermissionsVersion, id); e != nil {
			return nil, e
		}
		r, e := s.visibleReview(ctx, actor, id)
		if e != nil {
			return nil, e
		}
		return s.reviewView(ctx, r)
	})
}
func (s *Service) CommentReview(ctx context.Context, actor *security.Principal, id string, raw any) (Object, error) {
	input, e := contracts.ParseObject("ReviewCommentInputSchema", raw)
	if e != nil {
		return nil, e
	}
	if _, e = s.visibleReview(ctx, actor, id); e != nil {
		return nil, e
	}
	input = set(input, "id", id)
	return s.operateReview(ctx, actor, input, func(ctx context.Context) (Object, error) {
		r, e := s.visibleReview(ctx, actor, id)
		if e != nil {
			return nil, e
		}
		if r.Int("version") != num(input, "baseVersion") {
			return nil, apierr.New(409, "REVIEW_CHANGED", "投稿已更新，请重新读取")
		}
		cid, e := database.NewID()
		if e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO review_comments VALUES(?,?,?,?,?)", cid, id, actor.AccountID, str(input, "body"), database.Now()); e != nil {
			return nil, e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE review_requests SET version=version+1 WHERE id=?", id); e != nil {
			return nil, e
		}
		return Object{{Name: "id", Value: cid}}, nil
	})
}
func (s *Service) CancelReview(ctx context.Context, actor *security.Principal, id string, raw any) (Object, error) {
	input, e := contracts.ParseObject("ReviewCancelInputSchema", raw)
	if e != nil {
		return nil, e
	}
	r, e := s.visibleReview(ctx, actor, id)
	if e != nil {
		return nil, e
	}
	can, e := s.Security.Can(ctx, actor, "content.review", security.Resource{})
	if e != nil {
		return nil, e
	}
	if r.String("submitted_by") != actor.AccountID && !can {
		return nil, apierr.New(403, "FORBIDDEN", "只能撤销自己的投稿")
	}
	input = set(input, "id", id)
	return s.operateReview(ctx, actor, input, func(ctx context.Context) (Object, error) {
		r, e := s.visibleReview(ctx, actor, id)
		if e != nil {
			return nil, e
		}
		can, e := s.Security.Can(ctx, actor, "content.review", security.Resource{})
		if e != nil {
			return nil, e
		}
		if r.String("submitted_by") != actor.AccountID && !can {
			return nil, apierr.New(403, "FORBIDDEN", "只能撤销自己的投稿")
		}
		if r.Int("version") != num(input, "baseVersion") || (r.String("state") != "submitted" && r.String("state") != "approved") {
			return nil, apierr.New(409, "REVIEW_CHANGED", "此投稿无法撤销")
		}
		if _, e = s.DB.Exec(ctx, "UPDATE review_requests SET state='cancelled',version=version+1 WHERE id=?", id); e != nil {
			return nil, e
		}
		r, e = s.visibleReview(ctx, actor, id)
		if e != nil {
			return nil, e
		}
		return s.reviewView(ctx, r)
	})
}
func (s *Service) CreatePublicationGrant(ctx context.Context, actor *security.Principal, selections []Selection, targets []string, reason string, explicit map[string]bool) (id string, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		fresh, e := s.Security.Authorize(ctx, actor, "content.publish", security.Resource{})
		if e != nil {
			return e
		}
		links := []Object{}
		for _, selection := range selections {
			if _, e = s.Security.Authorize(ctx, actor, "content.publish", security.Resource{ContentID: selection.ID}); e != nil {
				return e
			}
			current, e := s.Content.Row(ctx, selection.ID)
			if e != nil {
				return e
			}
			if current.Bool("withdrawn") {
				return apierr.New(409, "WITHDRAWN", "内容已撤回")
			}
			_, digest, e := s.revisionDigest(ctx, selection.ID, selection.Revision)
			if e != nil {
				return e
			}
			item := Object{{Name: "id", Value: selection.ID}, {Name: "revision", Value: selection.Revision}, {Name: "digest", Value: digest}, {Name: "reviewId", Value: nil}}
			if explicit != nil && !explicit[selection.ID] && len(targets) > 0 {
				sources := []Object{}
				for _, target := range targets {
					source, e := s.DB.One(ctx, "SELECT r.id FROM releases r JOIN json_each(r.bundle,'$.contents') c WHERE r.id=(SELECT d.release_id FROM deployments d WHERE d.target=? AND d.state='succeeded' ORDER BY d.generation DESC LIMIT 1) AND r.revoked=0 AND json_extract(c.value,'$.id')=? AND json_extract(c.value,'$.revision')=?", target, selection.ID, selection.Revision)
					if e != nil {
						return e
					}
					if source != nil {
						sources = append(sources, Object{{Name: "target", Value: target}, {Name: "releaseId", Value: source.String("id")}})
					}
				}
				if len(sources) == len(targets) {
					links = append(links, set(item, "sources", array(sources)))
					continue
				}
			}
			review, e := s.DB.One(ctx, "SELECT r.* FROM review_requests r JOIN account_profiles p ON p.account_id=r.reviewed_by WHERE r.content_id=? AND r.revision=? AND r.content_digest=? AND r.state='approved' AND p.status='active' AND p.role IN ('owner','admin','editor') AND r.reviewer_permissions_version=p.permissions_version", selection.ID, selection.Revision, digest)
			if e != nil {
				return e
			}
			override, e := s.Security.Can(ctx, actor, "content.override", security.Resource{})
			if e != nil {
				return e
			}
			if review == nil && !override {
				return apierr.New(403, "APPROVAL_REQUIRED", "此修订尚未通过审核")
			}
			if review == nil {
				history, e := s.DB.One(ctx, "SELECT 1 FROM review_requests WHERE content_id=?", selection.ID)
				if e != nil {
					return e
				}
				if history != nil && strings.TrimSpace(reason) == "" {
					return apierr.New(400, "OVERRIDE_REASON_REQUIRED", "请填写跳过本次审核的发布原因")
				}
			} else {
				item = set(item, "reviewId", review.String("id"))
			}
			links = append(links, item)
		}
		id, e = database.NewID()
		if e != nil {
			return e
		}
		selectionsJSON, e := json.Marshal(selections)
		if e != nil {
			return e
		}
		if targets == nil {
			targets = []string{}
		}
		targetsJSON, e := json.Marshal(targets)
		if e != nil {
			return e
		}
		linksJSON, e := cryptox.EncodeLegacyJSON(array(links))
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO publication_grants VALUES(?,?,?,?,?,?,?,?,?,'active',?)", id, actor.AccountID, actor.Username, fresh.SecurityVersion, fresh.PermissionsVersion, string(selectionsJSON), string(targetsJSON), string(linksJSON), reason, database.Now())
		if e != nil {
			return e
		}
		return s.Security.BindAgentJob(ctx, fresh, "publication", id)
	})
	return
}
func reconfirm(message string) error { return apierr.New(409, "PUBLISH_RECONFIRM", message) }
func (s *Service) ValidateGrant(ctx context.Context, id string) (database.Row, error) {
	grant, e := s.DB.One(ctx, "SELECT * FROM publication_grants WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if grant == nil || grant.String("state") != "active" {
		return nil, reconfirm("发布授权已失效，请重新确认发布")
	}
	actor, e := s.Security.ResolveActor(ctx, grant.String("username"))
	if e != nil {
		return nil, e
	}
	if actor.AccountID != grant.String("actor_id") || actor.SecurityVersion != grant.Int("security_version") || actor.PermissionsVersion != grant.Int("permissions_version") {
		return nil, reconfirm("发起人权限已变更，请重新确认发布")
	}
	actor, e = s.Security.RecheckAgentJob(ctx, actor, "publication", id)
	if e != nil {
		return nil, e
	}
	if _, e = s.Security.Authorize(ctx, actor, "content.publish", security.Resource{}); e != nil {
		return nil, e
	}
	raw, e := contracts.DecodeJSON([]byte(grant.String("review_links")))
	if e != nil {
		return nil, e
	}
	for _, item := range objects(raw) {
		current, e := s.Content.Row(ctx, str(item, "id"))
		if e != nil {
			return nil, e
		}
		_, digest, e := s.revisionDigest(ctx, str(item, "id"), num(item, "revision"))
		if e != nil {
			return nil, e
		}
		if current.Bool("withdrawn") || digest != str(item, "digest") {
			return nil, reconfirm("内容已变更，请重新确认发布")
		}
		if reviewID := str(item, "reviewId"); reviewID != "" {
			review, e := s.DB.One(ctx, "SELECT * FROM review_requests WHERE id=?", reviewID)
			if e != nil {
				return nil, e
			}
			if review == nil || review.String("state") != "approved" || review.String("content_digest") != digest {
				return nil, reconfirm("审核批准已失效，请重新确认发布")
			}
			reviewer, e := s.DB.One(ctx, "SELECT role,status,permissions_version FROM account_profiles WHERE account_id=?", review.String("reviewed_by"))
			if e != nil {
				return nil, e
			}
			if reviewer == nil || reviewer.String("status") != "active" || review.Int("reviewer_permissions_version") != reviewer.Int("permissions_version") || (reviewer.String("role") != "owner" && reviewer.String("role") != "admin" && reviewer.String("role") != "editor") {
				return nil, reconfirm("审核人权限已改变，请重新审核")
			}
		} else if sources := objects(get(item, "sources")); len(sources) > 0 {
			for _, source := range sources {
				deployed, e := s.DB.One(ctx, "SELECT r.bundle FROM releases r JOIN deployments d ON d.release_id=r.id WHERE r.id=? AND d.target=? AND d.state='succeeded' AND r.revoked=0", str(source, "releaseId"), str(source, "target"))
				if e != nil {
					return nil, e
				}
				if deployed == nil {
					return nil, reconfirm("继承内容的部署来源已失效")
				}
				bundle, e := decode([]byte(deployed.String("bundle")))
				if e != nil {
					return nil, e
				}
				if !hasRevision(objects(get(bundle, "contents")), str(item, "id"), num(item, "revision")) {
					return nil, reconfirm("继承内容的部署来源已失效")
				}
			}
			var requested []string
			if e = json.Unmarshal([]byte(grant.String("targets")), &requested); e != nil {
				return nil, e
			}
			if len(sources) != len(requested) {
				return nil, reconfirm("发布目标与继承来源不一致")
			}
			for _, target := range requested {
				found := false
				for _, source := range sources {
					if str(source, "target") == target {
						found = true
					}
				}
				if !found {
					return nil, reconfirm("发布目标与继承来源不一致")
				}
			}
		} else {
			if _, e = s.Security.Authorize(ctx, actor, "content.override", security.Resource{}); e != nil {
				return nil, e
			}
		}
	}
	return grant, nil
}
func hasRevision(contents []Object, id string, revision int64) bool {
	for _, c := range contents {
		if str(c, "id") == id && num(c, "revision") == revision {
			return true
		}
	}
	return false
}
func (s *Service) QueueAuthorizedRelease(ctx context.Context, actor *security.Principal, selections []Selection, targets []string, reason string) (result Object, err error) {
	prepared := *s
	if s.Prepare != nil {
		ctx, err = s.Prepare(ctx, selections)
		if err != nil {
			return nil, err
		}
		prepared.Prepare = nil
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		selected, e := s.Selected(ctx, selections)
		if e != nil {
			return e
		}
		all := []Selection{}
		explicit := map[string]bool{}
		for _, c := range selected {
			all = append(all, Selection{ID: str(c, "id"), Revision: num(c, "revision")})
		}
		for _, selection := range selections {
			explicit[selection.ID] = true
		}
		grant, e := s.CreatePublicationGrant(ctx, actor, all, targets, reason, explicit)
		if e != nil {
			return e
		}
		if _, e = s.ValidateGrant(ctx, grant); e != nil {
			return e
		}
		result, e = prepared.Queue(ctx, selections, targets)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO release_review_links VALUES(?,?)", str(result, "releaseId"), grant)
		return e
	})
	return
}
func (s *Service) QueueServiceRefresh(ctx context.Context, targets []string) (results []Object, err error) {
	results = []Object{}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		order := []string{}
		grouped := map[string][]string{}
		for _, target := range targets {
			source, e := s.DB.One(ctx, "SELECT r.id FROM releases r JOIN deployments d ON d.release_id=r.id WHERE d.target=? AND d.state='succeeded' ORDER BY r.generation DESC LIMIT 1", target)
			if e != nil {
				return e
			}
			if source != nil {
				id := source.String("id")
				if _, ok := grouped[id]; !ok {
					order = append(order, id)
				}
				grouped[id] = append(grouped[id], target)
			}
		}
		for _, sourceID := range order {
			row, e := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", sourceID)
			if e != nil {
				return e
			}
			bundle, e := decode([]byte(row.String("bundle")))
			if e != nil {
				return e
			}
			identity, e := s.Identity(ctx)
			if e != nil {
				return e
			}
			for _, f := range identity {
				bundle = set(bundle, f.Name, f.Value)
			}
			contents := []Object{}
			for _, c := range objects(get(bundle, "contents")) {
				current, e := s.Content.Row(ctx, str(c, "id"))
				if e != nil {
					return e
				}
				if current.Bool("withdrawn") {
					continue
				}
				snapshot, e := s.Content.Snapshot(ctx, str(c, "id"))
				if e != nil {
					return e
				}
				value, e := obj(snapshot)
				if e != nil {
					return e
				}
				contents = append(contents, set(c, "snapshot", value))
			}
			bundle = set(bundle, "contents", array(contents))
			extensions, ok := get(bundle, "extensions").(Object)
			if ok {
				for _, p := range objects(get(extensions, "plugins")) {
					if str(p, "id") == "feeds" {
						if s.FreezeExtensions == nil {
							return apierr.New(503, "PUBLISHING_UNAVAILABLE", "扩展快照暂不可用")
						}
						current, e := s.FreezeExtensions(ctx)
						if e != nil {
							return e
						}
						extensions = set(extensions, "feeds", get(current, "feeds"))
						bundle = set(bundle, "extensions", extensions)
						break
					}
				}
			}
			result, e := s.Persist(ctx, bundle, grouped[sourceID], false)
			if e != nil {
				return e
			}
			for _, target := range grouped[sourceID] {
				if _, e = s.DB.Exec(ctx, "INSERT INTO service_release_sources VALUES(?,?,?)", str(result, "releaseId"), target, sourceID); e != nil {
					return e
				}
			}
			results = append(results, result)
		}
		_, e := s.DB.Exec(ctx, "DELETE FROM snapshot_dirty")
		return e
	})
	return
}
func (s *Service) ValidateReleaseGrant(ctx context.Context, releaseID string) error {
	link, e := s.DB.One(ctx, "SELECT grant_id FROM release_review_links WHERE release_id=?", releaseID)
	if e != nil {
		return e
	}
	if link != nil {
		grant, e := s.ValidateGrant(ctx, link.String("grant_id"))
		if e != nil {
			return e
		}
		raw, e := contracts.DecodeJSON([]byte(grant.String("review_links")))
		if e != nil {
			return e
		}
		links := objects(raw)
		release, e := s.DB.One(ctx, "SELECT bundle FROM releases WHERE id=?", releaseID)
		if e != nil {
			return e
		}
		if release == nil {
			return reconfirm("发布包不存在，请重新确认发布")
		}
		bundle, e := decode([]byte(release.String("bundle")))
		if e != nil {
			return e
		}
		for _, c := range objects(get(bundle, "contents")) {
			_, digest, e := s.revisionDigest(ctx, str(c, "id"), num(c, "revision"))
			if e != nil {
				return e
			}
			found := false
			for _, item := range links {
				if str(item, "id") == str(c, "id") && num(item, "revision") == num(c, "revision") && str(item, "digest") == digest {
					found = true
				}
			}
			if !found {
				return reconfirm("发布包包含未获授权的修订，请重新确认发布")
			}
		}
		return nil
	}
	service, e := s.DB.One(ctx, "SELECT 1 FROM service_release_sources WHERE release_id=?", releaseID)
	if e != nil {
		return e
	}
	release, e := s.DB.One(ctx, "SELECT bundle,targets FROM releases WHERE id=?", releaseID)
	if e != nil {
		return e
	}
	if release == nil {
		return nil
	}
	bundle, e := decode([]byte(release.String("bundle")))
	if e != nil {
		return e
	}
	contents := objects(get(bundle, "contents"))
	if service != nil {
		var targets []string
		if e = json.Unmarshal([]byte(release.String("targets")), &targets); e != nil {
			return e
		}
		for _, target := range targets {
			source, e := s.DB.One(ctx, "SELECT r.bundle FROM service_release_sources s JOIN releases r ON r.id=s.source_release_id JOIN deployments d ON d.release_id=r.id AND d.target=s.target WHERE s.release_id=? AND s.target=? AND d.state='succeeded'", releaseID, target)
			if e != nil {
				return e
			}
			if source == nil {
				return reconfirm("已部署来源不可用，请重新确认发布")
			}
			original, e := decode([]byte(source.String("bundle")))
			if e != nil {
				return e
			}
			for _, c := range contents {
				current, e := s.Content.Row(ctx, str(c, "id"))
				if e != nil {
					return e
				}
				if current.Bool("withdrawn") || !hasRevision(objects(get(original, "contents")), str(c, "id"), num(c, "revision")) {
					return reconfirm("自动快照包含未部署修订")
				}
			}
		}
		return nil
	}
	for _, c := range contents {
		current, e := s.Content.Row(ctx, str(c, "id"))
		if e != nil {
			return e
		}
		if current.Bool("withdrawn") || current.Int("selected_revision") != num(c, "revision") {
			return reconfirm("历史发布需要重新确认选定修订")
		}
	}
	return nil
}
func (s *Service) ResetReviewsAfterRestore(ctx context.Context) error {
	_, e := s.DB.Exec(ctx, "UPDATE review_requests SET state='changes_requested',decision_note='备份恢复后需要重新审核',version=version+1 WHERE state IN ('submitted','approved'); UPDATE publication_grants SET state='revoked'; DELETE FROM review_operations; UPDATE deployments SET state='blocked',error='备份恢复后需要重新确认发布' WHERE state='queued'; UPDATE releases SET state='failed',error='备份恢复后需要重新确认发布' WHERE state IN ('queued','building') AND id IN (SELECT release_id FROM jobs WHERE state IN ('queued','running')); UPDATE jobs SET state='failed',lease_owner=NULL,lease_until=NULL WHERE state IN ('queued','running'); DELETE FROM service_release_sources;")
	return e
}
func (s *Service) RegisterReviewRoutes(register func(string, bool, func(*http.Request) (any, int, error))) {
	read := func(r *http.Request) (any, error) {
		raw, e := io.ReadAll(io.LimitReader(r.Body, 65537))
		if e != nil {
			return nil, e
		}
		if len(raw) > 65536 {
			return nil, apierr.New(413, "TOO_LARGE", "请求内容过大")
		}
		return contracts.DecodeJSON(raw)
	}
	register("GET /api/admin/reviews", true, func(r *http.Request) (any, int, error) {
		actor := security.FromContext(r.Context())
		if _, e := s.Security.Authorize(r.Context(), actor, "content.read", security.Resource{}); e != nil {
			return nil, 0, e
		}
		rows, e := s.DB.Query(r.Context(), "SELECT * FROM review_requests ORDER BY created_at DESC LIMIT 500")
		if e != nil {
			return nil, 0, e
		}
		out := []Object{}
		for _, row := range rows {
			can, e := s.Security.Can(r.Context(), actor, "content.read", security.Resource{ContentID: row.String("content_id")})
			if e != nil {
				return nil, 0, e
			}
			if can {
				v, e := s.reviewView(r.Context(), row)
				if e != nil {
					return nil, 0, e
				}
				out = append(out, v)
			}
		}
		return contracts.Plain(array(out)), 200, nil
	})
	register("GET /api/admin/reviews/{id}", true, func(r *http.Request) (any, int, error) {
		row, e := s.visibleReview(r.Context(), security.FromContext(r.Context()), r.PathValue("id"))
		if e != nil {
			return nil, 0, e
		}
		view, e := s.reviewView(r.Context(), row)
		if e != nil {
			return nil, 0, e
		}
		revision, _, e := s.revisionDigest(r.Context(), row.String("content_id"), row.Int("revision"))
		if e != nil {
			return nil, 0, e
		}
		comments, e := s.DB.Query(r.Context(), "SELECT id,actor_id actorId,body,created_at createdAt FROM review_comments WHERE request_id=? ORDER BY created_at", row.String("id"))
		if e != nil {
			return nil, 0, e
		}
		view = set(view, "content", revision)
		out := contracts.Plain(view).(map[string]any)
		out["comments"] = comments
		return out, 200, nil
	})
	register("POST /api/admin/contents/{id}/reviews", true, func(r *http.Request) (any, int, error) {
		v, e := read(r)
		if e != nil {
			return nil, 0, e
		}
		out, e := s.SubmitReview(r.Context(), security.FromContext(r.Context()), r.PathValue("id"), v)
		return contracts.Plain(out), 201, e
	})
	for _, action := range []string{"decision", "comments", "cancel"} {
		register("POST /api/admin/reviews/{id}/"+action, true, func(r *http.Request) (any, int, error) {
			v, e := read(r)
			if e != nil {
				return nil, 0, e
			}
			actor := security.FromContext(r.Context())
			var out Object
			switch action {
			case "decision":
				out, e = s.DecideReview(r.Context(), actor, r.PathValue("id"), v)
			case "comments":
				out, e = s.CommentReview(r.Context(), actor, r.PathValue("id"), v)
			case "cancel":
				out, e = s.CancelReview(r.Context(), actor, r.PathValue("id"), v)
			}
			return contracts.Plain(out), 200, e
		})
	}
}

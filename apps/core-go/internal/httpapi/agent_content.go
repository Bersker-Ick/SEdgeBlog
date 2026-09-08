package httpapi

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/agentapi"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (a *App) agentContentFilter(ctx context.Context, p *security.Principal, alias string) (string, []any, error) {
	raw, e := a.Security.AgentGrantFor(ctx, p)
	if e != nil {
		return "", nil, e
	}
	g := raw.(*security.AgentGrant)
	filter := "1=1"
	args := []any{}
	if p.Role == "author" || g.ContentScope == "own" {
		filter += " AND EXISTS(SELECT 1 FROM content_ownership co WHERE co.content_id=" + alias + ".id AND co.account_id=?)"
		args = append(args, p.AccountID)
	}
	if g.ContentScope == "selected" {
		if len(g.ContentIDs) == 0 {
			return "0=1", nil, nil
		}
		filter += " AND " + alias + ".id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(g.ContentIDs)), ",") + ")"
		for _, id := range g.ContentIDs {
			args = append(args, id)
		}
	}
	return filter, args, nil
}
func agentNum(m map[string]any, k string) int64 { return content.Number(m[k]) }

// Body offsets count Unicode code points so a page never splits UTF-8 text.
func agentBodyPage(v map[string]any, m map[string]any) map[string]any {
	chars := []rune(agentapi.String(v, "body"))
	offset, limit := int(agentNum(m, "bodyOffset")), int(agentNum(m, "bodyLimit"))
	if limit < 1 || limit > 16384 {
		limit = 8192
	}
	if offset > len(chars) {
		offset = len(chars)
	}
	end := min(offset+limit, len(chars))
	v["body"] = string(chars[offset:end])
	var next any
	if end < len(chars) {
		next = end
	}
	return map[string]any{"offset": offset, "length": end - offset, "total": len(chars), "nextOffset": next, "truncated": offset != 0 || end < len(chars), "unit": "unicode-code-points"}
}
func (a *App) agentReadContent(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
	id := agentapi.String(m, "id")
	if _, e := a.Security.Authorize(ctx, p, "content.read", security.Resource{ContentID: id}); e != nil {
		return nil, e
	}
	item, e := a.Content.Get(ctx, id)
	if e != nil {
		return nil, e
	}
	if n := agentNum(m, "revision"); n > 0 {
		item.Content, e = a.Content.Revision(ctx, id, n)
		item.Revision = n
		if e != nil {
			return nil, e
		}
	}
	var v map[string]any
	if e = json.Unmarshal(item.Content, &v); e != nil {
		return nil, e
	}
	if m["includeBody"] != true {
		delete(v, "body")
	} else {
		page := agentBodyPage(v, m)
		item.Content = agentJSON(v)
		raw, _ := json.Marshal(item)
		var result map[string]any
		_ = json.Unmarshal(raw, &result)
		result["bodyPage"] = page
		return result, nil
	}
	item.Content = agentJSON(v)
	return item, nil
}
func (a *App) registerAgentContent() {
	a.Agents.Bind("content.search", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		filter, args, e := a.agentContentFilter(ctx, p, "c")
		if e != nil {
			return nil, e
		}
		filter += " AND (instr(lower(c.path),lower(?))>0 OR instr(lower(json_extract(r.value,'$.title')),lower(?))>0)"
		args = append(args, m["query"], m["query"])
		from := " FROM contents c JOIN revisions r ON r.content_id=c.id AND r.revision=c.revision WHERE " + filter
		count, e := a.DB.One(ctx, "SELECT count(*) total"+from, args...)
		if e != nil {
			return nil, e
		}
		page, size := agentNum(m, "page"), agentNum(m, "pageSize")
		args = append(args, size, (page-1)*size)
		rows, e := a.DB.Query(ctx, "SELECT c.id,c.path,c.revision,c.selected_revision,c.withdrawn,c.updated_at,json_extract(r.value,'$.title') title,json_extract(r.value,'$.kind') kind"+from+" ORDER BY c.updated_at DESC,c.id LIMIT ? OFFSET ?", args...)
		if rows == nil {
			rows = []database.Row{}
		}
		return map[string]any{"items": rows, "total": count.Int("total"), "page": page, "pageSize": size}, e
	}})
	a.Agents.Bind("content.get", agentapi.Binding{Run: a.agentReadContent})
	a.Agents.Bind("content.compare", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		if _, e := a.Security.Authorize(ctx, p, "content.read", security.Resource{ContentID: id}); e != nil {
			return nil, e
		}
		before, e := a.Content.Revision(ctx, id, agentNum(m, "fromRevision"))
		if e != nil {
			return nil, e
		}
		after, e := a.Content.Revision(ctx, id, agentNum(m, "toRevision"))
		if e != nil {
			return nil, e
		}
		var beforeValue, afterValue map[string]any
		if e = json.Unmarshal(before, &beforeValue); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(after, &afterValue); e != nil {
			return nil, e
		}
		beforePage, afterPage := agentBodyPage(beforeValue, m), agentBodyPage(afterValue, m)
		return map[string]any{"id": id, "fromRevision": m["fromRevision"], "toRevision": m["toRevision"], "before": beforeValue, "after": afterValue, "beforeBodyPage": beforePage, "afterBodyPage": afterPage}, nil
	}})
	a.Agents.Bind("content.save", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		g, e := a.Security.AgentGrantFor(ctx, p)
		if e != nil {
			return nil, e
		}
		if g.(*security.AgentGrant).ContentScope == "selected" && agentapi.String(m, "contentId") == "" {
			return nil, apierr.New(403, "CONTENT_SCOPE", "此次授权只允许修改选定内容")
		}
		if agentapi.String(m, "contentId") != "" && agentNum(agentapi.Object(m["content"]), "baseRevision") < 1 {
			return nil, apierr.New(400, "BASE_REVISION_REQUIRED", "更新草稿必须提供读取到的修订号")
		}
		return a.Writing.Save(ctx, p, m)
	}})
	a.Agents.Bind("content.preview", agentapi.Binding{External: true, Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		id := agentapi.String(m, "id")
		if _, e := a.Security.Authorize(ctx, p, "content.read", security.Resource{ContentID: id}); e != nil {
			return nil, e
		}
		raw, e := a.Content.Revision(ctx, id, agentNum(m, "revision"))
		if e != nil {
			return nil, e
		}
		var v map[string]any
		if e = json.Unmarshal(raw, &v); e != nil {
			return nil, e
		}
		r, e := a.renderPreview(ctx, p, map[string]any{"body": v["body"], "format": v["format"]})
		return r.Data, e
	}})
	a.Agents.Bind("templates.save", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		template := agentapi.Object(m["template"])
		id := agentapi.String(m, "id")
		if id == "" {
			template["operationId"] = m["operationId"]
			return a.Writing.CreateTemplate(ctx, p, template)
		}
		if agentNum(m, "baseRevision") < 1 {
			return nil, apierr.New(400, "BASE_REVISION_REQUIRED", "更新模板必须提供当前修订")
		}
		template["baseRevision"] = m["baseRevision"]
		return a.Writing.UpdateTemplate(ctx, p, id, template)
	}})
	a.Agents.Bind("templates.list", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, _ map[string]any) (any, error) {
		return a.Writing.ListTemplates(ctx, p)
	}})
	a.Agents.Bind("reviews.submit", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Publishing.SubmitReview(ctx, p, agentapi.String(m, "id"), map[string]any{"operationId": m["operationId"], "revision": m["revision"]})
	}})
	a.Agents.Bind("reviews.list", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		filter, args, e := a.agentContentFilter(ctx, p, "c")
		if e != nil {
			return nil, e
		}
		from := " FROM review_requests rr JOIN contents c ON c.id=rr.content_id WHERE " + filter
		count, e := a.DB.One(ctx, "SELECT count(*) total"+from, args...)
		if e != nil {
			return nil, e
		}
		args = append(args, m["pageSize"], (agentNum(m, "page")-1)*agentNum(m, "pageSize"))
		rows, e := a.DB.Query(ctx, "SELECT rr.id,rr.content_id,rr.revision,rr.state,rr.version,rr.created_at,rr.decision_note"+from+" ORDER BY rr.created_at DESC,rr.id LIMIT ? OFFSET ?", args...)
		if rows == nil {
			rows = []database.Row{}
		}
		return map[string]any{"items": rows, "total": count.Int("total"), "page": m["page"], "pageSize": m["pageSize"]}, e
	}})
	a.Agents.Bind("reviews.decide", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Publishing.DecideReview(ctx, p, agentapi.String(m, "id"), map[string]any{"operationId": m["operationId"], "baseVersion": m["baseVersion"], "decision": m["decision"], "note": m["note"]})
	}, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		r, e := a.DB.One(ctx, "SELECT content_id,revision,state,version FROM review_requests WHERE id=?", m["id"])
		if e != nil {
			return nil, e
		}
		if r == nil {
			return nil, apierr.New(404, "REVIEW_MISSING", "投稿不存在")
		}
		if _, e = a.Security.Authorize(ctx, p, "content.review", security.Resource{ContentID: r.String("content_id")}); e != nil {
			return nil, e
		}
		return r, nil
	}, Summary: func(m map[string]any) (string, []agentapi.Change) {
		return "审核指定投稿修订", []agentapi.Change{{Label: "审核决定", Before: "submitted", After: m["decision"]}, {Label: "审核意见", Before: "", After: m["note"]}}
	}})
	a.Agents.Bind("content.batch.plan", agentapi.Binding{Run: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		return a.Writing.Batch(ctx, p, m["batch"])
	}, Fingerprint: func(ctx context.Context, p *security.Principal, m map[string]any) (any, error) {
		batch := agentapi.Object(m["batch"])
		if batch["action"] != "update" {
			return nil, apierr.New(400, "USE_RELEASE_CANDIDATE", "发布请先构建发布候选")
		}
		selections, _ := batch["selections"].([]any)
		if _, e := a.Security.Authorize(ctx, p, "content.write", security.Resource{BatchItems: int64(len(selections))}); e != nil {
			return nil, e
		}
		rows := []any{}
		for _, v := range selections {
			sel := agentapi.Object(v)
			id := agentapi.String(sel, "id")
			if _, e := a.Security.Authorize(ctx, p, "content.write", security.Resource{ContentID: id}); e != nil {
				return nil, e
			}
			r, e := a.Content.Row(ctx, id)
			if e != nil {
				return nil, e
			}
			if r.Int("revision") != agentNum(sel, "revision") {
				return nil, apierr.New(409, "REVISION_CONFLICT", "草稿已变化")
			}
			rows = append(rows, r)
		}
		return rows, nil
	}, Summary: func(m map[string]any) (string, []agentapi.Change) {
		batch := agentapi.Object(m["batch"])
		return "批量更新选定草稿", []agentapi.Change{{Label: "内容与修订", Before: batch["selections"], After: batch["patch"]}}
	}})
}

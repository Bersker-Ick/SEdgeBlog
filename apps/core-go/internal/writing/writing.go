// Package writing keeps idempotent editor operations and template permissions
// in the same SQLite transaction as content revisions and ownership.
package writing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"unicode/utf16"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Selection struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}
type Service struct {
	DB             *database.Store
	Security       *security.Service
	Content        *content.Service
	Targets        func(context.Context) ([]string, error)
	QueueRelease   func(context.Context, *security.Principal, []Selection, []string, string) (any, error)
	PreparePublish func(context.Context, []Selection) (context.Context, error)
}

func text(v any, key string) string {
	switch s := contracts.Get(v, key).(type) {
	case string:
		return s
	case cryptox.JSString:
		return string(utf16.Decode(s))
	}
	return ""
}
func integer(v any, key string) int64 { return content.Number(contracts.Get(v, key)) }
func boolean(v any, key string) bool  { b, _ := contracts.Get(v, key).(bool); return b }
func remove(object cryptox.OrderedObject, key string) cryptox.OrderedObject {
	out := cryptox.OrderedObject{}
	for _, f := range object {
		if f.Name != key {
			out = append(out, f)
		}
	}
	return out
}
func set(object cryptox.OrderedObject, key string, value any) cryptox.OrderedObject {
	out := append(cryptox.OrderedObject{}, object...)
	for i := range out {
		if out[i].Name == key {
			out[i].Value = value
			return out
		}
	}
	return append(out, cryptox.Field{Name: key, Value: value})
}
func marshal(value any) (json.RawMessage, error) {
	if v, ok := value.(cryptox.OrderedObject); ok {
		return cryptox.EncodeLegacyJSON(v)
	}
	if v, ok := value.(json.RawMessage); ok {
		return v, nil
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
func (s *Service) ready() error {
	if s.DB == nil || s.Security == nil || s.Content == nil {
		return errors.New("writing service requires database, security and content")
	}
	return nil
}

func (s *Service) authorizeResult(ctx context.Context, p *security.Principal, result json.RawMessage) error {
	value, err := contracts.DecodeJSON(result)
	if err != nil {
		return err
	}
	if id := text(value, "id"); id != "" {
		if _, err = s.Security.Authorize(ctx, p, "content.read", security.Resource{ContentID: id}); err != nil {
			return err
		}
	}
	if items, ok := contracts.Get(value, "contents").([]any); ok {
		for _, item := range items {
			if _, err = s.Security.Authorize(ctx, p, "content.read", security.Resource{ContentID: text(item, "id")}); err != nil {
				return err
			}
		}
	}
	if contracts.Get(value, "release") != nil {
		if _, err = s.Security.Authorize(ctx, p, "content.publish", security.Resource{}); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) Receipt(ctx context.Context, p *security.Principal, operationID string) (json.RawMessage, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	if _, err := s.Security.Recheck(ctx, p); err != nil {
		return nil, err
	}
	row, err := s.DB.One(ctx, "SELECT result FROM writing_operations WHERE username=? AND operation_id=?", p.Username, operationID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return json.RawMessage("null"), nil
	}
	result := json.RawMessage(row.String("result"))
	if err = s.authorizeResult(ctx, p, result); err != nil {
		return nil, err
	}
	return result, nil
}
func (s *Service) operate(ctx context.Context, p *security.Principal, id string, request cryptox.OrderedObject, run func(context.Context, *security.Principal) (any, error)) (json.RawMessage, error) {
	digest, err := cryptox.LegacyJSONHash(request)
	if err != nil {
		return nil, err
	}
	var result json.RawMessage
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		fresh, err := s.Security.Recheck(ctx, p)
		if err != nil {
			return err
		}
		row, err := s.DB.One(ctx, "SELECT request_hash,result FROM writing_operations WHERE username=? AND operation_id=?", fresh.Username, id)
		if err != nil {
			return err
		}
		if row != nil {
			if row.String("request_hash") != digest {
				return apierr.New(409, "OPERATION_CONFLICT", "此保存操作对应不同内容，请先核对之前的结果")
			}
			result = json.RawMessage(row.String("result"))
			return s.authorizeResult(ctx, fresh, result)
		}
		value, err := run(ctx, fresh)
		if err != nil {
			return err
		}
		result, err = marshal(value)
		if err != nil {
			return err
		}
		_, err = s.DB.Exec(ctx, "INSERT INTO writing_operations VALUES(?,?,?,?,?)", fresh.Username, id, digest, string(result), database.Now())
		return err
	})
	return result, err
}
func (s *Service) Save(ctx context.Context, p *security.Principal, raw any) (json.RawMessage, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	input, err := contracts.ParseObject("WritingSaveSchema", raw)
	if err != nil {
		return nil, err
	}
	fresh, err := s.Security.Authorize(ctx, p, "content.write", security.Resource{ContentID: text(input, "contentId")})
	if err != nil {
		return nil, err
	}
	if text(input, "contentId") == "" && text(input, "templateId") != "" {
		revision := integer(input, "templateRevision")
		if revision < 0 {
			revision = 0
		}
		if _, err = s.TemplateSnapshot(ctx, fresh, text(input, "templateId"), revision); err != nil {
			return nil, err
		}
	}
	request := append(cryptox.OrderedObject{{Name: "kind", Value: "save"}}, input...)
	return s.operate(ctx, fresh, text(input, "operationId"), request, func(ctx context.Context, p *security.Principal) (any, error) {
		p, err := s.Security.Authorize(ctx, p, "content.write", security.Resource{ContentID: text(input, "contentId")})
		if err != nil {
			return nil, err
		}
		// A template may change while a request waits for the write lock.
		if text(input, "contentId") == "" && text(input, "templateId") != "" {
			revision := integer(input, "templateRevision")
			if revision < 0 {
				revision = 0
			}
			if _, err = s.TemplateSnapshot(ctx, p, text(input, "templateId"), revision); err != nil {
				return nil, err
			}
		}
		return s.Content.Save(ctx, contracts.Get(input, "content"), text(input, "contentId"), p.AccountID)
	})
}
func (s *Service) Batch(ctx context.Context, p *security.Principal, raw any) (json.RawMessage, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	input, err := contracts.ParseObject("WritingBatchSchema", raw)
	if err != nil {
		return nil, err
	}
	action := text(input, "action")
	values, _ := contracts.Get(input, "selections").([]any)
	selections := make([]Selection, 0, len(values))
	for _, value := range values {
		selections = append(selections, Selection{text(value, "id"), integer(value, "revision")})
	}
	capability := "content.write"
	if action == "publish" {
		capability = "content.publish"
	}
	for _, selection := range selections {
		if _, err = s.Security.Authorize(ctx, p, capability, security.Resource{ContentID: selection.ID}); err != nil {
			return nil, err
		}
	}
	request := append(cryptox.OrderedObject{{Name: "kind", Value: "batch"}}, input...)
	if action == "publish" && s.PreparePublish != nil {
		ctx, err = s.PreparePublish(ctx, selections)
		if err != nil {
			return nil, err
		}
	}
	return s.operate(ctx, p, text(input, "operationId"), request, func(ctx context.Context, p *security.Principal) (any, error) {
		contents := make([]*content.AdminContent, 0, len(selections))
		for _, selection := range selections {
			if _, err = s.Security.Authorize(ctx, p, capability, security.Resource{ContentID: selection.ID}); err != nil {
				return nil, err
			}
			item, err := s.Content.Get(ctx, selection.ID)
			if err != nil {
				return nil, err
			}
			if item.Revision != selection.Revision {
				return nil, apierr.New(409, "REVISION_CONFLICT", "所选内容已有更新，请刷新列表后重新选择；整批未修改")
			}
			if item.Withdrawn {
				return nil, apierr.New(409, "WITHDRAWN", "所选内容已撤回，整批未修改")
			}
			contents = append(contents, item)
		}
		if action == "publish" {
			configured := []string{}
			if s.Targets != nil {
				configured, err = s.Targets(ctx)
				if err != nil {
					return nil, err
				}
			}
			targets := configured
			if values, ok := contracts.Get(input, "targets").([]any); ok {
				targets = []string{}
				for _, v := range values {
					target, _ := v.(string)
					known := false
					for _, id := range configured {
						if id == target {
							known = true
							break
						}
					}
					if !known {
						return nil, apierr.New(400, "TARGET_UNKNOWN", "发布目标未配置")
					}
					targets = append(targets, target)
				}
			}
			if s.QueueRelease == nil {
				return nil, apierr.New(503, "PUBLISH_UNAVAILABLE", "发布服务暂不可用")
			}
			release, err := s.QueueRelease(ctx, p, selections, targets, text(input, "reason"))
			if err != nil {
				return nil, err
			}
			return struct {
				Release any `json:"release"`
			}{release}, nil
		}
		patch, _ := contracts.Get(input, "patch").(cryptox.OrderedObject)
		saved := make([]*content.AdminContent, 0, len(contents))
		for _, item := range contents {
			raw, err := contracts.DecodeJSON(item.Content)
			if err != nil {
				return nil, err
			}
			value, _ := raw.(cryptox.OrderedObject)
			features, _ := contracts.Get(value, "features").(cryptox.OrderedObject)
			if features == nil {
				features = cryptox.OrderedObject{}
			}
			for _, f := range patch {
				switch f.Name {
				case "pinned":
					features = set(features, "pinned", f.Value)
				case "group":
					link, ok := contracts.Get(features, "link").(cryptox.OrderedObject)
					if text(value, "kind") != "link" || !ok {
						return nil, apierr.New(400, "GROUP_LINK_ONLY", "分组仅适用于友链，整批未修改")
					}
					features = set(features, "link", set(link, "group", f.Value))
				default:
					value = set(value, f.Name, f.Value)
				}
			}
			value = set(value, "features", features)
			value = set(value, "baseRevision", item.Revision)
			updated, err := s.Content.Save(ctx, value, item.ID, p.AccountID)
			if err != nil {
				return nil, err
			}
			saved = append(saved, updated)
		}
		return struct {
			Contents []*content.AdminContent `json:"contents"`
		}{saved}, nil
	})
}

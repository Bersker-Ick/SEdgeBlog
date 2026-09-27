package writing

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Template struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	Kind            string          `json:"kind"`
	Format          string          `json:"format"`
	Body            string          `json:"body"`
	DefaultMetadata json.RawMessage `json:"defaultMetadata"`
	Revision        int64           `json:"revision"`
	Shared          bool            `json:"shared"`
	Builtin         bool            `json:"builtin"`
	Editable        bool            `json:"editable"`
	CreatedAt       string          `json:"createdAt,omitempty"`
	UpdatedAt       string          `json:"updatedAt,omitempty"`
}
type TemplateSnapshot struct {
	TemplateID       string          `json:"templateId"`
	TemplateRevision int64           `json:"templateRevision"`
	Kind             string          `json:"kind"`
	Format           string          `json:"format"`
	Body             string          `json:"body"`
	DefaultMetadata  json.RawMessage `json:"defaultMetadata"`
}

//go:embed builtins.generated.json
var builtinJSON []byte

func builtins() ([]Template, error) {
	var out []Template
	err := json.Unmarshal(builtinJSON, &out)
	return out, err
}
func canEdit(p *security.Principal, row database.Row) bool {
	return row.String("owner_id") == p.AccountID || p.Role == "owner" || p.Role == "admin"
}
func templateView(row database.Row, p *security.Principal) *Template {
	return &Template{ID: row.String("id"), Name: row.String("name"), Description: row.String("description"), Kind: row.String("kind"), Format: row.String("format"), Body: row.String("body"), DefaultMetadata: json.RawMessage(row.String("default_metadata")), Revision: row.Int("revision"), Shared: row.Bool("shared"), Builtin: false, Editable: canEdit(p, row), CreatedAt: row.String("created_at"), UpdatedAt: row.String("updated_at")}
}
func (s *Service) templateRow(ctx context.Context, p *security.Principal, id string) (database.Row, error) {
	row, err := s.DB.One(ctx, "SELECT * FROM writing_templates WHERE id=?", id)
	if err != nil {
		return nil, err
	}
	if row == nil || !row.Bool("shared") && !canEdit(p, row) {
		return nil, apierr.New(404, "TEMPLATE_NOT_FOUND", "模板不存在或无权查看")
	}
	return row, nil
}
func (s *Service) verifyReferences(ctx context.Context, p *security.Principal, input any) error {
	encoded, err := marshal(input)
	if err != nil {
		return err
	}
	source := string(encoded)
	rows, err := s.DB.Query(ctx, "SELECT id,url,original_url FROM media")
	if err != nil {
		return err
	}
	for _, row := range rows {
		if strings.Contains(source, row.String("url")) || strings.Contains(source, row.String("original_url")) {
			if _, err = s.Security.Authorize(ctx, p, "media.read", security.Resource{MediaID: row.String("id")}); err != nil {
				return err
			}
		}
	}
	assets, err := s.DB.Query(ctx, "SELECT DISTINCT v.source_id,f.url FROM asset_files f JOIN asset_versions v ON v.id=f.version_id WHERE f.url IS NOT NULL")
	if err != nil {
		return err
	}
	for _, asset := range assets {
		if !strings.Contains(source, asset.String("url")) {
			continue
		}
		fresh, err := s.Security.Authorize(ctx, p, "media.read", security.Resource{})
		if err != nil {
			return err
		}
		row, err := s.DB.One(ctx, "SELECT account_id,shared FROM asset_sources WHERE id=?", asset.String("source_id"))
		if err != nil {
			return err
		}
		if row == nil {
			return apierr.New(404, "ASSET_MISSING", "素材不存在")
		}
		if fresh.Role != "owner" && fresh.Role != "admin" && row.String("account_id") != fresh.AccountID && !row.Bool("shared") {
			return apierr.New(404, "ASSET_MISSING", "素材不存在或无权访问")
		}
	}
	return nil
}
func (s *Service) ListTemplates(ctx context.Context, p *security.Principal) ([]Template, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	p, err := s.Security.Authorize(ctx, p, "template.read", security.Resource{})
	if err != nil {
		return nil, err
	}
	out, err := builtins()
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, "SELECT * FROM writing_templates ORDER BY updated_at DESC,id")
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Bool("shared") || canEdit(p, row) {
			out = append(out, *templateView(row, p))
		}
	}
	filtered := make([]Template, 0, len(out))
	for _, item := range out {
		if err = s.verifyReferences(ctx, p, item); err == nil {
			filtered = append(filtered, item)
		} else {
			var public interface{ HTTPStatus() int }
			if !errors.As(err, &public) {
				return nil, err
			}
		}
	}
	return filtered, nil
}
func (s *Service) TemplateSnapshot(ctx context.Context, p *security.Principal, id string, revision int64) (*TemplateSnapshot, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	p, err := s.Security.Authorize(ctx, p, "template.read", security.Resource{})
	if err != nil {
		return nil, err
	}
	var item *Template
	defaults, err := builtins()
	if err != nil {
		return nil, err
	}
	for i := range defaults {
		if defaults[i].ID == id {
			item = &defaults[i]
			break
		}
	}
	if item == nil {
		row, err := s.templateRow(ctx, p, id)
		if err != nil {
			return nil, err
		}
		item = templateView(row, p)
	}
	if item.Revision != revision {
		return nil, apierr.New(409, "TEMPLATE_CONFLICT", "模板已更新，请重新选择后创建")
	}
	if err = s.verifyReferences(ctx, p, item); err != nil {
		return nil, err
	}
	return &TemplateSnapshot{item.ID, item.Revision, item.Kind, item.Format, item.Body, append(json.RawMessage{}, item.DefaultMetadata...)}, nil
}
func (s *Service) CreateTemplate(ctx context.Context, p *security.Principal, raw any) (*Template, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	p, err := s.Security.Authorize(ctx, p, "template.write", security.Resource{})
	if err != nil {
		return nil, err
	}
	parsed, err := contracts.ParseObject("WritingTemplateCreateSchema", raw)
	if err != nil {
		return nil, err
	}
	operationID := text(parsed, "operationId")
	input := remove(parsed, "operationId")
	var result *Template
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		fresh, err := s.Security.Authorize(ctx, p, "template.write", security.Resource{})
		if err != nil {
			return err
		}
		if boolean(input, "shared") && fresh.Role == "author" {
			return apierr.New(403, "TEMPLATE_SHARING_DENIED", "当前账号可以保存个人模板")
		}
		if err = s.verifyReferences(ctx, fresh, input); err != nil {
			return err
		}
		digest, err := cryptox.LegacyJSONHash(input)
		if err != nil {
			return err
		}
		if operationID != "" {
			row, err := s.DB.One(ctx, "SELECT * FROM writing_template_operations WHERE account_id=? AND operation_id=?", fresh.AccountID, operationID)
			if err != nil {
				return err
			}
			if row != nil {
				if row.String("request_hash") != digest {
					return apierr.New(409, "TEMPLATE_OPERATION_CONFLICT", "此操作对应另一份模板内容，请先刷新列表核对")
				}
				template, err := s.templateRow(ctx, fresh, row.String("template_id"))
				if err != nil {
					return err
				}
				result = templateView(template, fresh)
				return nil
			}
		}
		id, e := database.NewID()
		if e != nil {
			return e
		}
		stamp := database.Now()
		metadata, err := cryptox.EncodeLegacyJSON(contracts.Get(input, "defaultMetadata"))
		if err != nil {
			return err
		}
		shared := 0
		if boolean(input, "shared") {
			shared = 1
		}
		if _, err = s.DB.Exec(ctx, "INSERT INTO writing_templates VALUES(?,?,?,?,?,?,?,?,?,?,?,?)", id, text(input, "name"), text(input, "description"), text(input, "kind"), text(input, "format"), text(input, "body"), string(metadata), 1, fresh.AccountID, shared, stamp, stamp); err != nil {
			return err
		}
		if operationID != "" {
			if _, err = s.DB.Exec(ctx, "INSERT INTO writing_template_operations VALUES(?,?,?,?)", fresh.AccountID, operationID, digest, id); err != nil {
				return err
			}
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		if _, err = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "template.create", id, stamp); err != nil {
			return err
		}
		row, err := s.templateRow(ctx, fresh, id)
		if err != nil {
			return err
		}
		result = templateView(row, fresh)
		return nil
	})
	return result, err
}
func (s *Service) UpdateTemplate(ctx context.Context, p *security.Principal, id string, raw any) (*Template, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	p, err := s.Security.Authorize(ctx, p, "template.write", security.Resource{})
	if err != nil {
		return nil, err
	}
	input, err := contracts.ParseObject("WritingTemplateUpdateSchema", raw)
	if err != nil {
		return nil, err
	}
	var result *Template
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		fresh, err := s.Security.Authorize(ctx, p, "template.write", security.Resource{})
		if err != nil {
			return err
		}
		row, err := s.templateRow(ctx, fresh, id)
		if err != nil {
			return err
		}
		if !canEdit(fresh, row) {
			return apierr.New(403, "TEMPLATE_FORBIDDEN", "只能修改自己的模板")
		}
		if row.Int("revision") != integer(input, "baseRevision") {
			return apierr.New(409, "TEMPLATE_CONFLICT", "模板已更新，请刷新后重新编辑")
		}
		if boolean(input, "shared") && fresh.Role == "author" {
			return apierr.New(403, "TEMPLATE_SHARING_DENIED", "当前账号可以保存个人模板")
		}
		if err = s.verifyReferences(ctx, fresh, input); err != nil {
			return err
		}
		metadata, err := cryptox.EncodeLegacyJSON(contracts.Get(input, "defaultMetadata"))
		if err != nil {
			return err
		}
		shared := 0
		if boolean(input, "shared") {
			shared = 1
		}
		stamp := database.Now()
		if _, err = s.DB.Exec(ctx, "UPDATE writing_templates SET name=?,description=?,kind=?,format=?,body=?,default_metadata=?,shared=?,revision=revision+1,updated_at=? WHERE id=?", text(input, "name"), text(input, "description"), text(input, "kind"), text(input, "format"), text(input, "body"), string(metadata), shared, stamp, id); err != nil {
			return err
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		if _, err = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "template.update", id, stamp); err != nil {
			return err
		}
		row, err = s.templateRow(ctx, fresh, id)
		if err != nil {
			return err
		}
		result = templateView(row, fresh)
		return nil
	})
	return result, err
}
func (s *Service) DeleteTemplate(ctx context.Context, p *security.Principal, id string, raw any) (map[string]bool, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	p, err := s.Security.Authorize(ctx, p, "template.write", security.Resource{})
	if err != nil {
		return nil, err
	}
	input, err := contracts.ParseObject("WritingTemplateDeleteSchema", raw)
	if err != nil {
		return nil, err
	}
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		fresh, err := s.Security.Authorize(ctx, p, "template.write", security.Resource{})
		if err != nil {
			return err
		}
		row, err := s.templateRow(ctx, fresh, id)
		if err != nil {
			return err
		}
		if !canEdit(fresh, row) {
			return apierr.New(403, "TEMPLATE_FORBIDDEN", "只能删除自己的模板")
		}
		if row.Int("revision") != integer(input, "baseRevision") {
			return apierr.New(409, "TEMPLATE_CONFLICT", "模板已更新，请刷新后再删除")
		}
		if _, err = s.DB.Exec(ctx, "DELETE FROM writing_templates WHERE id=?", id); err != nil {
			return err
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		_, err = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "template.delete", id, database.Now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]bool{"deleted": true}, nil
}

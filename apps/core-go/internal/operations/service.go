package operations

import (
	"context"
	"encoding/json"
	"io"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/analytics"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/extensions"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/notifications"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type BackupFile struct {
	Path, Source, SHA256 string
	Size                 int64
}
type Expected struct {
	Owner, SHA256 string
	Size          int64
}
type BackupRemote interface {
	Identity() string
	Prefix() string
	AssertPrivate(context.Context) error
	Inspect(context.Context, string, Expected) (bool, error)
	Put(context.Context, string, string, Expected) error
}
type Options struct {
	DataDir, CodeRoot, RuntimeStore string
	Targets                         func(context.Context) ([]string, error)
	Remote                          func(context.Context) (BackupRemote, error)
	GetMedia                        func(context.Context, string) (io.ReadCloser, error)
	AssetFiles                      func(context.Context, *database.Store) ([]BackupFile, error)
	VerifyAssets                    func(context.Context, *database.Store, string) error
	ResetAssets                     func(context.Context, *database.Store) error
	ThemeFiles                      func(context.Context, *database.Store) ([]BackupFile, error)
	VerifyThemes                    func(context.Context, *database.Store, string) error
	VerifyArtifact                  func(context.Context, string, string) error
	RestoreExtra                    func(context.Context, *database.Store) error
	// Optional read-only overrides keep platform disk probes independently testable.
	Disk func(string) (available, total int64, err error)
}
type Service struct {
	DB            *database.Store
	Security      *security.Service
	Content       *content.Service
	Publishing    *publishing.Service
	Analytics     *analytics.Service
	Extensions    *extensions.Service
	Notifications *notifications.Service
	Options       Options
}
type Object = cryptox.OrderedObject

func get(v any, k string) any    { return contracts.Get(v, k) }
func str(v any, k string) string { s, _ := get(v, k).(string); return s }
func num(v any, k string) int64 {
	switch n := get(v, k).(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}
func decode(raw string) (Object, error) {
	v, e := contracts.DecodeJSON([]byte(raw))
	if e != nil {
		return nil, e
	}
	o, ok := v.(Object)
	if !ok {
		return nil, apierr.New(400, "INVALID_DATA", "数据格式无效")
	}
	return o, nil
}
func toObject(v any) (Object, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	return decode(string(b))
}
func encode(v any) string { b, _ := json.Marshal(v); return string(b) }
func set(o Object, k string, v any) Object {
	out := append(Object{}, o...)
	for i := range out {
		if out[i].Name == k {
			out[i].Value = v
			return out
		}
	}
	return append(out, cryptox.Field{Name: k, Value: v})
}
func stringsOf(v any) []string {
	if values, ok := v.([]string); ok {
		return values
	}
	out := []string{}
	if values, ok := v.([]any); ok {
		for _, v := range values {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}
func (s *Service) taskAuth() *extensions.Service {
	if s.Extensions != nil {
		return s.Extensions
	}
	return &extensions.Service{DB: s.DB, Security: s.Security}
}
func (s *Service) targets(ctx context.Context) ([]string, error) {
	if s.Options.Targets == nil {
		return nil, apierr.New(503, "TARGET_UNAVAILABLE", "发布目标服务尚未配置")
	}
	return s.Options.Targets(ctx)
}
func (s *Service) settings(ctx context.Context) (database.Row, Object, error) {
	r, e := s.DB.One(ctx, "SELECT * FROM ops_settings WHERE id=1")
	if e != nil {
		return nil, nil, e
	}
	v, e := decode(r.String("value"))
	return r, v, e
}
func (s *Service) audit(ctx context.Context, action, id string) error {
	var entity any
	if id != "" {
		entity = id
	}
	auditID, e := database.NewID()
	if e != nil {
		return e
	}
	_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, action, entity, database.Now())
	return e
}
func (s *Service) receipt(ctx context.Context, actor, operationID string, input Object, execute func(context.Context) (Object, error)) (result Object, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		digest, e := cryptox.LegacyJSONHash(input)
		if e != nil {
			return e
		}
		prior, e := s.DB.One(ctx, "SELECT * FROM ops_requests WHERE actor=? AND operation_id=?", actor, operationID)
		if e != nil {
			return e
		}
		if prior != nil {
			if prior.String("request_hash") != digest {
				return apierr.New(409, "OPERATION_CONFLICT", "此操作已提交其他内容，请重新操作")
			}
			result, e = decode(prior.String("result"))
			return e
		}
		result, e = execute(ctx)
		if e != nil {
			return e
		}
		raw, e := cryptox.EncodeLegacyJSON(result)
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO ops_requests VALUES(?,?,?,?)", actor, operationID, digest, string(raw))
		return e
	})
	return
}

func fraction(v any, k string) float64 {
	switch n := get(v, k).(type) {
	case float64:
		return n
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return float64(num(v, k))
}

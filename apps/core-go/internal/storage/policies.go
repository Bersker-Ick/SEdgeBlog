package storage

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func (s *Service) ValidateConfig(driver string, raw Config) (Config, error) {
	b, _ := json.Marshal(raw)
	var v any
	_ = json.Unmarshal(b, &v)
	var c Config
	if _, e := parse("StorageConfigSchema", v, &c); e != nil {
		return c, e
	}
	if driver == "local-bundle" {
		return Config{PublicBaseURL: "/_media"}, nil
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,199}$`).MatchString(c.Bucket) || !regexp.MustCompile(`^[a-zA-Z0-9-]*$`).MatchString(c.Region) {
		return c, fail(400, "STORAGE_CONFIG", "请填写有效的存储桶和地域")
	}
	if !regexp.MustCompile(`^[-\w/]+$`).MatchString(c.Prefix) || strings.Contains(c.Prefix, "//") {
		return c, fail(400, "STORAGE_PREFIX", "对象前缀只能包含字母、数字、下划线、短横线和目录分隔符")
	}
	c.Prefix = strings.Trim(c.Prefix, "/")
	if c.Prefix == "" {
		return c, fail(400, "STORAGE_PREFIX", "请设置非空对象前缀")
	}
	if driver == "cos" && c.Region == "" {
		return c, fail(400, "STORAGE_CONFIG", "COS 需要地域")
	}
	if c.Endpoint == "" {
		if driver == "cos" {
			c.Endpoint = "https://" + c.Bucket + ".cos." + c.Region + ".myqcloud.com"
		} else if driver == "s3" && c.Region != "" {
			c.Endpoint = "https://s3." + c.Region + ".amazonaws.com"
		}
	}
	if driver == "oss" && !strings.Contains(c.Endpoint, "://") {
		c.Endpoint = "https://" + c.Endpoint
	}
	if _, e := ValidateURL(c.Endpoint, driver == "s3", false, s.options.PrivateCIDRs); e != nil {
		return c, e
	}
	u, e := ValidateURL(c.PublicBaseURL, false, true, s.options.PrivateCIDRs)
	if e != nil {
		return c, e
	}
	admin, _ := url.Parse(s.options.AdminOrigin)
	if admin != nil && u.Hostname() == admin.Hostname() {
		return c, fail(400, "STORAGE_ORIGIN", "媒体需要使用独立于后台的 HTTPS 来源")
	}
	c.PublicBaseURL = strings.TrimRight(c.PublicBaseURL, "/")
	if c.CredentialRef != "" && c.CredentialRef != "env:legacy-oss" && !envRef.MatchString(c.CredentialRef) && !fileRef.MatchString(c.CredentialRef) {
		return c, fail(400, "STORAGE_CREDENTIAL_REF", "存储凭据引用无效")
	}
	return c, nil
}
func (s *Service) row(ctx context.Context, id string) (database.Row, error) {
	p, e := s.DB.One(ctx, "SELECT * FROM storage_policies WHERE id=?", id)
	if e != nil {
		return nil, e
	}
	if p == nil {
		return nil, fail(404, "STORAGE_NOT_FOUND", "存储位置不存在")
	}
	return p, nil
}
func (s *Service) binding(ctx context.Context, p database.Row, revision int64) (Binding, error) {
	if revision == 0 {
		revision = p.Int("revision")
	}
	r, e := s.DB.One(ctx, "SELECT identity FROM storage_policy_revisions WHERE policy_id=? AND revision=?", p.String("id"), revision)
	if e != nil {
		return Binding{}, e
	}
	if r == nil {
		return Binding{}, fail(409, "STORAGE_REVISION", "存储修订不存在")
	}
	return Binding{p.String("id"), revision, p.String("driver"), r.String("identity")}, nil
}
func (s *Service) LegacyBinding(ctx context.Context) (Binding, error) {
	p, e := s.row(ctx, "legacy-oss")
	if e != nil {
		return Binding{}, e
	}
	return s.binding(ctx, p, 1)
}
func (s *Service) Config(ctx context.Context, b Binding) (Config, error) {
	p, e := s.row(ctx, b.PolicyID)
	if e != nil {
		return Config{}, e
	}
	r, e := s.DB.One(ctx, "SELECT * FROM storage_policy_revisions WHERE policy_id=? AND revision=?", b.PolicyID, b.PolicyRevision)
	if e != nil {
		return Config{}, e
	}
	if r == nil || p.String("driver") != b.Driver || r.String("identity") != b.Identity {
		return Config{}, fail(409, "STORAGE_BINDING_CHANGED", "素材存储绑定不一致，请核对后重试")
	}
	var raw any
	if e = json.Unmarshal([]byte(r.String("config")), &raw); e != nil {
		return Config{}, e
	}
	var c Config
	_, e = parse("StorageConfigSchema", raw, &c)
	return c, e
}
func array(text string) []string { a := []string{}; _ = json.Unmarshal([]byte(text), &a); return a }
func includes(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}
func unique(a []string) []string {
	out := []string{}
	for _, x := range a {
		if !includes(out, x) {
			out = append(out, x)
		}
	}
	return out
}
func (s *Service) AuthorizeBinding(ctx context.Context, p *security.Principal, b Binding, kind string, forProbe bool) error {
	if e := s.authorize(ctx, p, "media.write"); e != nil {
		return e
	}
	row, e := s.row(ctx, b.PolicyID)
	if e != nil {
		return e
	}
	if _, e = s.Config(ctx, b); e != nil {
		return e
	}
	if kind != "" && !includes(array(row.String("allowed_kinds")), kind) {
		return fail(403, "STORAGE_KIND", "此存储位置不接受当前素材类型")
	}
	if row.Int("enabled") == 0 || !includes(array(row.String("allowed_roles")), p.Role) {
		return fail(403, "STORAGE_UNAVAILABLE", "当前账号不能使用此存储位置")
	}
	if !forProbe {
		return s.AssertWriteCapability(ctx, b)
	}
	return nil
}
func (s *Service) Select(ctx context.Context, p *security.Principal, id, kind string, forProbe bool) (Binding, error) {
	if id == "" {
		r, e := s.DB.One(ctx, "SELECT default_policy_id FROM storage_policy_state WHERE id=1")
		if e != nil {
			return Binding{}, e
		}
		id = r.String("default_policy_id")
	}
	if id == "" {
		return Binding{}, fail(409, "STORAGE_DEFAULT_REQUIRED", "请管理员先设置默认存储位置")
	}
	row, e := s.row(ctx, id)
	if e != nil {
		return Binding{}, e
	}
	b, e := s.binding(ctx, row, 0)
	if e != nil {
		return b, e
	}
	if e = s.AuthorizeBinding(ctx, p, b, kind, forProbe); e != nil {
		return b, e
	}
	c, e := s.Config(ctx, b)
	if e != nil {
		return b, e
	}
	if id != "legacy-oss" && b.Driver != "local-bundle" && !s.CredentialsAvailable(ctx, c.CredentialRef) {
		return b, unavailable()
	}
	return b, nil
}
func (s *Service) WriteCapabilityAvailable(ctx context.Context, b Binding) bool {
	if b.Driver != "s3" {
		return true
	}
	c, e := s.Config(ctx, b)
	if e != nil {
		return false
	}
	proof, e := s.DB.One(ctx, "SELECT * FROM storage_policy_capabilities WHERE policy_id=? AND revision=?", b.PolicyID, b.PolicyRevision)
	if e != nil || proof == nil {
		return false
	}
	fingerprint, e := s.CredentialFingerprint(ctx, c.CredentialRef)
	return e == nil && proof.String("identity") == b.Identity && proof.String("credential_fingerprint") == fingerprint
}
func (s *Service) AssertWriteCapability(ctx context.Context, b Binding) error {
	if !s.WriteCapabilityAvailable(ctx, b) {
		return fail(409, "STORAGE_PROBE_REQUIRED", "此存储位置需要管理员先完成写入测试")
	}
	return nil
}
func (s *Service) RecordWriteCapability(ctx context.Context, b Binding, verified string) error {
	c, e := s.Config(ctx, b)
	if e != nil {
		return e
	}
	current, e := s.CredentialFingerprint(ctx, c.CredentialRef)
	if e != nil {
		return e
	}
	if verified != "" && verified != current {
		return fail(409, "STORAGE_CREDENTIALS_CHANGED", "凭据已更新，请重新完成写入测试")
	}
	_, e = s.DB.Exec(ctx, "INSERT OR REPLACE INTO storage_policy_capabilities VALUES(?,?,?,?,?)", b.PolicyID, b.PolicyRevision, b.Identity, current, s.now())
	return e
}
func (s *Service) view(ctx context.Context, p *security.Principal, row database.Row) (map[string]any, error) {
	b, e := s.binding(ctx, row, 0)
	if e != nil {
		return nil, e
	}
	c, e := s.Config(ctx, b)
	if e != nil {
		return nil, e
	}
	state, e := s.DB.One(ctx, "SELECT default_policy_id FROM storage_policy_state WHERE id=1")
	if e != nil {
		return nil, e
	}
	configured := b.Driver == "local-bundle" || s.CredentialsAvailable(ctx, c.CredentialRef)
	capable := s.WriteCapabilityAvailable(ctx, b)
	manage, e := s.Security.Can(ctx, p, "storage.manage", security.Resource{})
	if e != nil {
		return nil, e
	}
	out := map[string]any{"id": b.PolicyID, "name": row.String("name"), "driver": b.Driver, "revision": b.PolicyRevision, "enabled": row.Int("enabled") != 0, "isDefault": state.String("default_policy_id") == b.PolicyID, "allowedRoles": array(row.String("allowed_roles")), "allowedKinds": array(row.String("allowed_kinds")), "credentialsConfigured": configured, "requiresWriteProbe": b.Driver == "s3" && !capable, "canUse": row.Int("enabled") != 0 && configured && includes(array(row.String("allowed_roles")), p.Role) && capable}
	if manage {
		out["config"] = c
	}
	return out, nil
}
func (s *Service) Page(ctx context.Context, p *security.Principal) (map[string]any, error) {
	if e := s.authorize(ctx, p, "media.write"); e != nil {
		return nil, e
	}
	rows, e := s.DB.Query(ctx, "SELECT * FROM storage_policies ORDER BY rowid")
	if e != nil {
		return nil, e
	}
	items := []any{}
	for _, r := range rows {
		v, e := s.view(ctx, p, r)
		if e != nil {
			return nil, e
		}
		items = append(items, v)
	}
	state, e := s.DB.One(ctx, "SELECT default_policy_id FROM storage_policy_state WHERE id=1")
	if e != nil {
		return nil, e
	}
	var def any
	if id := state.String("default_policy_id"); id != "" {
		def = id
	}
	manage, e := s.Security.Can(ctx, p, "storage.manage", security.Resource{})
	if e != nil {
		return nil, e
	}
	return map[string]any{"items": items, "defaultPolicyId": def, "canManage": manage}, nil
}

type PolicyInput struct {
	OperationID  string       `json:"operationId"`
	Name         string       `json:"name"`
	Driver       string       `json:"driver"`
	Config       Config       `json:"config"`
	AllowedRoles []string     `json:"allowedRoles"`
	AllowedKinds []string     `json:"allowedKinds"`
	Enabled      bool         `json:"enabled"`
	Credentials  *Credentials `json:"credentials"`
	BaseRevision int64        `json:"baseRevision"`
}

func (s *Service) mutation(ctx context.Context, p *security.Principal, op string, request any, write func(context.Context) (string, error)) (out map[string]any, err error) {
	err = s.DB.Tx(ctx, func(ctx context.Context) error {
		if e := s.authorize(ctx, p, "storage.manage"); e != nil {
			return e
		}
		h, e := cryptox.LegacyJSONHash(request)
		if e != nil {
			return e
		}
		prior, e := s.DB.One(ctx, "SELECT * FROM storage_policy_operations WHERE actor_id=? AND operation_id=?", p.AccountID, op)
		if e != nil {
			return e
		}
		var id string
		if prior != nil {
			if prior.String("request_hash") != h {
				return fail(409, "OPERATION_CONFLICT", "操作编号已用于不同请求")
			}
			id = prior.String("result")
		} else {
			id, e = write(ctx)
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO storage_policy_operations VALUES(?,?,?,?)", p.AccountID, op, h, id); e != nil {
				return e
			}
		}
		row, e := s.row(ctx, id)
		if e != nil {
			return e
		}
		out, e = s.view(ctx, p, row)
		return e
	})
	return
}
func (s *Service) Create(ctx context.Context, p *security.Principal, raw any) (map[string]any, error) {
	var input PolicyInput
	o, e := parse("StoragePolicyInputSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	return s.mutation(ctx, p, input.OperationID, []any{"create", o}, func(ctx context.Context) (string, error) {
		c, e := s.ValidateConfig(input.Driver, input.Config)
		if e != nil {
			return "", e
		}
		if input.Driver != "local-bundle" && input.Credentials != nil {
			c.CredentialRef, e = s.SaveCredentials(ctx, *input.Credentials)
			if e != nil {
				return "", e
			}
		}
		if input.Driver != "local-bundle" && !s.CredentialsAvailable(ctx, c.CredentialRef) {
			return "", fail(400, "STORAGE_CREDENTIALS", "请填写凭据或选择已配置的服务端凭据引用")
		}
		id, e := database.NewID()
		if e != nil {
			return "", e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO storage_policies VALUES(?,?,?,?,?,?,?)", id, input.Name, input.Driver, 1, input.Enabled, jsonText(unique(input.AllowedRoles)), jsonText(unique(input.AllowedKinds))); e != nil {
			return "", e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO storage_policy_revisions VALUES(?,?,?,?,?)", id, 1, jsonText(c), Identity(input.Driver, c), s.now())
		return id, e
	})
}
func (s *Service) Patch(ctx context.Context, p *security.Principal, id string, raw any) (map[string]any, error) {
	var input PolicyInput
	o, e := parse("StoragePolicyPatchSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	return s.mutation(ctx, p, input.OperationID, []any{"patch", id, o}, func(ctx context.Context) (string, error) {
		row, e := s.row(ctx, id)
		if e != nil {
			return "", e
		}
		if row.Int("revision") != input.BaseRevision {
			return "", fail(409, "STORAGE_REVISION", "存储位置已更新，请刷新后重试")
		}
		driver := row.String("driver")
		c, e := s.ValidateConfig(driver, input.Config)
		if e != nil {
			return "", e
		}
		b, e := s.binding(ctx, row, 0)
		if e != nil {
			return "", e
		}
		old, e := s.Config(ctx, b)
		if e != nil {
			return "", e
		}
		if c.CredentialRef == "" && driver != "local-bundle" {
			c.CredentialRef = old.CredentialRef
		}
		if input.Credentials != nil && driver != "local-bundle" {
			c.CredentialRef, e = s.SaveCredentials(ctx, *input.Credentials)
			if e != nil {
				return "", e
			}
		}
		if driver != "local-bundle" && input.Enabled && !s.CredentialsAvailable(ctx, c.CredentialRef) {
			return "", fail(400, "STORAGE_CREDENTIALS", "请先重新绑定存储凭据")
		}
		revision := input.BaseRevision + 1
		if _, e = s.DB.Exec(ctx, "UPDATE storage_policies SET name=?,revision=?,enabled=?,allowed_roles=?,allowed_kinds=? WHERE id=?", input.Name, revision, input.Enabled, jsonText(unique(input.AllowedRoles)), jsonText(unique(input.AllowedKinds)), id); e != nil {
			return "", e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO storage_policy_revisions VALUES(?,?,?,?,?)", id, revision, jsonText(c), Identity(driver, c), s.now())
		return id, e
	})
}
func (s *Service) Default(ctx context.Context, p *security.Principal, id string, raw any) (map[string]any, error) {
	var input PolicyInput
	o, e := parse("StorageDefaultInputSchema", raw, &input)
	if e != nil {
		return nil, e
	}
	return s.mutation(ctx, p, input.OperationID, []any{"default", id, o}, func(ctx context.Context) (string, error) {
		row, e := s.row(ctx, id)
		if e != nil {
			return "", e
		}
		if row.Int("revision") != input.BaseRevision {
			return "", fail(409, "STORAGE_REVISION", "存储位置已更新，请刷新后重试")
		}
		if _, e = s.Select(ctx, p, id, "", false); e != nil {
			return "", e
		}
		_, e = s.DB.Exec(ctx, "UPDATE storage_policy_state SET default_policy_id=? WHERE id=1", id)
		return id, e
	})
}
func (s *Service) ResetAfterRestore(ctx context.Context) error {
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.DB.Exec(ctx, "UPDATE storage_policies SET enabled=0 WHERE driver!='local-bundle'"); e != nil {
			return e
		}
		if _, e := s.DB.Exec(ctx, "DELETE FROM storage_policy_capabilities"); e != nil {
			return e
		}
		_, e := s.DB.Exec(ctx, "UPDATE storage_policy_probes SET state='cleanup',lease_until=0,result=? WHERE state!='completed'", jsonText(map[string]any{"ok": false, "message": "备份恢复后需核对探针对象与分片，并确认清理结果", "retrySameOperation": true}))
		return e
	})
}

// Initialize only creates a legacy compatibility binding when every location
// and credential setting is explicit. It never rewrites an existing revision.
func (s *Service) Initialize(ctx context.Context) error {
	if _, e := s.DB.One(ctx, "SELECT id FROM storage_policies WHERE id='legacy-oss'"); e != nil {
		return e
	}
	required := []string{"OSS_BUCKET", "OSS_ENDPOINT", "OSS_PUBLIC_URL", "OSS_PREFIX", "OSS_ACCESS_KEY_ID", "OSS_ACCESS_KEY_SECRET"}
	for _, name := range required {
		if s.env(name) == "" {
			return nil
		}
	}
	c := Config{Bucket: s.env("OSS_BUCKET"), Region: s.env("OSS_REGION"), Endpoint: s.env("OSS_ENDPOINT"), PublicBaseURL: strings.TrimRight(s.env("OSS_PUBLIC_URL"), "/"), Prefix: strings.Trim(s.env("OSS_PREFIX"), "/"), CredentialRef: "env:legacy-oss"}
	// Keep endpoint spelling in the historical identity. The adapter canonicalizes
	// its transport URL without changing this immutable identity.
	if _, e := s.ValidateConfig("oss", c); e != nil {
		return e
	}
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		prior, e := s.DB.One(ctx, "SELECT id FROM storage_policies WHERE id='legacy-oss'")
		if e != nil {
			return e
		}
		if prior != nil {
			return nil
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO storage_policies VALUES(?,?,?,?,?,?,?)", "legacy-oss", "原有 OSS", "oss", 1, 1, jsonText([]string{"owner", "admin", "editor", "author"}), jsonText([]string{"image", "audio", "video", "pdf"})); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO storage_policy_revisions VALUES(?,?,?,?,?)", "legacy-oss", 1, jsonText(c), Identity("oss", c), s.now()); e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "UPDATE storage_policy_state SET default_policy_id='legacy-oss' WHERE id=1 AND default_policy_id IS NULL")
		return e
	})
}

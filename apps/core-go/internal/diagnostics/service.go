// Package diagnostics collects bounded, source-projected evidence. It never
// probes remote providers, executes a repair, reads log files or returns secrets.
package diagnostics

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

type Service struct {
	DB       *database.Store
	Security *security.Service
}
type EvidenceItem struct {
	ID             string           `json:"id"`
	Source         string           `json:"source"`
	Classification string           `json:"classification"`
	ObservedAt     string           `json:"observedAt"`
	Values         []map[string]any `json:"values"`
}
type Finding struct {
	Code           string   `json:"code"`
	Impact         string   `json:"impact"`
	Classification string   `json:"classification"`
	EvidenceIDs    []string `json:"evidenceIds"`
}
type Report struct {
	DiagnosticID      string         `json:"diagnosticId"`
	RunbookID         string         `json:"runbookId"`
	RunbookVersion    string         `json:"runbookVersion"`
	ObjectID          string         `json:"objectId"`
	ObservedAt        string         `json:"observedAt"`
	Evidence          []EvidenceItem `json:"evidence"`
	Findings          []Finding      `json:"findings"`
	UnavailableChecks []string       `json:"unavailableChecks"`
	AllowedRunbooks   []string       `json:"allowedRunbooks"`
	NextChecks        []string       `json:"nextChecks"`
}

var runbooks = map[string]string{
	"content-not-visible": "content", "upload-stuck": "asset", "asset-not-visible": "asset", "release-failed": "site", "build-queued": "site", "admin-unavailable": "site", "configuration-pending": "site", "backup-failed": "backup", "mail-failed": "site", "login-failed": "site", "theme-not-visible": "site", "disk-alert": "site",
}
var aliases = map[string]string{"save_not_visible": "content-not-visible", "image_processing": "upload-stuck", "image_unavailable": "asset-not-visible", "build_stuck": "build-queued", "settings_not_applied": "configuration-pending", "smtp_failed": "mail-failed", "theme_not_visible": "theme-not-visible", "disk_alert": "disk-alert"}
var objectPattern = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,160}$`)

func canonical(id string) string {
	if v := aliases[id]; v != "" {
		return v
	}
	return id
}
func contains(values []string, v string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}
func (s *Service) authorize(ctx context.Context, p *security.Principal, book, id string) (*security.Principal, *security.AgentGrant, error) {
	kind, ok := runbooks[book]
	if !ok {
		return nil, nil, apierr.New(400, "DIAGNOSTIC_RUNBOOK_INVALID", "请选择支持的排障流程")
	}
	if id != "" && !objectPattern.MatchString(id) {
		return nil, nil, apierr.New(400, "DIAGNOSTIC_OBJECT_INVALID", "对象编号格式不正确")
	}
	fresh, err := s.Security.Recheck(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	if fresh.Role != "owner" && fresh.Role != "admin" {
		return nil, nil, apierr.New(403, "FORBIDDEN", "当前账号不能读取站点诊断")
	}
	var grant *security.AgentGrant
	if fresh.AgentGrantID != "" {
		if fresh.AgentOperation != "diagnostics.create" && fresh.AgentOperation != "diagnostics.get" && fresh.AgentOperation != "repairs.plan" && fresh.AgentOperation != "repairs.verify" {
			return nil, nil, apierr.New(403, "FORBIDDEN", "此连接操作不能读取诊断")
		}
		if err = s.Security.AuthorizeAgentOperation(ctx, fresh, fresh.AgentOperation); err != nil {
			return nil, nil, err
		}
		value, e := s.Security.AgentGrantFor(ctx, fresh)
		if e != nil {
			return nil, nil, e
		}
		grant = value.(*security.AgentGrant)
	}
	if kind == "backup" && fresh.Role != "owner" {
		return nil, nil, apierr.New(403, "FORBIDDEN", "备份诊断仅限站点所有者")
	}
	if kind == "site" || kind == "backup" {
		if fresh.Role != "owner" && fresh.Role != "admin" {
			return nil, nil, apierr.New(403, "FORBIDDEN", "当前账号不能读取站点诊断")
		}
	} else {
		if id == "" {
			return nil, nil, apierr.New(400, "DIAGNOSTIC_OBJECT_REQUIRED", "请提供需要排查的内容或素材编号")
		}
		if kind == "content" {
			row, e := s.DB.One(ctx, "SELECT c.id,o.account_id FROM contents c LEFT JOIN content_ownership o ON o.content_id=c.id WHERE c.id=?", id)
			if e != nil {
				return nil, nil, e
			}
			if row == nil {
				return nil, nil, apierr.New(404, "NOT_FOUND", "找不到此内容")
			}
			if fresh.Role == "author" && row.String("account_id") != fresh.AccountID {
				return nil, nil, apierr.New(403, "FORBIDDEN", "当前账号不能读取此内容")
			}
			if grant != nil && ((grant.ContentScope == "own" && row.String("account_id") != fresh.AccountID) || (grant.ContentScope == "selected" && !contains(grant.ContentIDs, id))) {
				return nil, nil, apierr.New(403, "FORBIDDEN", "内容不在连接授权范围内")
			}
		} else {
			row, e := s.DB.One(ctx, `SELECT account_id,shared FROM asset_sources WHERE id=? UNION ALL SELECT account_id,0 shared FROM asset_uploads WHERE id=? UNION ALL SELECT a.account_id,a.shared FROM asset_sources a JOIN asset_versions v ON v.source_id=a.id LEFT JOIN asset_jobs j ON j.version_id=v.id WHERE v.id=? OR j.id=? LIMIT 1`, id, id, id, id)
			if e != nil {
				return nil, nil, e
			}
			if row == nil {
				return nil, nil, apierr.New(404, "NOT_FOUND", "找不到此素材或上传会话")
			}
			if fresh.Role != "owner" && fresh.Role != "admin" && row.String("account_id") != fresh.AccountID && !row.Bool("shared") {
				return nil, nil, apierr.New(403, "FORBIDDEN", "当前账号不能读取此素材")
			}
			if grant != nil && grant.ContentScope == "own" && row.String("account_id") != fresh.AccountID {
				return nil, nil, apierr.New(403, "FORBIDDEN", "素材不在连接授权范围内")
			}
		}
	}
	return fresh, grant, nil
}

// Diagnose persists only the safe report, never raw errors or source documents.
func (s *Service) Diagnose(ctx context.Context, p *security.Principal, runbookID, objectID string) (any, error) {
	book := canonical(runbookID)
	fresh, grant, err := s.authorize(ctx, p, book, objectID)
	if err != nil {
		return nil, err
	}
	diagnosticID, e := database.NewID()
	if e != nil {
		return nil, e
	}
	r := Report{DiagnosticID: diagnosticID, RunbookID: book, RunbookVersion: "1", ObjectID: objectID, ObservedAt: database.Now(), Evidence: []EvidenceItem{}, Findings: []Finding{}, UnavailableChecks: []string{}, AllowedRunbooks: []string{}, NextChecks: []string{}}
	collect := func(source, query string, args ...any) {
		rows, e := s.DB.Query(ctx, query, args...)
		if e != nil {
			r.UnavailableChecks = append(r.UnavailableChecks, source)
			r.Findings = append(r.Findings, Finding{Code: "CHECK_UNAVAILABLE", Impact: "未能读取此项检查，不能据此判断正常", Classification: "unverified", EvidenceIDs: []string{}})
			return
		}
		values := []map[string]any{}
		for _, row := range rows {
			if target := row.String("target"); target != "" && grant != nil && !contains(grant.TargetIDs, target) {
				continue
			}
			if policy := row.String("storage_id"); policy != "" && grant != nil && !contains(grant.StoragePolicyIDs, policy) {
				continue
			}
			values = append(values, project(row))
		}
		evidenceID := r.DiagnosticID + ":" + source
		r.Evidence = append(r.Evidence, EvidenceItem{ID: evidenceID, Source: source, Classification: "observed", ObservedAt: r.ObservedAt, Values: values})
		for _, v := range values {
			state, _ := v["state"].(string)
			if state == "unknown" {
				r.Findings = append(r.Findings, Finding{Code: "RESULT_UNKNOWN", Impact: "处理结果尚未确定，应先核对原任务", Classification: "observed", EvidenceIDs: []string{evidenceID}})
				if source == "deployments" {
					r.AllowedRunbooks = appendUnique(r.AllowedRunbooks, "deployment-reconcile-v1")
				}
			}
			if state == "failed" || state == "blocked" || state == "rejected" {
				r.Findings = append(r.Findings, Finding{Code: "TASK_NOT_COMPLETED", Impact: "记录显示任务未完成，需要检查对应阶段", Classification: "observed", EvidenceIDs: []string{evidenceID}})
				if source == "asset_jobs" {
					r.AllowedRunbooks = appendUnique(r.AllowedRunbooks, "asset-retry-v1")
				}
				if source == "build_jobs" {
					r.AllowedRunbooks = appendUnique(r.AllowedRunbooks, "release-retry-v1")
				}
			}
		}
	}
	id := objectID
	switch book {
	case "content-not-visible":
		collect("content_revisions", "SELECT id,revision,selected_revision,withdrawn,updated_at FROM contents WHERE id=?", id)
		collect("publication_schedule", "SELECT id,content_revision,state,scheduled_at FROM ops_schedules WHERE content_id=? ORDER BY created_at DESC LIMIT 20", id)
		for _, ev := range r.Evidence {
			if ev.Source == "content_revisions" {
				for _, v := range ev.Values {
					if v["revision"] != v["selected_revision"] {
						r.Findings = append(r.Findings, Finding{Code: "DRAFT_DIFFERS_FROM_SELECTION", Impact: "草稿修订与选定修订不同，公开页面可能仍使用旧内容", Classification: "inferred", EvidenceIDs: []string{ev.ID}})
					}
				}
			}
		}
		r.UnavailableChecks = append(r.UnavailableChecks, "public_target_content")
		r.NextChecks = []string{"核对需要公开的修订与实际目标内容；如需公开，再准备发布计划"}
	case "upload-stuck", "asset-not-visible":
		collect("asset_uploads", `SELECT id,state,size,expires_at,(SELECT count(*) FROM asset_parts p WHERE p.upload_id=u.id) received_parts FROM asset_uploads u WHERE id=? OR source_id=? OR source_id IN(SELECT source_id FROM asset_versions WHERE id=? OR id IN(SELECT version_id FROM asset_jobs WHERE id=?)) ORDER BY created_at DESC LIMIT 20`, id, id, id, id)
		collect("asset_sources", `SELECT id,revision,scan_state,size,archived FROM asset_sources WHERE id=? OR id IN(SELECT source_id FROM asset_uploads WHERE id=?) OR id IN(SELECT source_id FROM asset_versions WHERE id=? OR id IN(SELECT version_id FROM asset_jobs WHERE id=?)) LIMIT 20`, id, id, id, id)
		collect("asset_versions", `SELECT id,state,created_at FROM asset_versions WHERE source_id=? OR id=? OR id IN(SELECT version_id FROM asset_jobs WHERE id=?) OR source_id IN(SELECT source_id FROM asset_uploads WHERE id=?) LIMIT 20`, id, id, id, id)
		collect("asset_jobs", `SELECT j.id,j.state,j.progress,j.attempts,j.updated_at FROM asset_jobs j JOIN asset_versions v ON v.id=j.version_id WHERE v.source_id=? OR v.id=? OR j.id=? OR v.source_id IN(SELECT source_id FROM asset_uploads WHERE id=?) LIMIT 20`, id, id, id, id)
		collect("asset_delivery", `SELECT f.id,f.role,f.remote_verified,f.size,f.storage_id FROM asset_files f JOIN asset_versions v ON v.id=f.version_id WHERE v.source_id=? OR v.id=? OR v.id IN(SELECT version_id FROM asset_jobs WHERE id=?) OR v.source_id IN(SELECT source_id FROM asset_uploads WHERE id=?) LIMIT 40`, id, id, id, id)
		r.UnavailableChecks = append(r.UnavailableChecks, "storage_object_lookup", "public_media_response")
		r.NextChecks = []string{"先核对原上传会话和任务；公开图片需另核对公开域响应及附件头"}
	case "release-failed":
		if id == "" {
			return nil, apierr.New(400, "DIAGNOSTIC_OBJECT_REQUIRED", "请提供发布编号")
		}
		collect("release", "SELECT id,generation,state,revoked,created_at FROM releases WHERE id=?", id)
		collect("build_jobs", "SELECT id,state,attempts,lease_until,next_attempt FROM jobs WHERE release_id=?", id)
		collect("deployments", "SELECT id,target,generation,state,lease_until FROM deployments WHERE release_id=?", id)
		collect("release_capacity", "SELECT state,checked_at FROM release_capacity_state WHERE release_id=?", id)
		r.UnavailableChecks = append(r.UnavailableChecks, "provider_lookup", "public_target_artifact")
		r.NextChecks = []string{"未知结果先核对原部署；仅在失败状态和目标代次允许时重试"}
	case "build-queued":
		collect("executor_queue", "SELECT id,kind,state,attempt,created_at,updated_at FROM go_executor_tasks WHERE (?='' OR id=?) ORDER BY created_at DESC LIMIT 30", id, id)
		collect("build_jobs", "SELECT id,state,attempts,lease_until,next_attempt FROM jobs WHERE (?='' OR id=? OR release_id=?) ORDER BY next_attempt LIMIT 30", id, id, id)
		r.UnavailableChecks = append(r.UnavailableChecks, "executor_connection", "host_cpu_memory_disk", "pinned_image_availability")
		r.NextChecks = []string{"通过维护入口核对执行器连接、准入资源与绑定镜像"}
	case "admin-unavailable":
		collect("database_probe", "SELECT count(*) count FROM go_schema_migrations")
		r.UnavailableChecks = append(r.UnavailableChecks, "admin_origin", "supervisor_process", "core_process", "managed_config_log", "admin_artifact")
		r.NextChecks = []string{"使用对应实例的维护入口检查父子进程和后台产物；此数据库检查不证明后台可用"}
	case "configuration-pending":
		collect("ops_revision", "SELECT revision FROM ops_settings WHERE id=1")
		collect("executor_revisions", "SELECT id,state,updated_at FROM go_executor_tasks ORDER BY created_at DESC LIMIT 10")
		r.UnavailableChecks = append(r.UnavailableChecks, "managed_config_revision", "change_journal", "host_resource_revision")
		r.NextChecks = []string{"在维护入口核对 pending-host 变更日志和宿主资源修订，再准备对应实例的应用计划"}
	case "backup-failed":
		collect("backup_jobs", "SELECT id,state,size,remote_required,remote_verified,attempts,created_at,finished_at FROM ops_backups WHERE (?='' OR id=?) ORDER BY created_at DESC LIMIT 20", id, id)
		r.UnavailableChecks = append(r.UnavailableChecks, "backup_consistency", "free_space", "private_remote_lookup")
		r.NextChecks = []string{"核对同一备份任务及私有远端；保留唯一可恢复副本"}
	case "mail-failed":
		collect("extension_jobs", "SELECT id,kind,state,attempts,created_at FROM extension_jobs WHERE (?='' OR id=?) ORDER BY created_at DESC LIMIT 20", id, id)
		collect("reply_notifications", "SELECT reply_id id,state,created_at,updated_at FROM reply_notifications WHERE (?='' OR reply_id=?) ORDER BY created_at DESC LIMIT 20", id, id)
		collect("feed_fetch", "SELECT id,enabled,revision,last_fetched_at,next_fetch_at FROM feed_sources WHERE (?='' OR id=?) ORDER BY id LIMIT 20", id, id)
		r.UnavailableChecks = append(r.UnavailableChecks, "smtp_configuration", "recipient_delivery", "subscription_provider")
		r.NextChecks = []string{"确认模块配置与原发送回执；实际测试邮件需明确收件人授权"}
	case "login-failed":
		collect("own_account", "SELECT status,security_version,permissions_version FROM account_profiles WHERE account_id=?", fresh.AccountID)
		collect("restore_lock", "SELECT restore_locked FROM security_state WHERE id=1")
		r.UnavailableChecks = append(r.UnavailableChecks, "origin_rp_config", "browser_authentication")
		r.NextChecks = []string{"由本人验证当前登录方式；锁定恢复需本机恢复流程"}
	case "theme-not-visible":
		collect("theme_selection", "SELECT selection_revision FROM theme_state WHERE id=1")
		collect("theme_previews", "SELECT id,state,selection_revision,config_revision,created_at,expires_at FROM theme_previews WHERE (?='' OR id=?) ORDER BY created_at DESC LIMIT 20", id, id)
		r.UnavailableChecks = append(r.UnavailableChecks, "published_theme_snapshot", "public_target_theme")
		r.NextChecks = []string{"核对选定配置与精确预览，再单独准备外观发布"}
	case "disk-alert":
		collect("disk_alerts", "SELECT id,severity,state,occurrences,first_seen_at,last_seen_at FROM ops_alerts WHERE kind LIKE '%disk%' OR kind LIKE '%storage%' ORDER BY last_seen_at DESC LIMIT 20")
		r.UnavailableChecks = append(r.UnavailableChecks, "live_disk_capacity", "live_inode_capacity", "temporary_object_references", "backup_restore_dependencies")
		r.NextChecks = []string{"通过受限宿主诊断核对实时容量与引用，再选择已登记且可再生成的对象"}
	}
	if contains(r.AllowedRunbooks, "deployment-reconcile-v1") {
		safe := []string{}
		for _, book := range r.AllowedRunbooks {
			if book != "release-retry-v1" {
				safe = append(safe, book)
			}
		}
		r.AllowedRunbooks = safe
	}
	if len(r.UnavailableChecks) > 0 {
		r.Findings = append(r.Findings, Finding{Code: "CHECKS_REMAIN", Impact: "仍有检查未完成，不能据此认定业务已经恢复", Classification: "unverified", EvidenceIDs: []string{}})
	}
	// Recheck revocation and ownership after collection before persisting/returning.
	if _, _, err = s.authorize(ctx, fresh, book, id); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	_, err = s.DB.Exec(ctx, "INSERT INTO agent_diagnostics(id,grant_id,account_id,report_json,created_at) VALUES(?,?,?,?,?)", r.DiagnosticID, fresh.AgentGrantID, fresh.AccountID, string(raw), r.ObservedAt)
	if err != nil {
		return nil, err
	}
	return r, nil
}
func (s *Service) Evidence(ctx context.Context, p *security.Principal, id string) (any, error) {
	if !objectPattern.MatchString(id) {
		return nil, apierr.New(400, "DIAGNOSTIC_OBJECT_INVALID", "诊断编号格式不正确")
	}
	fresh, err := s.Security.Recheck(ctx, p)
	if err != nil {
		return nil, err
	}
	row, err := s.DB.One(ctx, "SELECT report_json FROM agent_diagnostics WHERE id=? AND account_id=? AND grant_id=?", id, fresh.AccountID, fresh.AgentGrantID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, apierr.New(404, "NOT_FOUND", "找不到此诊断记录")
	}
	var report Report
	if err = json.Unmarshal([]byte(row.String("report_json")), &report); err != nil {
		return nil, err
	}
	if _, _, err = s.authorize(ctx, fresh, report.RunbookID, report.ObjectID); err != nil {
		return nil, err
	}
	return report, nil
}
func appendUnique(values []string, v string) []string {
	if !contains(values, v) {
		return append(values, v)
	}
	return values
}

var states = map[string]bool{}

func init() {
	for _, v := range strings.Fields("pending receiving processing scanning uploading ready complete completed succeeded failed blocked rejected unknown queued running waiting retrying published deployed active inactive expired cancelled canceled revoked clean infected skipped disabled enabled exhausted warning critical resolved acknowledged open primary original poster thumbnail") {
		states[v] = true
	}
}

// project accepts only query-selected identifiers, numeric facts, timestamps and
// known enums. URLs, raw errors, names, bodies, paths and JSON are never copied.
func project(row database.Row) map[string]any {
	out := map[string]any{}
	for k, v := range row {
		switch k {
		case "state", "status", "scan_state", "severity", "kind", "role":
			text := row.String(k)
			if states[text] {
				out[k] = text
			} else {
				out[k] = "unrecognized"
			}
		case "id", "target", "storage_id":
			text := row.String(k)
			if objectPattern.MatchString(text) {
				out[k] = text
			}
		case "created_at", "updated_at", "expires_at", "scheduled_at", "checked_at", "finished_at", "first_seen_at", "last_seen_at", "last_fetched_at", "next_fetch_at":
			text := row.String(k)
			if _, e := time.Parse(time.RFC3339Nano, text); e == nil {
				out[k] = text
			} else {
				out[k] = nil
			}
		default:
			if v == nil {
				out[k] = nil
			} else {
				switch v.(type) {
				case int64, int, float64, bool:
					out[k] = v
				}
			}
		}
	}
	return out
}

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
	"github.com/google/uuid"
	"golang.org/x/mod/semver"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
)

var Version = "0.1.0"

type Feed interface {
	Check(context.Context) (updatefeed.Catalog, error)
	Download(context.Context, string, string) (updatefeed.Bundle, error)
	Probe(context.Context, updatefeed.SourceProfile, int64) (updatefeed.ProbeResult, error)
}
type Baseline struct {
	InstanceID              string   `json:"instanceId"`
	Epoch                   string   `json:"installationEpoch"`
	Generation              string   `json:"generation"`
	Version                 string   `json:"version"`
	Platform                string   `json:"platform"`
	Schema                  int      `json:"schema"`
	ConfigRevision          string   `json:"configRevision"`
	ResourceRevision        string   `json:"resourceRevision"`
	ThemeRevision           string   `json:"themeRevision"`
	RuntimeDigest           string   `json:"runtimeDigest"`
	PublishedThemeRuntime   string   `json:"publishedThemeRuntime"`
	HistoricalBuildRuntimes []string `json:"historicalBuildRuntimes,omitempty"`
	SchemaFingerprint       string   `json:"schemaFingerprint"`
}
type Generation struct {
	Baseline
	Images          map[string]string `json:"images"`
	Database        string            `json:"database"`
	ComposeDigest   string            `json:"composeDigest"`
	ConfigDirectory string            `json:"configDirectory"`
	Compose         string            `json:"compose"`
	Previous        string            `json:"previous,omitempty"`
}
type Runtime interface {
	Baseline(context.Context) (Baseline, error)
	Revalidate(context.Context, updateprotocol.Actor, Baseline) error
	Drain(context.Context, string, updateprotocol.Actor) error
	Stop(context.Context, Generation) error
	Checkpoint(context.Context, Generation, string) (string, error)
	Candidate(context.Context, Generation, updatefeed.Bundle, string) (Generation, error)
	Start(context.Context, Generation) error
	Verify(context.Context, Generation) error
	Open(context.Context, Generation) error
}
type Policy struct {
	Revision           int64  `json:"revision"`
	Enabled            bool   `json:"enabled"`
	Channel            string `json:"channel"`
	AutoDownload       bool   `json:"autoDownload"`
	InstallMode        string `json:"installMode"`
	CheckIntervalHours int    `json:"checkIntervalHours"`
	MaxDownloadBytes   int64  `json:"maxDownloadBytes"`
	BytesPerSecond     int64  `json:"bytesPerSecond"`
	MaxCacheBytes      int64  `json:"maxCacheBytes"`
}
type Plan struct {
	PlanID                string               `json:"planId"`
	Digest                string               `json:"digest"`
	ReleaseID             string               `json:"releaseId"`
	Version               string               `json:"version"`
	BaseGeneration        string               `json:"baseGeneration"`
	SourceProfileRevision int64                `json:"sourceProfileRevision"`
	ExpiresAt             string               `json:"expiresAt"`
	Blockers              []string             `json:"blockers"`
	Changes               string               `json:"changes"`
	BackupImpact          string               `json:"backupImpact"`
	Maintenance           string               `json:"maintenance"`
	Baseline              Baseline             `json:"baseline"`
	Actor                 updateprotocol.Actor `json:"actor"`
	ManifestDigest        string               `json:"manifestDigest"`
	Release               updatefeed.Release   `json:"release"`
}
type Operation struct {
	OperationID     string                `json:"operationId"`
	Kind            string                `json:"kind"`
	ReleaseID       string                `json:"releaseId,omitempty"`
	Phase           string                `json:"phase"`
	Sequence        uint64                `json:"sequence"`
	CreatedAt       string                `json:"createdAt"`
	UpdatedAt       string                `json:"updatedAt"`
	Error           *updateprotocol.Error `json:"error,omitempty"`
	Checks          []Check               `json:"checks"`
	Result          any                   `json:"result,omitempty"`
	RecoveryActions []string              `json:"recoveryActions"`
	Actor           updateprotocol.Actor  `json:"-"`
	PlanID          string                `json:"-"`
	Fingerprint     string                `json:"-"`
	Previous        Generation            `json:"-"`
	Candidate       Generation            `json:"-"`
	Committed       bool                  `json:"-"`
}

// Private disk form cannot accidentally enter an HTTP response.
type operationDisk struct {
	Public      Operation            `json:"public"`
	Actor       updateprotocol.Actor `json:"actor"`
	PlanID      string               `json:"planId"`
	Fingerprint string               `json:"fingerprint"`
	Previous    Generation           `json:"previous"`
	Candidate   Generation           `json:"candidate"`
	Committed   bool                 `json:"committed"`
}
type Engine struct {
	Store     *Store
	Feed      Feed
	Runtime   Runtime
	Profile   updatefeed.SourceProfile
	mu        sync.Mutex
	budgetMu  sync.Mutex
	cacheMu   sync.Mutex
	wg        sync.WaitGroup
	active    string
	downloads map[string]context.CancelFunc
	Now       func() time.Time
	Fault     func(string) error
}

// Shutdown cancels in-flight downloads and waits for tracked async operations
// (downloads, apply, recovery) to finish until ctx expires.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	for _, cancel := range e.downloads {
		cancel()
	}
	e.mu.Unlock()
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) now() string {
	if e.Now != nil {
		return e.Now().UTC().Format(time.RFC3339Nano)
	}
	return time.Now().UTC().Format(time.RFC3339Nano)
}
func fault(code string) error {
	return &updateprotocol.Error{Code: code, Message: map[string]string{"PLAN_STALE": "计划已失效，请重新检查并生成计划", "UPDATE_BUSY": "另一个维护操作正在执行", "AUTH_STALE": "授权已失效，请重新验证身份", "RECOVERY_REQUIRED": "需要在服务器核对恢复记录", "UPDATE_INCOMPATIBLE": "此版本不适用于当前安装", "IDEMPOTENCY_CONFLICT": "操作编号已用于其他请求", "UPDATE_NOT_MANAGED": "需要在服务器启用在线更新", "SOURCE_DISABLED": "当前更新来源已停用"}[code]}
}
func (e *Engine) save(o *Operation) error {
	o.UpdatedAt = e.now()
	ev, err := e.Store.Event(o.OperationID, o.Phase, o.UpdatedAt)
	if err != nil {
		return err
	}
	o.Sequence = ev.Sequence
	return e.Store.Put("operations/"+o.OperationID+"/state.json", operationDisk{*o, o.Actor, o.PlanID, o.Fingerprint, o.Previous, o.Candidate, o.Committed})
}
func (e *Engine) load(id string) (Operation, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Operation{}, fault("PLAN_STALE")
	}
	var d operationDisk
	err := e.Store.Read("operations/"+id+"/state.json", &d)
	o := d.Public
	o.Actor = d.Actor
	o.PlanID = d.PlanID
	o.Fingerprint = d.Fingerprint
	o.Previous = d.Previous
	o.Candidate = d.Candidate
	o.Committed = d.Committed
	return o, err
}
func (e *Engine) Operation(id string, a updateprotocol.Actor) (Operation, error) {
	o, err := e.load(id)
	if err == nil && (o.Actor.ID != a.ID || o.Actor.GrantID != a.GrantID) {
		return Operation{}, fault("AUTH_STALE")
	}
	return o, err
}
func (e *Engine) Plan(ctx context.Context, a updateprotocol.Actor, releaseID, base string) (Plan, error) {
	b, err := e.Runtime.Baseline(ctx)
	if err != nil {
		return Plan{}, err
	}
	if b.Generation != base {
		return Plan{}, fault("PLAN_STALE")
	}
	cat, err := e.checkedCatalog(ctx, a)
	if err != nil {
		return Plan{}, err
	}
	var r updatefeed.Release
	for _, v := range cat.Releases {
		if v.ID == releaseID {
			r = v
		}
	}
	if r.ID == "" || r.Kind != "system" || r.Revoked {
		return Plan{}, fault("UPDATE_INCOMPATIBLE")
	}
	if err = e.budget(a, r, 0, false); err != nil {
		return Plan{}, err
	}
	blocks := []string{}
	if checker, ok := e.Runtime.(interface {
		Preflight(context.Context, updatefeed.Release, Baseline) []string
	}); ok {
		blocks = append(blocks, checker.Preflight(ctx, r, b)...)
	}
	if !contains(r.Platforms, b.Platform) || !contains(r.FromVersions, b.Version) || b.Schema < r.SchemaMin || b.Schema > r.SchemaMax {
		blocks = append(blocks, "当前发行、数据库或宿主平台不在已验证升级范围内")
	}
	if semver.Compare("v"+r.Version, "v"+b.Version) <= 0 {
		blocks = append(blocks, "普通更新目标版本必须高于当前版本")
	}
	if r.DatabaseMigration.FromFingerprint != "" && r.DatabaseMigration.FromFingerprint != b.SchemaFingerprint {
		blocks = append(blocks, "数据库结构与受测升级起点不同")
	}
	if r.DatabaseMigration.From != 0 && r.DatabaseMigration.From != b.Schema {
		blocks = append(blocks, "数据库迁移起点版本不匹配")
	}
	if r.ConfigurationMigration.To != r.ConfigurationMigration.From || r.ConfigurationMigration.From != 0 && r.ConfigurationMigration.From != ConfigurationSchemaVersion || r.ConfigurationMigration.To != 0 && r.ConfigurationMigration.To != ConfigurationSchemaVersion || r.ConfigurationMigration.FromFingerprint != "" && r.ConfigurationMigration.FromFingerprint != ConfigurationSchemaFingerprint() || r.ConfigurationMigration.ToFingerprint != "" && r.ConfigurationMigration.ToFingerprint != ConfigurationSchemaFingerprint() {
		blocks = append(blocks, "配置格式不在当前宿主已支持的迁移范围内")
	}
	if b.PublishedThemeRuntime != "" && r.RuntimeBindings[b.Platform].RuntimeDigest != b.PublishedThemeRuntime {
		if !r.RuntimeBindings[b.Platform].HistoricalBuild || (b.PublishedThemeRuntime != b.RuntimeDigest && !contains(b.HistoricalBuildRuntimes, b.PublishedThemeRuntime)) {
			blocks = append(blocks, "已发布主题仍使用此前构建运行时；请先准备可保留历史发布能力的运行时绑定")
		}
	}
	if r.MinUpdaterVersion != "" && semver.Compare("v"+Version, "v"+r.MinUpdaterVersion) < 0 {
		blocks = append(blocks, "需先在服务器更新宿主更新器")
	}
	p := Plan{PlanID: uuid.NewString(), ReleaseID: r.ID, Version: r.Version, BaseGeneration: base, SourceProfileRevision: e.Profile.Revision, ExpiresAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339), Blockers: blocks, Changes: strings.Join(r.Changes, "\n"), BackupImpact: "停止写入后保存完整检查点；提交前可恢复原世代", Maintenance: "评论与后台将在安装期间暂时不可用", Baseline: b, Actor: a, Release: r, ManifestDigest: r.ManifestDigest}
	raw, _ := json.Marshal(p)
	p.Digest = digest(raw)
	if err = e.Store.PutBytes("plans/"+p.PlanID+"/plan.json", raw); err != nil {
		return Plan{}, err
	}
	return p, nil
}
func contains(a []string, s string) bool {
	for _, v := range a {
		if v == s {
			return true
		}
	}
	return false
}
func (e *Engine) readPlan(id, hash string, a updateprotocol.Actor) (Plan, error) {
	if validOperationID(id) {
		var cancelled any
		if e.Store.Read("plans/"+id+"/cancelled.json", &cancelled) == nil {
			return Plan{}, fault("PLAN_STALE")
		}
	}
	if _, err := uuid.Parse(id); err != nil {
		return Plan{}, fault("PLAN_STALE")
	}
	raw, err := e.Store.Bytes("plans/" + id + "/plan.json")
	if err != nil {
		return Plan{}, err
	}
	var p Plan
	if json.Unmarshal(raw, &p) != nil || digest(raw) != hash {
		return Plan{}, fault("PLAN_STALE")
	}
	p.Digest = hash
	p.Release.ManifestDigest = p.ManifestDigest
	expiry, err := time.Parse(time.RFC3339, p.ExpiresAt)
	if err != nil || time.Now().After(expiry) || p.SourceProfileRevision != e.Profile.Revision || !sameAuthority(p.Actor, a) {
		return Plan{}, fault("PLAN_STALE")
	}
	return p, nil
}
func (e *Engine) existing(id, kind, planID, hash string, a updateprotocol.Actor) (Operation, bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Operation{}, false, fault("PLAN_STALE")
	}
	o, err := e.load(id)
	if os.IsNotExist(err) {
		return Operation{}, false, nil
	}
	if err != nil {
		return o, false, err
	}
	raw, _ := json.Marshal([]any{kind, planID, hash, a})
	if o.Fingerprint != digest(raw) {
		return o, false, fault("IDEMPOTENCY_CONFLICT")
	}
	return o, true, nil
}
func (e *Engine) begin(id, kind string, p Plan, a updateprotocol.Actor) (Operation, bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Operation{}, false, fault("PLAN_STALE")
	}
	raw, _ := json.Marshal([]any{kind, p.PlanID, p.Digest, a})
	fp := digest(raw)
	old, err := e.load(id)
	if err == nil {
		if old.Fingerprint != fp {
			return Operation{}, false, fault("IDEMPOTENCY_CONFLICT")
		}
		return old, true, nil
	}
	if !os.IsNotExist(err) {
		return Operation{}, false, err
	}
	o := Operation{OperationID: id, Kind: kind, ReleaseID: p.ReleaseID, Phase: "planned", CreatedAt: e.now(), Actor: a, PlanID: p.PlanID, Fingerprint: fp, Checks: []Check{}, RecoveryActions: []string{}}
	return o, false, e.save(&o)
}
func (e *Engine) Download(ctx context.Context, id, planID, hash string, a updateprotocol.Actor) (Operation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	prior, exists, err := e.existing(id, "download", planID, hash, a)
	if err != nil || exists {
		return prior, err
	}
	p, err := e.readPlan(planID, hash, a)
	if err != nil {
		return Operation{}, err
	}
	if !e.Profile.Enabled {
		return Operation{}, fault("SOURCE_DISABLED")
	}
	if e.pendingRecovery() {
		return Operation{}, fault("RECOVERY_REQUIRED")
	}
	o, exists, err := e.begin(id, "download", p, a)
	if err != nil || exists {
		return o, err
	}
	if e.active != "" || len(e.downloads) >= 2 {
		o.Phase = "blocked"
		o.Error = &updateprotocol.Error{Code: "UPDATE_BUSY", Message: "请等待当前安装操作完成"}
		e.save(&o)
		return o, fault("UPDATE_BUSY")
	}
	o.Phase = "downloading"
	if err = e.save(&o); err != nil {
		return o, err
	}
	if e.downloads == nil {
		e.downloads = map[string]context.CancelFunc{}
	}
	downloadContext, cancel := context.WithCancel(context.Background())
	e.downloads[id] = cancel
	accepted := o
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		dir, _ := e.Store.path("staging/" + id)
		bundle, downloadErr := e.boundedDownload(downloadContext, p.Release, dir, a)
		e.mu.Lock()
		defer e.mu.Unlock()
		defer delete(e.downloads, id)
		if downloadContext.Err() != nil {
			accepted.Phase = "cancelled"
			accepted.Error = nil
			if err := e.save(&accepted); err != nil {
				slog.Error("updater: failed to persist cancelled download", "operationId", id, "error", err)
			}
			return
		}
		if downloadErr != nil {
			accepted.Phase = "failed"
			accepted.Error = downloadFailure(downloadErr)
			accepted.RecoveryActions = []string{"retry-download", "cleanup-operation-staging"}
			if err := e.save(&accepted); err != nil {
				slog.Error("updater: failed to persist failed download", "operationId", id, "error", err)
			}
			return
		}
		if bundle.Release.ManifestDigest != p.ManifestDigest || e.Profile.Revision != p.SourceProfileRevision {
			accepted.Phase = "failed"
			accepted.Error = &updateprotocol.Error{Code: "PLAN_STALE", Message: "下载目标或来源发生变化，请重新计划"}
			if err := e.save(&accepted); err != nil {
				slog.Error("updater: failed to persist stale download", "operationId", id, "error", err)
			}
			return
		}
		if saveErr := e.saveBundle(p.PlanID, bundle); saveErr != nil {
			accepted.Phase = "failed"
			accepted.Error = &updateprotocol.Error{Code: "UPDATE_FAILED", Message: "已校验下载无法保存，请检查宿主存储"}
			if err := e.save(&accepted); err != nil {
				slog.Error("updater: failed to persist bundle save failure", "operationId", id, "error", err)
			}
			return
		}
		accepted.Phase = "prepared"
		accepted.Checks = append(accepted.Checks, Check{"artifacts", "发行制品", "ok", "制品签名与摘要已校验"})
		accepted.Result = map[string]any{"downloadedBytes": bundle.DownloadedBytes}
		if err := e.save(&accepted); err != nil {
			slog.Error("updater: failed to persist prepared download", "operationId", id, "error", err)
		}
	}()
	return o, nil
}
func downloadFailure(err error) *updateprotocol.Error {
	switch {
	case errors.Is(err, updatefeed.ErrExpectedReleaseChanged):
		return fault("PLAN_STALE").(*updateprotocol.Error)
	case errors.Is(err, errCacheBudget):
		return &updateprotocol.Error{Code: "CACHE_BUDGET_EXCEEDED", Message: "更新缓存空间不足，请清理已结束的下载或提高缓存预算后重试"}
	case errors.Is(err, updatefeed.ErrLocalStorage):
		return &updateprotocol.Error{Code: "LOCAL_STORAGE_UNAVAILABLE", Message: "宿主存储不足或不可写，请释放空间后重试"}
	case errors.Is(err, updatefeed.ErrLocalImageImport):
		return &updateprotocol.Error{Code: "LOCAL_IMAGE_IMPORT_FAILED", Message: "镜像已下载，但无法导入宿主 Docker，请检查 Docker 状态后重试"}
	default:
		var typed *updateprotocol.Error
		if errors.As(err, &typed) && contains([]string{"PLAN_STALE", "AUTH_STALE", "UPDATE_BUSY"}, typed.Code) {
			return fault(typed.Code).(*updateprotocol.Error)
		}
		return &updateprotocol.Error{Code: "SOURCE_UNAVAILABLE", Message: "下载未完成，请检查更新来源"}
	}
}
func (e *Engine) Apply(ctx context.Context, id, planID, hash string, a updateprotocol.Actor) (Operation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	o, existing, err := e.existing(id, "apply", planID, hash, a)
	if err != nil || existing {
		return o, err
	}
	p, err := e.readPlan(planID, hash, a)
	if err != nil {
		return Operation{}, err
	}
	if len(p.Blockers) > 0 {
		return o, fault("UPDATE_INCOMPATIBLE")
	}
	if e.active != "" || len(e.downloads) > 0 || e.pendingRecovery() {
		return o, fault("UPDATE_BUSY")
	}
	bundle, err := e.loadBundle(p)
	if os.IsNotExist(err) {
		bundle, err = e.bindCachedPlan(ctx, id, p)
	}
	if err != nil {
		return o, err
	}
	if bundle.Release.ManifestDigest != p.ManifestDigest {
		return o, fault("PLAN_STALE")
	}
	lock, err := e.Store.Lock()
	if err != nil {
		return o, fault("UPDATE_BUSY")
	}
	b, err := e.Runtime.Baseline(ctx)
	if err != nil || !reflect.DeepEqual(b, p.Baseline) {
		lock.Close()
		return o, fault("PLAN_STALE")
	}
	if checker, ok := e.Runtime.(interface {
		Preflight(context.Context, updatefeed.Release, Baseline) []string
	}); ok && len(checker.Preflight(ctx, p.Release, b)) > 0 {
		lock.Close()
		return o, fault("UPDATE_INCOMPATIBLE")
	}
	if err = e.Runtime.Revalidate(ctx, a, b); err != nil {
		lock.Close()
		return o, fault("AUTH_STALE")
	}
	cat, err := e.freshCatalog(ctx, a)
	if err != nil {
		lock.Close()
		return o, err
	}
	valid := false
	for _, r := range cat.Releases {
		if r.ID == p.ReleaseID && r.ManifestDigest == p.Release.ManifestDigest && !r.Revoked {
			valid = true
		}
	}
	if !valid {
		lock.Close()
		return o, fault("PLAN_STALE")
	}
	var previous Generation
	if err = e.Store.Read("active.json", &previous); err != nil {
		lock.Close()
		return o, err
	}
	previous.Baseline = b
	o, _, err = e.begin(id, "apply", p, a)
	if err != nil {
		lock.Close()
		return o, err
	}
	o.Previous = previous
	o.Phase = "awaiting_approval"
	if err = e.save(&o); err != nil {
		lock.Close()
		return o, err
	}
	e.active = id
	runOperation := o
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			lock.Close()
			e.mu.Lock()
			e.active = ""
			e.mu.Unlock()
		}()
		e.execute(context.Background(), &runOperation, bundle)
	}()
	return o, nil
}
func (e *Engine) step(o *Operation, phase string) error {
	o.Phase = phase
	if err := e.save(o); err != nil {
		return err
	}
	if e.Fault != nil {
		return e.Fault(phase)
	}
	return nil
}
func (e *Engine) execute(ctx context.Context, o *Operation, bundle updatefeed.Bundle) {
	err := e.run(ctx, o, bundle)
	if err == nil {
		return
	}
	if errors.Is(err, ErrSimulatedCrash) {
		return
	}
	if o.Phase == "draining" || o.Phase == "awaiting_approval" {
		if restoreErr := e.restoreUnstopped(ctx, o); restoreErr != nil {
			slog.Error("updater: restoreUnstopped failed", "operationId", o.OperationID, "error", restoreErr)
		}
		return
	}
	if o.Committed {
		o.Phase = "recovery_required"
		o.Error = &updateprotocol.Error{Code: "RECOVERY_REQUIRED", Message: "当前数据库已提交，请从维护入口核对恢复"}
		if saveErr := e.save(o); saveErr != nil {
			slog.Error("updater: failed to persist recovery_required state", "operationId", o.OperationID, "error", saveErr)
		}
		return
	}
	if rbErr := e.rollback(ctx, o); rbErr != nil {
		slog.Error("updater: rollback failed", "operationId", o.OperationID, "error", rbErr)
	}
}

var ErrSimulatedCrash = errors.New("injected process interruption")

func (e *Engine) run(ctx context.Context, o *Operation, bundle updatefeed.Bundle) error {
	if err := e.step(o, "draining"); err != nil {
		return err
	}
	if err := e.Store.Put("maintenance.json", map[string]any{"operationId": o.OperationID, "generation": o.Previous.Generation, "maintenance": true, "committed": false}); err != nil {
		return err
	}
	if err := e.Runtime.Drain(ctx, o.OperationID, o.Actor); err != nil {
		return err
	}
	if err := e.step(o, "stopping"); err != nil {
		return err
	}
	if err := e.Runtime.Stop(ctx, o.Previous); err != nil {
		return err
	}
	if err := e.step(o, "checkpointing"); err != nil {
		return err
	}
	checkpoint, err := e.Runtime.Checkpoint(ctx, o.Previous, o.OperationID)
	if err != nil {
		return err
	}
	if err = e.step(o, "migrating"); err != nil {
		return err
	}
	o.Candidate, err = e.Runtime.Candidate(ctx, o.Previous, bundle, checkpoint)
	if err != nil {
		return err
	}
	if err = e.step(o, "validating"); err != nil {
		return err
	}
	if err = e.Runtime.Verify(ctx, o.Candidate); err != nil {
		return err
	}
	if err = e.step(o, "switching"); err != nil {
		return err
	}
	if err = e.Store.Put("active.json", o.Candidate); err != nil {
		return err
	}
	if err = e.Runtime.Start(ctx, o.Candidate); err != nil {
		return err
	}
	if err = e.Runtime.Verify(ctx, o.Candidate); err != nil {
		return err
	}
	// Separate monotonic commit marker survives a damaged operation snapshot.
	if err = e.Store.Put("operations/"+o.OperationID+"/committed.json", map[string]any{"generation": o.Candidate.Generation, "at": e.now()}); err != nil {
		return err
	}
	o.Committed = true
	if err = e.step(o, "committed"); err != nil {
		return err
	}
	if err = e.Store.Put("maintenance.json", map[string]any{"operationId": o.OperationID, "generation": o.Candidate.Generation, "maintenance": true, "committed": true}); err != nil {
		return err
	}
	if err = e.Store.Put("maintenance.json", map[string]any{"operationId": o.OperationID, "generation": o.Candidate.Generation, "maintenance": false, "committed": true}); err != nil {
		return err
	}
	if err = e.Runtime.Open(ctx, o.Candidate); err != nil {
		return err
	}
	o.Result = map[string]any{"version": o.Candidate.Version, "generation": o.Candidate.Generation}
	return e.step(o, "succeeded")
}
func (e *Engine) rollback(ctx context.Context, o *Operation) error {
	e.step(o, "rolling_back")
	var err error
	if o.Candidate.Generation != "" {
		err = e.Runtime.Stop(ctx, o.Candidate)
	}
	if err == nil {
		err = e.Store.Put("active.json", o.Previous)
	}
	if err == nil {
		err = e.Runtime.Start(ctx, o.Previous)
	}
	if err == nil {
		err = e.Runtime.Verify(ctx, o.Previous)
	}
	if err == nil {
		err = e.Store.Put("maintenance.json", map[string]any{"generation": o.Previous.Generation, "maintenance": false, "committed": false})
	}
	if err == nil {
		err = e.Runtime.Open(ctx, o.Previous)
	}
	if err != nil {
		o.Phase = "recovery_required"
		o.RecoveryActions = []string{"resume-precommit-recovery"}
		o.Error = &updateprotocol.Error{Code: "RECOVERY_REQUIRED", Message: "自动恢复未完成，请在服务器核对"}
	} else {
		o.Phase = "rolled_back"
		o.Error = &updateprotocol.Error{Code: "CANDIDATE_FAILED", Message: "安装未完成，已恢复原版本"}
	}
	saveErr := e.save(o)
	if err != nil {
		return err
	}
	return saveErr
}

// RecoverPending reconciles durable authority before accepting any new install.
func (e *Engine) RecoverPending(ctx context.Context) error {
	lock, err := e.Store.Lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	var enableState enableRecoveryState
	if err = e.Store.Read("enable-state.json", &enableState); err == nil {
		if enableState.Phase == "committed" {
			var reg Registration
			if e.Store.Read("registration.json", &reg) != nil || resumeCommittedEnable(ctx, e.Store, reg, e.Runtime, enableState) != nil {
				return fault("RECOVERY_REQUIRED")
			}
		} else if enableState.Phase != "succeeded" {
			return fault("RECOVERY_REQUIRED")
		}
	} else if !os.IsNotExist(err) {
		return fault("RECOVERY_REQUIRED")
	}
	entries, err := os.ReadDir(filepath.Join(e.Store.root, "operations"))
	if os.IsNotExist(err) {
		return e.Store.Put("startup-recovery-required.json", map[string]any{"resolved": true, "at": e.now()})
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		o, er := e.load(entry.Name())
		if er != nil {
			return fault("RECOVERY_REQUIRED")
		}
		if e.recoveryResolved(o.OperationID) || contains([]string{"succeeded", "rolled_back", "failed", "cancelled", "prepared", "planned", "blocked"}, o.Phase) {
			continue
		}
		if o.Kind == "source" && o.Phase == "committing_source" {
			if er = e.recoverSourceCommit(&o); er != nil {
				return er
			}
			continue
		}
		if o.Kind != "apply" && o.Kind != "recovery" && !(o.Kind == "repair" && o.Previous.Generation != "") {
			o.Phase = "failed"
			o.Error = &updateprotocol.Error{Code: "PROCESS_INTERRUPTED", Message: "维护进程中断，请重新诊断后重试"}
			if er = e.save(&o); er != nil {
				return er
			}
			continue
		}
		var marker map[string]any
		markerErr := e.Store.Read("operations/"+o.OperationID+"/committed.json", &marker)
		if markerErr != nil && !os.IsNotExist(markerErr) {
			return fault("RECOVERY_REQUIRED")
		}
		committed := markerErr == nil
		if committed || o.Committed {
			o.Committed = true
			if o.Candidate.Generation == "" {
				return fault("RECOVERY_REQUIRED")
			}
			if er = e.Runtime.Start(ctx, o.Candidate); er == nil {
				er = e.Runtime.Verify(ctx, o.Candidate)
			}
			if er == nil {
				er = e.Store.Put("active.json", o.Candidate)
			}
			if er == nil {
				er = e.Store.Put("maintenance.json", map[string]any{"generation": o.Candidate.Generation, "maintenance": false, "committed": true})
			}
			if er == nil {
				er = e.Runtime.Open(ctx, o.Candidate)
			}
			if er != nil {
				return fault("RECOVERY_REQUIRED")
			}
			e.Store.Put("active.json", o.Candidate)
			e.Store.Put("maintenance.json", map[string]any{"generation": o.Candidate.Generation, "maintenance": false, "committed": true})
			result, ok := o.Result.(map[string]any)
			if !ok {
				result = map[string]any{}
			}
			result["version"] = o.Candidate.Version
			result["generation"] = o.Candidate.Generation
			o.Result = result
			o.Error = nil
			o.RecoveryActions = []string{}
			if er = e.step(&o, "succeeded"); er != nil {
				return fault("RECOVERY_REQUIRED")
			}
			continue
		}
		if e.Store.VerifyJournal(o.OperationID) != nil {
			return fault("RECOVERY_REQUIRED")
		}
		if o.Phase == "draining" || o.Phase == "awaiting_approval" {
			if er = e.restoreUnstopped(ctx, &o); er != nil {
				return er
			}
			continue
		}
		if er = e.rollback(ctx, &o); er != nil {
			return er
		}
	}
	return e.Store.Put("startup-recovery-required.json", map[string]any{"resolved": true, "at": e.now()})
}

func sameAuthority(x, y updateprotocol.Actor) bool {
	return x.ID == y.ID && x.SecurityVersion == y.SecurityVersion && x.PermissionsVersion == y.PermissionsVersion && x.GrantID == y.GrantID && reflect.DeepEqual(x.UpdateScope, y.UpdateScope)
}

func (e *Engine) restoreUnstopped(ctx context.Context, o *Operation) error {
	err := e.Store.Put("maintenance.json", map[string]any{"operationId": o.OperationID, "generation": o.Previous.Generation, "maintenance": false, "committed": false})
	if err == nil {
		err = e.Runtime.Open(ctx, o.Previous)
	}
	if err != nil {
		o.Phase = "recovery_required"
		o.Error = &updateprotocol.Error{Code: "RECOVERY_REQUIRED", Message: "请在服务器确认原服务恢复"}
	} else {
		o.Phase = "blocked"
		o.Error = &updateprotocol.Error{Code: "DRAIN_BLOCKED", Message: "现有任务未能完成，本次安装已停止；原服务继续运行"}
	}
	saved := e.save(o)
	if err != nil {
		return err
	}
	return saved
}

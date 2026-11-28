package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/archiveio"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func extractZip(archive, destination string) ([]archiveio.File, error) {
	return archiveio.ExtractZip(archive, destination, archiveio.ArtifactLimits, true)
}

const (
	TaskQueued    = "queued"
	TaskClaimed   = "claimed"
	TaskUploaded  = "uploaded"
	TaskVerified  = "verified"
	TaskFailed    = "failed"
	TaskExpired   = "expired"
	TaskCancelled = "cancelled"

	MaxOutputBytes = 96 << 20
	maxFailLog     = 1 << 20
	maxClaimWait   = 50
)

var retryableFailures = map[string]bool{
	"BUILDER_BUILD_FAILED": true,
	"BUILDER_TIMEOUT":      true,
	"BUILDER_NETWORK":      true,
	"BUILDER_WORKDIR":      true,
}
var terminalFailures = map[string]bool{
	"BUILDER_RUNTIME_MISMATCH": true,
	"BUILDER_INPUT_INVALID":    true,
	"BUILDER_UNSUPPORTED":      true,
}

// TaskFile is one frozen input file.
type TaskFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type TaskInput struct {
	Files []TaskFile `json:"files"`
}

// TaskView is the device-facing task object from the implementation contract.
type TaskView struct {
	ID                 string    `json:"id"`
	Kind               string    `json:"kind"`
	ReleaseID          string    `json:"releaseId"`
	Generation         int64     `json:"generation"`
	BundleSHA256       string    `json:"bundleSha256"`
	ThemePackageDigest string    `json:"themePackageDigest"`
	RuntimeDigest      string    `json:"runtimeDigest"`
	Input              TaskInput `json:"input"`
	Attempt            int64     `json:"attempt"`
	LeaseExpiresAt     string    `json:"leaseExpiresAt"`
}

type taskRow struct {
	ID        string
	ReleaseID string
	State     string
	Attempt   int64
	DeviceID  string
	Lease     string
	Output    string
	OutputSHA string
}

func (s *Service) taskRoot(id string) string {
	return filepath.Join(s.DataDir, "builder", id)
}

func (s *Service) leaseTTL() time.Duration {
	if s.Lease <= 0 {
		return 15 * time.Minute
	}
	return s.Lease
}

func (s *Service) maxLease() time.Duration {
	if s.MaxLease <= 0 {
		return time.Hour
	}
	return s.MaxLease
}

func hashFile(path string) (string, int64, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", 0, e
	}
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, f)
	if e != nil {
		return "", 0, e
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// EnqueueBuild freezes the two input files on disk and creates a queued task.
// The device only ever sees these bytes.
func (s *Service) EnqueueBuild(ctx context.Context, request build.BuilderRequest) (string, error) {
	id, e := database.NewID()
	if e != nil {
		return "", e
	}
	directory := s.taskRoot(id)
	inputDirectory := filepath.Join(directory, "input")
	if e = os.MkdirAll(inputDirectory, 0700); e != nil {
		return "", e
	}
	success := false
	defer func() {
		if !success {
			os.RemoveAll(directory)
		}
	}()
	bundlePath := filepath.Join(inputDirectory, "bundle.json")
	if e = os.WriteFile(bundlePath, request.BundleJSON, 0600); e != nil {
		return "", e
	}
	themePath := filepath.Join(inputDirectory, "theme.zip")
	if e = copyFile(request.ThemeArchivePath, themePath); e != nil {
		return "", e
	}
	files := make([]TaskFile, 0, 2)
	for _, entry := range []struct{ name, path string }{{"bundle.json", bundlePath}, {"theme.zip", themePath}} {
		digest, size, e := hashFile(entry.path)
		if e != nil {
			return "", e
		}
		files = append(files, TaskFile{Name: entry.name, Size: size, SHA256: digest})
	}
	manifest, e := json.Marshal(TaskInput{Files: files})
	if e != nil {
		return "", e
	}
	if e = os.WriteFile(filepath.Join(inputDirectory, "manifest.json"), manifest, 0600); e != nil {
		return "", e
	}
	now := database.Now()
	_, e = s.DB.Exec(ctx, `INSERT INTO builder_tasks(id,release_id,generation,state,attempt,input_bundle_sha256,input_theme_digest,runtime_digest,created_at,updated_at) VALUES(?,?,?,?,1,?,?,?,?,?)`,
		id, request.ReleaseID, request.Generation, TaskQueued, request.BundleSHA256, request.ThemePackageDigest, request.RuntimeDigest, now, now)
	if e != nil {
		return "", e
	}
	success = true
	return id, nil
}

func copyFile(source, target string) error {
	in, e := os.Open(source)
	if e != nil {
		return e
	}
	defer in.Close()
	out, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, copyError := io.Copy(out, io.LimitReader(in, MaxOutputBytes+1))
	if copyError == nil {
		copyError = out.Sync()
	}
	closeError := out.Close()
	if copyError != nil {
		return copyError
	}
	return closeError
}

func (s *Service) task(ctx context.Context, id string) (taskRow, error) {
	row, e := s.DB.One(ctx, "SELECT * FROM builder_tasks WHERE id=?", id)
	if e != nil {
		return taskRow{}, e
	}
	if row == nil {
		return taskRow{}, apierr.New(404, "BUILDER_TASK_NOT_FOUND", "构建任务不存在")
	}
	return taskRow{ID: row.String("id"), ReleaseID: row.String("release_id"), State: row.String("state"), Attempt: row.Int("attempt"), DeviceID: row.String("device_id"), Lease: row.String("lease_expires_at"), Output: row.String("output_path"), OutputSHA: row.String("output_sha256")}, nil
}

// expireSweep moves timed-out claims back to the queue, or to failed after the
// third attempt. It is safe to call from any request path: the conditional
// UPDATE makes concurrent sweeps idempotent.
func (s *Service) expireSweep(ctx context.Context) error {
	now := database.Now()
	if _, e := s.DB.Exec(ctx, `UPDATE builder_tasks SET state=CASE WHEN attempt>=3 THEN ? ELSE ? END,
attempt=CASE WHEN attempt>=3 THEN attempt ELSE attempt+1 END,
device_id=NULL,lease_expires_at=NULL,claimed_at=NULL,error_code=CASE WHEN attempt>=3 THEN 'BUILDER_TASK_TIMEOUT' ELSE '' END,
error_message=CASE WHEN attempt>=3 THEN '构建设备多次超时' ELSE '' END,updated_at=?
WHERE state=? AND lease_expires_at IS NOT NULL AND lease_expires_at<=?`, TaskFailed, TaskQueued, now, TaskClaimed, now); e != nil {
		return e
	}
	return nil
}

func (s *Service) taskView(ctx context.Context, id string) (TaskView, error) {
	row, e := s.DB.One(ctx, "SELECT * FROM builder_tasks WHERE id=?", id)
	if e != nil {
		return TaskView{}, e
	}
	if row == nil {
		return TaskView{}, apierr.New(404, "BUILDER_TASK_NOT_FOUND", "构建任务不存在")
	}
	raw, e := os.ReadFile(filepath.Join(s.taskRoot(id), "input", "manifest.json"))
	if e != nil {
		return TaskView{}, e
	}
	var input TaskInput
	if e = json.Unmarshal(raw, &input); e != nil {
		return TaskView{}, e
	}
	return TaskView{ID: row.String("id"), Kind: "build", ReleaseID: row.String("release_id"), Generation: row.Int("generation"), BundleSHA256: row.String("input_bundle_sha256"), ThemePackageDigest: row.String("input_theme_digest"), RuntimeDigest: row.String("runtime_digest"), Input: input, Attempt: row.Int("attempt"), LeaseExpiresAt: row.String("lease_expires_at")}, nil
}

// Claim returns the device's live task or claims the oldest queued one. Waiting
// polls with a short transaction; it never holds a write lock while sleeping.
func (s *Service) Claim(ctx context.Context, device database.Row, waitSeconds int) (*TaskView, error) {
	if waitSeconds < 0 || waitSeconds > maxClaimWait {
		return nil, apierr.New(400, "VALIDATION", "等待时长超出范围")
	}
	if s.Drifted(device) {
		return nil, apierr.New(409, "BUILDER_DEVICE_DRIFTED", "设备源码或运行时与登记不符，请重新配对")
	}
	if live, e := s.liveTask(ctx, device.String("id")); e != nil || live != nil {
		return live, e
	}
	deadline := time.Now().Add(time.Duration(waitSeconds) * time.Second)
	for {
		if e := s.expireSweep(ctx); e != nil {
			return nil, e
		}
		id, e := s.claimOnce(ctx, device.String("id"))
		if e != nil {
			return nil, e
		}
		if id != "" {
			view, e := s.taskView(ctx, id)
			return &view, e
		}
		if waitSeconds == 0 || time.Now().After(deadline) {
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (s *Service) liveTask(ctx context.Context, deviceID string) (*TaskView, error) {
	row, e := s.DB.One(ctx, "SELECT id FROM builder_tasks WHERE device_id=? AND state=? AND lease_expires_at>? ORDER BY claimed_at DESC LIMIT 1", deviceID, TaskClaimed, database.Now())
	if e != nil || row == nil {
		return nil, e
	}
	view, e := s.taskView(ctx, row.String("id"))
	if e != nil {
		return nil, e
	}
	return &view, nil
}

func (s *Service) claimOnce(ctx context.Context, deviceID string) (string, error) {
	now := time.Now().UTC()
	result, e := s.DB.Exec(ctx, `UPDATE builder_tasks SET state=?,device_id=?,claimed_at=?,lease_expires_at=?,updated_at=?
WHERE id=(SELECT id FROM builder_tasks WHERE state=? ORDER BY created_at LIMIT 1) AND state=?`,
		TaskClaimed, deviceID, stamp(now), stamp(now.Add(s.leaseTTL())), database.Now(), TaskQueued, TaskQueued)
	if e != nil {
		return "", e
	}
	if n, e := result.RowsAffected(); e != nil || n != 1 {
		return "", e
	}
	row, e := s.DB.One(ctx, "SELECT id FROM builder_tasks WHERE device_id=? AND state=? ORDER BY claimed_at DESC LIMIT 1", deviceID, TaskClaimed)
	if e != nil || row == nil {
		return "", e
	}
	return row.String("id"), nil
}

// Renew extends a lease to 15 minutes, capped at 60 minutes after the claim.
func (s *Service) Renew(ctx context.Context, device database.Row, id string) (string, error) {
	now := time.Now().UTC()
	task, e := s.task(ctx, id)
	if e != nil {
		return "", e
	}
	if task.DeviceID != device.String("id") {
		return "", apierr.New(403, "BUILDER_TASK_FORBIDDEN", "任务不属于当前设备")
	}
	if task.State != TaskClaimed || task.Lease <= stamp(now) {
		return "", apierr.New(409, "BUILDER_TASK_LEASE_LOST", "租约已过期，请重新领取")
	}
	row, e := s.DB.One(ctx, "SELECT claimed_at FROM builder_tasks WHERE id=?", id)
	if e != nil {
		return "", e
	}
	claimed, e := time.Parse(time.RFC3339Nano, row.String("claimed_at"))
	if e != nil {
		return "", e
	}
	cap := claimed.Add(s.maxLease())
	next := now.Add(s.leaseTTL())
	if next.After(cap) {
		next = cap
	}
	if !next.After(now) {
		return "", apierr.New(409, "BUILDER_TASK_LEASE_LOST", "租约已达上限，请尽快完成或上报失败")
	}
	if _, e = s.DB.Exec(ctx, "UPDATE builder_tasks SET lease_expires_at=?,updated_at=? WHERE id=? AND state=?", stamp(next), database.Now(), id, TaskClaimed); e != nil {
		return "", e
	}
	return stamp(next), nil
}

// Fail records a device-reported failure. Retryable codes requeue until the
// third attempt; terminal codes stop the release immediately.
func (s *Service) Fail(ctx context.Context, device database.Row, id, code, message, log string) (string, error) {
	if len(log) > maxFailLog {
		return "", apierr.New(413, "BUILDER_LOG_TOO_LARGE", "构建日志超过 1 MiB")
	}
	if !retryableFailures[code] && !terminalFailures[code] {
		return "", apierr.New(400, "VALIDATION", "失败原因码无效")
	}
	task, e := s.task(ctx, id)
	if e != nil {
		return "", e
	}
	if task.DeviceID != device.String("id") {
		return "", apierr.New(403, "BUILDER_TASK_FORBIDDEN", "任务不属于当前设备")
	}
	if task.State == TaskVerified {
		return TaskVerified, nil
	}
	if task.State != TaskClaimed {
		return "", apierr.New(409, "BUILDER_TASK_LEASE_LOST", "租约已过期，请重新领取")
	}
	if retryableFailures[code] && task.Attempt < 3 {
		_, e = s.DB.Exec(ctx, `UPDATE builder_tasks SET state=?,device_id=NULL,lease_expires_at=NULL,claimed_at=NULL,attempt=attempt+1,error_code=?,error_message=?,error_log=?,updated_at=? WHERE id=? AND state=?`,
			TaskQueued, code, message, log, database.Now(), id, TaskClaimed)
		if e != nil {
			return "", e
		}
		return TaskQueued, nil
	}
	_, e = s.DB.Exec(ctx, `UPDATE builder_tasks SET state=?,error_code=?,error_message=?,error_log=?,lease_expires_at=NULL,updated_at=? WHERE id=? AND state=?`,
		TaskFailed, code, message, log, database.Now(), id, TaskClaimed)
	if e != nil {
		return "", e
	}
	return TaskFailed, nil
}

// AwaitBuild blocks a release worker until the device result is verified.
func (s *Service) AwaitBuild(ctx context.Context, id string) (string, json.RawMessage, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		if e := s.expireSweep(ctx); e != nil {
			return "", nil, e
		}
		row, e := s.DB.One(ctx, "SELECT state,output_path,error_code,error_message FROM builder_tasks WHERE id=?", id)
		if e != nil {
			return "", nil, e
		}
		if row == nil {
			return "", nil, apierr.New(404, "BUILDER_TASK_NOT_FOUND", "构建任务不存在")
		}
		switch row.String("state") {
		case TaskVerified:
			identity, e := s.builtByIdentity(ctx, id)
			if e != nil {
				return "", nil, e
			}
			return row.String("output_path"), identity, nil
		case TaskFailed, TaskExpired:
			code := row.String("error_code")
			if code == "" {
				code = "BUILDER_TASK_FAILED"
			}
			message := row.String("error_message")
			if message == "" {
				message = "本机构建未完成"
			}
			return "", nil, apierr.New(422, code, message)
		case TaskCancelled:
			return "", nil, apierr.New(409, "BUILD_CANCELLED", "构建已取消")
		}
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Service) builtByIdentity(ctx context.Context, id string) (json.RawMessage, error) {
	row, e := s.DB.One(ctx, `SELECT d.id,d.name,d.platform,d.node_version,d.arch FROM builder_tasks t JOIN builder_devices d ON d.id=t.device_id WHERE t.id=?`, id)
	if e != nil {
		return nil, e
	}
	identity := map[string]any{"type": "builder", "deviceId": "", "name": "", "platform": "", "nodeVersion": "", "arch": ""}
	if row != nil {
		identity["deviceId"] = row.String("id")
		identity["name"] = row.String("name")
		identity["platform"] = row.String("platform")
		identity["nodeVersion"] = row.String("node_version")
		identity["arch"] = row.String("arch")
	}
	return json.Marshal(identity)
}

// InputFile opens one frozen input for a device that owns the task.
func (s *Service) InputFile(ctx context.Context, device database.Row, id, name string) (string, TaskFile, error) {
	if name != "bundle.json" && name != "theme.zip" {
		return "", TaskFile{}, apierr.New(404, "BUILDER_TASK_NOT_FOUND", "输入文件不存在")
	}
	task, e := s.task(ctx, id)
	if e != nil {
		return "", TaskFile{}, e
	}
	if task.DeviceID != device.String("id") {
		return "", TaskFile{}, apierr.New(403, "BUILDER_TASK_FORBIDDEN", "任务不属于当前设备")
	}
	if task.State != TaskClaimed {
		return "", TaskFile{}, apierr.New(409, "BUILDER_TASK_LEASE_LOST", "任务不在领取状态")
	}
	if task.Lease <= database.Now() {
		return "", TaskFile{}, apierr.New(409, "BUILDER_TASK_LEASE_LOST", "租约已过期，请重新领取")
	}
	view, e := s.taskView(ctx, id)
	if e != nil {
		return "", TaskFile{}, e
	}
	for _, file := range view.Input.Files {
		if file.Name == name {
			return filepath.Join(s.taskRoot(id), "input", name), file, nil
		}
	}
	return "", TaskFile{}, apierr.New(404, "BUILDER_TASK_NOT_FOUND", "输入文件不存在")
}

// Store validates and commits one uploaded artifact. Every byte is rechecked
// here; a device claim is not evidence that the zip is safe.
func (s *Service) Store(ctx context.Context, device database.Row, id string, body io.Reader, declared string) (string, error) {
	task, e := s.task(ctx, id)
	if e != nil {
		return "", e
	}
	if task.DeviceID != device.String("id") {
		return "", apierr.New(403, "BUILDER_TASK_FORBIDDEN", "任务不属于当前设备")
	}
	if task.State == TaskVerified {
		if task.OutputSHA == declared {
			return TaskVerified, nil
		}
		return "", apierr.New(409, "BUILDER_ALREADY_VERIFIED", "任务已验证，拒绝不同摘要的二次上传")
	}
	if task.State != TaskClaimed || task.Lease <= database.Now() {
		return "", apierr.New(409, "BUILDER_TASK_LEASE_LOST", "租约已过期，请重新领取")
	}
	if len(declared) != 64 || !digestPattern.MatchString(declared) {
		return "", apierr.New(400, "VALIDATION", "缺少有效的产物摘要")
	}
	directory := s.taskRoot(id)
	temporary := filepath.Join(directory, "output.tmp")
	f, e := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return "", e
	}
	hash := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, MaxOutputBytes+1))
	syncError := f.Sync()
	f.Close()
	if e != nil {
		os.Remove(temporary)
		return "", e
	}
	if n > MaxOutputBytes {
		os.Remove(temporary)
		return "", apierr.New(413, "BUILDER_OUTPUT_TOO_LARGE", "构建产物超过 96 MiB")
	}
	if syncError != nil {
		os.Remove(temporary)
		return "", syncError
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != declared {
		os.Remove(temporary)
		return "", apierr.New(422, "BUILDER_OUTPUT_INVALID", "产物摘要与上报不一致")
	}
	dist := filepath.Join(directory, "verify")
	os.RemoveAll(dist)
	if _, e = extractZip(temporary, dist); e != nil {
		os.Remove(temporary)
		os.RemoveAll(dist)
		return "", apierr.New(422, "BUILDER_OUTPUT_INVALID", "产物归档无效或超过处理限制")
	}
	bundleJSON, e := os.ReadFile(filepath.Join(directory, "input", "bundle.json"))
	if e != nil {
		return "", e
	}
	if s.ValidateArtifact == nil {
		return "", apierr.New(503, "BUILDER_UNAVAILABLE", "产物校验尚未配置")
	}
	if e = s.ValidateArtifact(task.ReleaseID, bundleJSON, dist); e != nil {
		os.Remove(temporary)
		os.RemoveAll(dist)
		message := "产物未通过服务端校验"
		var public interface {
			error
			ErrorCode() string
		}
		if errors.As(e, &public) {
			message = "产物未通过服务端校验：" + public.Error()
		}
		_, _ = s.DB.Exec(ctx, "UPDATE builder_tasks SET state=?,error_code='BUILDER_OUTPUT_INVALID',error_message=?,updated_at=? WHERE id=? AND state=?", TaskFailed, message, database.Now(), id, TaskClaimed)
		return "", apierr.New(422, "BUILDER_OUTPUT_INVALID", message)
	}
	output := filepath.Join(directory, "output.zip")
	if e = os.Rename(temporary, output); e != nil {
		return "", e
	}
	os.RemoveAll(dist)
	if _, e = s.DB.Exec(ctx, "UPDATE builder_tasks SET state=?,output_sha256=?,output_path=?,error_code='',error_message='',updated_at=? WHERE id=? AND state=?", TaskVerified, actual, output, database.Now(), id, TaskClaimed); e != nil {
		return "", e
	}
	return TaskVerified, nil
}

// TaskSummaries lists task metadata for the admin page.
func (s *Service) TaskSummaries(ctx context.Context, state string, limit int) ([]map[string]any, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := "SELECT t.*,coalesce(d.name,'') device_name FROM builder_tasks t LEFT JOIN builder_devices d ON d.id=t.device_id"
	args := []any{}
	if state != "" {
		query += " WHERE t.state=?"
		args = append(args, state)
	}
	query += " ORDER BY t.created_at DESC LIMIT ?"
	args = append(args, limit)
	rows, e := s.DB.Query(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{
			"id": row.String("id"), "releaseId": row.String("release_id"), "generation": row.Int("generation"),
			"state": row.String("state"), "attempt": row.Int("attempt"), "deviceName": row.String("device_name"),
			"createdAt": row.String("created_at"), "updatedAt": row.String("updated_at"),
			"errorCode": row.String("error_code"), "errorMessage": row.String("error_message"),
		})
	}
	return out, nil
}

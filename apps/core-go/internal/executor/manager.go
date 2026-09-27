package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
)

// Template is configuration already resolved against a named controller. Its
// digests are frozen on enqueue, never looked up again when resuming a task.
type TemplateBinding struct {
	Client                           *Client
	ExecutorDigest, ResourceRevision string
	MaxInputBytes, MaxOutputBytes    int64
}
type Manager struct {
	DB                      *database.Store
	Root                    string
	Bindings                map[string]TemplateBinding
	HistoricalBuildRuntimes map[string]TemplateBinding
	CurrentBuildRuntime     string
	ResolveUploadSecrets    func(context.Context, runner.Request) (json.RawMessage, time.Time, error)
	locks                   [64]sync.Mutex
	runtimeMu               sync.Mutex
	runtimePins             map[runtimePinKey]runtimePin
}

func (m *Manager) Initialize(ctx context.Context) error {
	if m.DB == nil || m.Root == "" {
		return errors.New("executor manager configuration required")
	}
	if e := os.MkdirAll(m.Root, 0700); e != nil {
		return e
	}
	epoch, e := m.DB.One(ctx, "SELECT epoch FROM go_execution_state WHERE id=1")
	if e != nil {
		return e
	}
	seen := map[*Client]bool{}
	for _, b := range m.Bindings {
		if b.Client == nil {
			return errors.New("executor client required")
		}
		if !seen[b.Client] {
			if e = b.Client.RegisterEpoch(ctx, epoch.String("epoch"), ""); e != nil {
				return e
			}
			seen[b.Client] = true
		}
	}
	return m.initializeRuntimePins(ctx)
}
func (m *Manager) Enqueue(ctx context.Context, kind, input string) (string, error) {
	return m.EnqueueLinked(ctx, kind, input, nil)
}

// EnqueueLinked commits the executor identity and the caller's durable task
// mapping together, so recovery cannot lose ownership of a submitted task.
func (m *Manager) EnqueueLinked(ctx context.Context, kind, input string, link func(context.Context, string) error) (string, error) {
	return m.enqueue(ctx, kind, input, "", "", nil, link)
}

func (m *Manager) EnqueueUploadLinked(ctx context.Context, input, policy, secretRef string, link func(context.Context, string) error) (string, error) {
	return m.enqueue(ctx, "upload", input, policy, secretRef, nil, link)
}

// EnqueueFrozenLinked is used only by configured historical processor adapters.
// It retains the common task owner/client while pinning the requested image.
func (m *Manager) EnqueueFrozenLinked(ctx context.Context, kind, input string, binding TemplateBinding, link func(context.Context, string) error) (string, error) {
	return m.enqueue(ctx, kind, input, "", "", &binding, link)
}
func (m *Manager) enqueue(ctx context.Context, kind, input, policy, secretRef string, frozen *TemplateBinding, link func(context.Context, string) error) (string, error) {
	b, ok := m.Bindings[kind]
	if !ok {
		return "", apierr.New(503, "EXECUTOR_UNAVAILABLE", "此任务的执行服务尚未配置")
	}
	if frozen != nil {
		if frozen.Client == nil || frozen.Client.instance != b.Client.instance || frozen.Client.base != b.Client.base || frozen.MaxInputBytes <= 0 || frozen.MaxOutputBytes <= 0 {
			return "", errors.New("frozen executor binding mismatch")
		}
		b = *frozen
	}
	var negotiationError error
	b, negotiationError = m.bindingForEnqueue(ctx, kind, b)
	if negotiationError != nil {
		return "", negotiationError
	}
	id, e := database.NewID()
	if e != nil {
		return "", e
	}
	dir := filepath.Join(m.Root, id)
	if e := os.Mkdir(dir, 0700); e != nil {
		return "", e
	}
	success := false
	defer func() {
		if !success {
			os.RemoveAll(dir)
		}
	}()
	source, e := os.Open(input)
	if e != nil {
		return "", e
	}
	defer source.Close()
	out, e := os.OpenFile(filepath.Join(dir, "input"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return "", e
	}
	hash := sha256.New()
	n, e := io.Copy(io.MultiWriter(out, hash), io.LimitReader(source, maxInputBytes(kind, b)+1))
	syncErr := out.Sync()
	out.Close()
	if e != nil {
		return "", e
	}
	if syncErr != nil {
		return "", syncErr
	}
	if n > maxInputBytes(kind, b) {
		return "", apierr.New(413, "EXECUTOR_INPUT_LIMIT", "任务输入超过执行器限制")
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	e = m.DB.Tx(ctx, func(ctx context.Context) error {
		epoch, e := m.DB.One(ctx, "SELECT epoch FROM go_execution_state WHERE id=1")
		if e != nil {
			return e
		}
		request := runner.Request{SchemaVersion: 2, InstanceID: b.Client.instance, ExecutionEpoch: epoch.String("epoch"), JobID: id, Attempt: 1, Fence: 1, Kind: kind, UploadPolicyRef: policy, SecretRef: secretRef, InputDigest: digest, ExecutorDigest: b.ExecutorDigest, ResourceRevision: b.ResourceRevision}
		if e = request.Validate(); e != nil {
			return e
		}
		_, e = m.DB.Exec(ctx, `INSERT INTO go_executor_tasks(id,kind,input_path,input_digest,executor_digest,resource_revision,instance_id,epoch,attempt,fence,execution_key,state,created_at,updated_at,upload_policy_ref,secret_ref,max_input_bytes,max_output_bytes) VALUES(?,?,?,?,?,?,?,?,?,?,?,'queued',?,?,?,?,?,?)`, id, kind, filepath.Join(dir, "input"), digest, b.ExecutorDigest, b.ResourceRevision, b.Client.instance, request.ExecutionEpoch, 1, 1, request.Key(), database.Now(), database.Now(), policy, secretRef, maxInputBytes(kind, b), b.MaxOutputBytes)
		if e == nil && link != nil {
			e = link(ctx, id)
		}
		return e
	})
	if e != nil {
		return "", e
	}
	success = true
	return id, nil
}
func taskRequest(row database.Row) runner.Request {
	return runner.Request{SchemaVersion: 2, InstanceID: row.String("instance_id"), ExecutionEpoch: row.String("epoch"), JobID: row.String("id"), Attempt: uint32(row.Int("attempt")), Fence: uint64(row.Int("fence")), Kind: row.String("kind"), UploadPolicyRef: row.String("upload_policy_ref"), SecretRef: row.String("secret_ref"), InputDigest: row.String("input_digest"), ExecutorDigest: row.String("executor_digest"), ResourceRevision: row.String("resource_revision")}
}

// Reconcile advances the same attempt. Any transport ambiguity remains pending;
// it is never interpreted as a failed side effect or permission to execute twice.
func (m *Manager) Reconcile(ctx context.Context, id string) error {
	keyHash := sha256.Sum256([]byte(id))
	lock := &m.locks[int(keyHash[0])%len(m.locks)]
	lock.Lock()
	defer lock.Unlock()
	row, e := m.DB.One(ctx, "SELECT * FROM go_executor_tasks WHERE id=?", id)
	if e != nil {
		return e
	}
	if row == nil {
		return errors.New("executor task missing")
	}
	disposable, e := m.disposalDue(ctx, id)
	if e != nil {
		return e
	}
	if disposable {
		binding, ok := m.Bindings[row.String("kind")]
		if row.String("kind") != "render" || !ok || binding.Client == nil || binding.Client.instance != row.String("instance_id") {
			return errors.New("invalid disposable executor ownership")
		}
	}
	if row.String("state") == "released" {
		if disposable {
			return m.releaseDiscardLocked(ctx, id)
		}
		return nil
	}
	if row.String("state") == "accepted" || row.String("state") == "failed" || row.String("state") == "cancelled" {
		if row.Bool("acknowledged") {
			if disposable {
				return m.releaseDiscardLocked(ctx, id)
			}
			return nil
		}
		binding, ok := m.Bindings[row.String("kind")]
		if !ok {
			return errors.New("original executor unavailable")
		}
		var receipt runner.Record
		if e = json.Unmarshal([]byte(row.String("receipt")), &receipt); e != nil {
			return e
		}
		if e = binding.Client.Acknowledge(ctx, receipt.Key, receipt.Request.ExecutionEpoch, receipt.Request.Fence, receipt.OutputDigest); e != nil {
			return nil // receipt remains unacknowledged for the background reconciler
		}
		_, e = m.DB.Exec(ctx, "UPDATE go_executor_tasks SET acknowledged=1 WHERE id=? AND fence=?", id, row.Int("fence"))
		if e == nil && disposable {
			return m.releaseDiscardLocked(ctx, id)
		}
		return e
	}
	binding, ok := m.Bindings[row.String("kind")]
	if !ok || binding.Client.instance != row.String("instance_id") {
		return apierr.New(503, "EXECUTOR_UNAVAILABLE", "原任务的执行服务暂不可用")
	}
	if row.Int("max_output_bytes") > 0 {
		binding.MaxOutputBytes = row.Int("max_output_bytes")
	}
	request := taskRequest(row)
	var receipt *runner.Record
	if row.String("state") == "queued" {
		digest, e := binding.Client.PutFile(ctx, row.String("input_path"))
		if e != nil {
			return e
		}
		if digest != request.InputDigest {
			return errors.New("durable executor input changed")
		}
		receipt, e = binding.Client.Submit(ctx, request)
		if e != nil {
			return e
		}
	} else {
		receipt, e = binding.Client.Get(ctx, request.Key())
		if e != nil {
			return e
		}
	}
	if receipt.Request != request {
		return errors.New("executor resumed receipt identity mismatch")
	}
	if disposable && receipt.State != runner.Succeeded && receipt.State != runner.Failed && receipt.State != runner.Cancelled {
		if e = binding.Client.Cancel(ctx, request); e != nil {
			return e
		}
		receipt, e = binding.Client.Get(ctx, request.Key())
		if e != nil {
			return e
		}
		if receipt.Request != request {
			return errors.New("cancelled preview receipt identity mismatch")
		}
	}
	if request.Kind == "upload" && receipt.State == runner.Queued {
		if m.ResolveUploadSecrets == nil {
			return apierr.New(503, "UPLOAD_CREDENTIALS_UNAVAILABLE", "上传凭据暂不可用")
		}
		credentials, expiry, err := m.ResolveUploadSecrets(ctx, request)
		if err != nil {
			return err
		}
		if expiry.After(time.Now().Add(14 * time.Minute)) {
			expiry = time.Now().Add(14 * time.Minute)
		}
		err = binding.Client.PutSecrets(ctx, request, credentials, expiry)
		clear(credentials)
		if err != nil {
			// The scheduler may start immediately after the queued GET. A
			// rejected redundant secret PUT does not authorize cancellation.
			latest, lookupErr := binding.Client.Get(ctx, request.Key())
			if lookupErr != nil || latest.Request != request || latest.State == runner.Queued {
				return err
			}
			receipt = latest
		}
	}
	bytes, e := json.Marshal(receipt)
	if e != nil {
		return e
	}
	state := string(receipt.State)
	if receipt.State == runner.Queued {
		state = "submitted"
	}
	output := ""
	if receipt.State == runner.Succeeded {
		output = filepath.Join(m.Root, id, "output")
		if _, e = os.Stat(output); e == nil {
			f, e := os.Open(output)
			if e != nil {
				return e
			}
			hash := sha256.New()
			n, e := io.Copy(hash, io.LimitReader(f, binding.MaxOutputBytes+1))
			f.Close()
			if e != nil || n != receipt.OutputSize || hex.EncodeToString(hash.Sum(nil)) != receipt.OutputDigest {
				return errors.New("saved executor output checksum mismatch")
			}
		} else if !os.IsNotExist(e) {
			return e
		} else {
			if e = binding.Client.Output(ctx, *receipt, output, binding.MaxOutputBytes); e != nil {
				return e
			}
		}
		state = "accepted"
	}
	result, e := m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state=?,receipt=?,output_path=?,error_code=?,updated_at=? WHERE id=? AND fence=? AND execution_key=?", state, string(bytes), output, receipt.ErrorCode, database.Now(), id, request.Fence, request.Key())
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return errors.New("executor task ownership changed")
	}
	if state == "accepted" || state == "failed" || state == "cancelled" {
		if e = binding.Client.Acknowledge(ctx, request.Key(), request.ExecutionEpoch, request.Fence, receipt.OutputDigest); e == nil {
			_, e = m.DB.Exec(ctx, "UPDATE go_executor_tasks SET acknowledged=1 WHERE id=? AND fence=?", id, request.Fence)
			if e == nil && disposable {
				return m.releaseDiscardLocked(ctx, id)
			}
		}
		// Output has already been verified and committed locally. A lost ack
		// does not invalidate it; the background reconciler retries only ack.
		return nil
	}
	return nil
}

// awaitAttemptTimeout bounds one reconcile attempt for callers that have no
// deadline of their own. A streaming input or output transfer must still fit,
// so this is a backstop, not a task budget; request paths keep their shorter
// own deadline.
const awaitAttemptTimeout = 15 * time.Minute

// AttemptContext exposes the same backstop to callers that poll the manager
// themselves instead of using Await.
func AttemptContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, bounded := ctx.Deadline(); bounded {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, awaitAttemptTimeout)
}

func (m *Manager) Await(ctx context.Context, id string) (string, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		attempt, cancel := AttemptContext(ctx)
		e := m.Reconcile(attempt, id)
		// Read the attempt state before releasing it: a cancelled context must
		// not be reported as an executor timeout.
		expired := ctx.Err() == nil && errors.Is(attempt.Err(), context.DeadlineExceeded)
		cancel()
		if e != nil {
			if expired {
				return "", apierr.New(504, "EXECUTOR_ATTEMPT_TIMEOUT", "执行服务长时间未响应，请先核对任务结果再重试")
			}
			return "", e
		}
		row, e := m.DB.One(ctx, "SELECT state,output_path,error_code FROM go_executor_tasks WHERE id=?", id)
		if e != nil {
			return "", e
		}
		switch row.String("state") {
		case "accepted":
			return row.String("output_path"), nil
		case "failed", "cancelled":
			return "", apierr.New(503, "EXECUTOR_FAILED", "任务未完成，请检查执行资源后重试")
		case "unknown":
			return "", apierr.New(503, "EXECUTOR_UNKNOWN", "任务结果正在核对，请稍后重试")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

// Run resumes durable work after process restart. The core process lock allows
// one manager owner; controller fences protect against uncertain network writes.
func (m *Manager) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if !m.DB.ExecutionMaintenance.Enter() {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				continue
			}
		}
		rows, e := m.DB.Query(ctx, "SELECT id FROM go_executor_tasks t WHERE state NOT IN ('accepted','failed','cancelled','released') OR acknowledged=0 OR EXISTS(SELECT 1 FROM go_executor_disposals d WHERE d.executor_task_id=t.id AND d.eligible_after<=?) ORDER BY updated_at LIMIT 32", time.Now().UnixMilli())
		if e == nil {
			var group sync.WaitGroup
			slots := make(chan struct{}, 4)
			for _, row := range rows {
				select {
				case slots <- struct{}{}:
				case <-ctx.Done():
					group.Wait()
					m.DB.ExecutionMaintenance.Leave()
					return
				}
				group.Go(func() {
					defer func() { <-slots }()
					attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
					defer cancel()
					_ = m.Reconcile(attempt, row.String("id"))
				})
			}
			group.Wait()
		}
		m.DB.ExecutionMaintenance.Leave()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func maxInputBytes(kind string, b TemplateBinding) int64 {
	if b.MaxInputBytes > 0 {
		return b.MaxInputBytes
	}
	if kind == "upload" {
		return 603 << 20
	}
	if kind == "scan" || kind == "inspect" {
		return 201 << 20
	}
	return 48 << 20
}

// Release is called only after the consumer has copied/committed the validated
// result (or a synchronous preview has read it). The receipt remains a tombstone.
func (m *Manager) Release(ctx context.Context, id string) error {
	hash := sha256.Sum256([]byte(id))
	lock := &m.locks[int(hash[0])%len(m.locks)]
	lock.Lock()
	defer lock.Unlock()
	r, e := m.DB.One(ctx, "SELECT state,acknowledged FROM go_executor_tasks WHERE id=?", id)
	if e != nil {
		return e
	}
	if r == nil || r.String("state") == "released" {
		return nil
	}
	if r.String("state") != "accepted" || !r.Bool("acknowledged") {
		return nil
	}
	if _, e = m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state='released',output_path='',updated_at=? WHERE id=? AND state='accepted' AND acknowledged=1", database.Now(), id); e != nil {
		return e
	}
	return os.RemoveAll(filepath.Join(m.Root, id))
}

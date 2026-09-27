// Package uploads binds business-authorized transfers to durable isolated tasks.
package uploads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/runner"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploadtask"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Service struct {
	DB        *database.Store
	Executors *executor.Manager
	Root      string
	Keyring   func(context.Context) (security.Keyring, error)
	Policies  map[string][]string
	locks     [64]sync.Mutex
	activeMu  sync.Mutex
	active    map[string]func(context.Context) error
}
type Request struct {
	Key     string
	Plan    uploadtask.Plan
	Source  string
	Secrets uploadtask.Secrets
	Expires time.Time
	// Guard rechecks the business actor and durable worker lease; it is called
	// before submitting credentials and on every reconciliation cycle.
	Guard      func(context.Context) error
	Checkpoint func(context.Context, *runner.UploadCheckpoint) error
}

func failure(code, message string) error { return apierr.New(503, code, message) }
func (s *Service) ResolveSecrets(ctx context.Context, r runner.Request) (json.RawMessage, time.Time, error) {
	s.activeMu.Lock()
	guard := s.active[r.JobID]
	s.activeMu.Unlock()
	if guard == nil {
		return nil, time.Time{}, failure("UPLOAD_OWNER_UNAVAILABLE", "上传任务正在等待原操作恢复")
	}
	if e := guard(ctx); e != nil {
		return nil, time.Time{}, e
	}
	row, e := s.DB.One(ctx, "SELECT * FROM go_upload_tasks WHERE executor_task_id=?", r.JobID)
	if e != nil {
		return nil, time.Time{}, e
	}
	if row == nil || row.String("secret_ciphertext") == "" || s.Keyring == nil {
		return nil, time.Time{}, failure("UPLOAD_CREDENTIALS_UNAVAILABLE", "上传凭据暂不可用")
	}
	expiry, e := time.Parse(time.RFC3339Nano, row.String("secret_expires_at"))
	if e != nil || !expiry.After(time.Now()) {
		return nil, time.Time{}, failure("UPLOAD_CREDENTIALS_EXPIRED", "上传凭据已过期，请核对任务结果后重试")
	}
	ring, e := s.Keyring(ctx)
	if e != nil {
		return nil, time.Time{}, e
	}
	raw, e := cryptox.OpenSecret(ring.Keys[row.String("secret_key_id")], r.JobID, "upload", row.String("secret_key_id"), row.String("secret_ciphertext"))
	if e != nil {
		return nil, time.Time{}, failure("UPLOAD_CREDENTIALS_UNAVAILABLE", "上传凭据暂不可用")
	}
	return json.RawMessage(raw), expiry, nil
}
func (s *Service) Execute(ctx context.Context, v Request) (uploadtask.Result, error) {
	result := uploadtask.Result{}
	if s.Executors == nil || s.Keyring == nil {
		return result, failure("EXECUTOR_UNAVAILABLE", "上传执行服务尚未配置")
	}
	if v.Key == "" || v.Guard == nil {
		return result, errors.New("upload ownership required")
	}
	hash := sha256.Sum256([]byte(v.Key))
	lock := &s.locks[int(hash[0])%len(s.locks)]
	lock.Lock()
	defer lock.Unlock()
	if e := v.Guard(ctx); e != nil {
		return result, e
	}
	// A recovered multipart checkpoint may grow; it does not change the intended object.
	intent := v.Plan
	if intent.Storage != nil {
		p := *intent.Storage
		p.Checkpoint = nil
		intent.Storage = &p
	}
	encoded, e := json.Marshal(intent)
	if e != nil {
		return result, e
	}
	intentHash := sha256.Sum256(encoded)
	intentDigest := hex.EncodeToString(intentHash[:])
	row, e := s.DB.One(ctx, "SELECT * FROM go_upload_tasks WHERE task_key=?", v.Key)
	if e != nil {
		return result, e
	}
	id := ""
	if row != nil {
		if row.String("intent_digest") != intentDigest {
			return result, errors.New("frozen upload intent changed")
		}
		if row.String("result_json") != "" {
			e = json.Unmarshal([]byte(row.String("result_json")), &result)
			return result, e
		}
		id = row.String("executor_task_id")
	} else {
		policy, e := s.Policy(v.Plan)
		if e != nil {
			return result, e
		}
		if e = os.MkdirAll(s.Root, 0700); e != nil {
			return result, e
		}
		dir, e := os.MkdirTemp(s.Root, "prepare-")
		if e != nil {
			return result, e
		}
		defer os.RemoveAll(dir)
		plan, e := json.Marshal(v.Plan)
		if e != nil {
			return result, e
		}
		planPath := filepath.Join(dir, "upload.json")
		if e = os.WriteFile(planPath, plan, 0600); e != nil {
			return result, e
		}
		role := "source.bin"
		if v.Plan.Provider != nil {
			role = "artifact.zip"
		}
		input := filepath.Join(dir, "input")
		if e = executor.CreateInput(input, "upload", map[string]string{"upload.json": planPath, role: v.Source}); e != nil {
			return result, e
		}
		if !v.Expires.After(time.Now()) {
			return result, errors.New("upload credential expiry required")
		}
		secret, e := json.Marshal(v.Secrets)
		if e != nil {
			return result, e
		}
		defer clear(secret)
		ring, e := s.Keyring(ctx)
		if e != nil {
			return result, e
		}
		secretRef, e := database.NewID()
		if e != nil {
			return result, e
		}
		id, e = s.Executors.EnqueueUploadLinked(ctx, input, policy, secretRef, func(ctx context.Context, id string) error {
			ciphertext, e := cryptox.SealSecret(ring.Keys[ring.Active], id, "upload", ring.Active, string(secret))
			if e != nil {
				return e
			}
			_, e = s.DB.Exec(ctx, "INSERT INTO go_upload_tasks(task_key,executor_task_id,secret_ciphertext,secret_key_id,secret_expires_at,intent_digest,created_at) VALUES(?,?,?,?,?,?,?)", v.Key, id, ciphertext, ring.Active, v.Expires.UTC().Format(time.RFC3339Nano), intentDigest, database.Now())
			return e
		})
		if e != nil {
			return result, e
		}
	}
	s.activeMu.Lock()
	if s.active == nil {
		s.active = map[string]func(context.Context) error{}
	}
	s.active[id] = v.Guard
	s.activeMu.Unlock()
	defer func() { s.activeMu.Lock(); delete(s.active, id); s.activeMu.Unlock() }()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	cancelOwned := func() {
		row, e := s.DB.One(context.WithoutCancel(ctx), "SELECT receipt FROM go_executor_tasks WHERE id=?", id)
		if e != nil || row == nil {
			return
		}
		var record runner.Record
		if json.Unmarshal([]byte(row.String("receipt")), &record) != nil {
			return
		}
		if binding, ok := s.Executors.Bindings["upload"]; ok {
			c, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer done()
			_ = binding.Client.Cancel(c, record.Request)
		}
	}
	for {
		if e = v.Guard(ctx); e != nil {
			cancelOwned()
			return result, e
		}
		attempt, release := executor.AttemptContext(ctx)
		reconcileErr := s.Executors.Reconcile(attempt, id)
		expired := ctx.Err() == nil && errors.Is(attempt.Err(), context.DeadlineExceeded)
		release()
		if reconcileErr != nil && expired {
			return result, apierr.New(504, "UPLOAD_ATTEMPT_TIMEOUT", "上传执行服务长时间未响应，请先核对上传结果再重试")
		}
		task, e := s.DB.One(ctx, "SELECT * FROM go_executor_tasks WHERE id=?", id)
		if e != nil {
			return result, e
		}
		var record runner.Record
		if task.String("receipt") != "" {
			if e = json.Unmarshal([]byte(task.String("receipt")), &record); e != nil {
				return result, e
			}
		}
		if record.UploadCheckpoint != nil && v.Checkpoint != nil {
			if e = v.Checkpoint(ctx, record.UploadCheckpoint); e != nil {
				cancelOwned()
				return result, e
			}
		}
		if reconcileErr != nil {
			cancelOwned()
			return result, reconcileErr
		}
		switch task.String("state") {
		case "accepted":
			raw, e := os.ReadFile(task.String("output_path"))
			if e != nil {
				return result, e
			}
			if len(raw) > 2<<20 {
				return result, errors.New("upload result too large")
			}
			if json.Unmarshal(raw, &result) != nil || result.SchemaVersion != 1 {
				return result, errors.New("upload result invalid")
			}
			if result.ErrorCode != "" || !result.Verified {
				return result, failure("UPLOAD_VERIFICATION_PENDING", "上传结果尚未确认，请核对后重试")
			}
			if e = v.Guard(ctx); e != nil {
				return result, e
			}
			_, e = s.DB.Exec(ctx, "UPDATE go_upload_tasks SET result_json=?,secret_ciphertext='',secret_key_id='' WHERE task_key=? AND executor_task_id=?", string(raw), v.Key, id)
			if e != nil {
				return result, e
			}
			_ = s.Executors.Release(context.WithoutCancel(ctx), id)
			return result, nil
		case "failed", "cancelled":
			return result, failure("UPLOAD_FAILED", "上传未完成，请核对任务结果后重试")
		case "unknown":
			return result, failure("UPLOAD_UNKNOWN", "上传结果正在核对，请稍后重试")
		}
		select {
		case <-ctx.Done():
			cancelOwned()
			return result, ctx.Err()
		case <-tick.C:
		}
	}
}

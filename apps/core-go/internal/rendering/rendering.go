// Package rendering prepares pure Node parsing outside database transactions.
package rendering

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

type Service struct {
	DB        *database.Store
	Executors *executor.Manager
	Root      string
	locks     [64]sync.Mutex
}
type referenceResult struct {
	URLs []string `json:"urls"`
}

func (s *Service) key(format, body string) string {
	digest := ""
	if s.Executors != nil {
		digest = s.Executors.Bindings["render"].ExecutorDigest
	}
	h := sha256.Sum256([]byte("media-references\x00" + digest + "\x00" + format + "\x00" + body))
	return hex.EncodeToString(h[:])
}
func (s *Service) References(ctx context.Context, format, body string) ([]string, error) {
	if body == "" {
		return []string{}, nil
	}
	key := s.key(format, body)
	cache := filepath.Join(s.Root, key+".json")
	read := func() ([]string, error) {
		b, e := readReferenceFile(cache)
		if e != nil {
			return nil, e
		}
		if len(b) > 8<<20 {
			return nil, errors.New("render reference result too large")
		}
		var out referenceResult
		if e = json.Unmarshal(b, &out); e != nil {
			return nil, e
		}
		if out.URLs == nil {
			return nil, errors.New("render reference result invalid")
		}
		return out.URLs, nil
	}
	if refs, e := read(); e == nil {
		return refs, nil
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if s.DB == nil {
		return nil, apierr.New(503, "EXECUTOR_UNAVAILABLE", "正文解析服务尚未配置")
	}
	if s.DB.InTransaction(ctx) {
		return nil, apierr.New(409, "PUBLISH_CONTENT_CHANGED", "发布内容已改变，请重新发布以完成素材检查")
	}
	if s.Executors == nil {
		return nil, apierr.New(503, "EXECUTOR_UNAVAILABLE", "正文解析服务尚未配置")
	}
	if format != "markdown" && format != "html" {
		return nil, errors.New("invalid render format")
	}
	lock := &s.locks[int(key[0])%len(s.locks)]
	lock.Lock()
	defer lock.Unlock()
	if refs, e := read(); e == nil {
		return refs, nil
	}
	if e := os.MkdirAll(s.Root, 0700); e != nil {
		return nil, e
	}
	row, e := s.DB.One(ctx, "SELECT executor_task_id FROM go_render_cache WHERE cache_key=?", key)
	if e != nil {
		return nil, e
	}
	id := ""
	if row != nil {
		id = row.String("executor_task_id")
	}
	if id == "" {
		dir, e := os.MkdirTemp(s.Root, "prepare-")
		if e != nil {
			return nil, e
		}
		defer os.RemoveAll(dir)
		b, e := json.Marshal(map[string]string{"operation": "media-references", "format": format, "body": body})
		if e != nil {
			return nil, e
		}
		path := filepath.Join(dir, "render.json")
		if e = os.WriteFile(path, b, 0600); e != nil {
			return nil, e
		}
		input := filepath.Join(dir, "input")
		if e = executor.CreateInput(input, "render", map[string]string{"render.json": path}); e != nil {
			return nil, e
		}
		id, e = s.Executors.EnqueueLinked(ctx, "render", input, func(ctx context.Context, id string) error {
			_, e := s.DB.Exec(ctx, "INSERT INTO go_render_cache VALUES(?,?,?)", key, id, database.Now())
			return e
		})
		if e != nil {
			return nil, e
		}
	}
	output, e := s.Executors.Await(ctx, id)
	if e != nil {
		return nil, e
	}
	b, e := readReferenceFile(output)
	if e != nil {
		return nil, e
	}
	if len(b) > 8<<20 {
		return nil, errors.New("render reference result too large")
	}
	var refs referenceResult
	if e = json.Unmarshal(b, &refs); e != nil || refs.URLs == nil {
		return nil, errors.New("render reference result invalid")
	}
	file, e := os.CreateTemp(s.Root, "cache-")
	if e != nil {
		return nil, e
	}
	tmp := file.Name()
	defer os.Remove(tmp)
	if _, e = file.Write(b); e == nil {
		e = file.Sync()
	}
	file.Close()
	if e != nil {
		return nil, e
	}
	if e = os.Rename(tmp, cache); e != nil {
		return nil, e
	}
	directory, e := os.Open(s.Root)
	if e != nil {
		return nil, e
	}
	e = directory.Sync()
	directory.Close()
	if e != nil {
		return nil, e
	}
	_ = s.Executors.Release(context.WithoutCancel(ctx), id)
	return refs.URLs, nil
}

func readReferenceFile(path string) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if e != nil {
		return nil, e
	}
	if len(b) > 8<<20 {
		return nil, errors.New("render reference result too large")
	}
	return b, nil
}

var taskIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)

// Retry is explicit: it releases a failed/cancelled mapping, preserving the old
// receipt. Uncertain or live attempts must be reconciled under their original key.
func (s *Service) Retry(ctx context.Context, format, body string) error {
	if s.DB == nil || s.Executors == nil {
		return apierr.New(503, "EXECUTOR_UNAVAILABLE", "正文解析服务尚未配置")
	}
	if s.DB.InTransaction(ctx) {
		return apierr.New(409, "RENDER_RETRY_UNAVAILABLE", "请在当前保存完成后重试素材检查")
	}
	key := s.key(format, body)
	lock := &s.locks[int(key[0])%len(s.locks)]
	lock.Lock()
	defer lock.Unlock()
	return s.retryLocked(ctx, key)
}

func (s *Service) retryLocked(ctx context.Context, key string) error {
	var task string
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		row, e := s.DB.One(ctx, "SELECT c.executor_task_id,t.state FROM go_render_cache c JOIN go_executor_tasks t ON t.id=c.executor_task_id WHERE c.cache_key=?", key)
		if e != nil {
			return e
		}
		if row == nil {
			return apierr.New(409, "RENDER_RETRY_UNAVAILABLE", "此素材检查没有可重试的失败记录")
		}
		if row.String("state") != "failed" && row.String("state") != "cancelled" {
			return apierr.New(409, "RENDER_RESULT_PENDING", "素材检查仍在执行或核对结果，请稍后重试")
		}
		task = row.String("executor_task_id")
		if !taskIdentifier.MatchString(task) {
			return apierr.New(409, "RENDER_RETRY_UNAVAILABLE", "素材检查任务身份无效")
		}
		if _, e = s.DB.Exec(ctx, "DELETE FROM go_render_cache WHERE cache_key=? AND executor_task_id=?", key, task); e != nil {
			return e
		}
		auditID, e := database.NewID()
		if e != nil {
			return e
		}
		_, e = s.DB.Exec(ctx, "INSERT INTO audit VALUES(?,?,?,?)", auditID, "render.retry", task, database.Now())
		return e
	})
	if e != nil {
		return e
	}
	if e = os.Remove(filepath.Join(s.Root, key+".json")); e != nil && !os.IsNotExist(e) {
		return e
	}
	return os.RemoveAll(filepath.Join(s.Executors.Root, task))
}

// ReferencesForAction permits one new parsing attempt when a previous attempt
// was already failed/cancelled on entry. A failure produced by this invocation
// remains visible, and unknown outcomes retain their original execution.
func (s *Service) ReferencesForAction(ctx context.Context, format, body string) ([]string, error) {
	if body == "" || s.DB == nil || s.Executors == nil || s.DB.InTransaction(ctx) {
		return s.References(ctx, format, body)
	}
	key := s.key(format, body)
	lock := &s.locks[int(key[0])%len(s.locks)]
	lock.Lock()
	row, e := s.DB.One(ctx, "SELECT t.state FROM go_render_cache c JOIN go_executor_tasks t ON t.id=c.executor_task_id WHERE c.cache_key=?", key)
	if e == nil && row != nil && (row.String("state") == "failed" || row.String("state") == "cancelled") {
		e = s.retryLocked(ctx, key)
	}
	lock.Unlock()
	if e != nil {
		return nil, e
	}
	return s.References(ctx, format, body)
}

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

// EnqueuePreview records the synchronous consumer's deadline in the same
// transaction as its task. A crashed HTTP process therefore cannot leave an
// unowned draft indefinitely, even if it never runs its deferred cleanup.
func (m *Manager) EnqueuePreview(ctx context.Context, input string) (string, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(2 * time.Minute)
	}
	return m.EnqueueLinked(ctx, "render", input, func(ctx context.Context, id string) error {
		_, e := m.DB.Exec(ctx, "INSERT INTO go_executor_disposals(executor_task_id,eligible_after) VALUES(?,?)", id, deadline.UnixMilli())
		return e
	})
}

// AbandonPreview ends only a previously registered synchronous consumer. The
// reconciler owns cancellation, terminal acknowledgement and durable cleanup.
func (m *Manager) AbandonPreview(ctx context.Context, id string) error {
	_, e := m.DB.Exec(ctx, "UPDATE go_executor_disposals SET eligible_after=min(eligible_after,?) WHERE executor_task_id=?", time.Now().UnixMilli(), id)
	return e
}
func (m *Manager) disposalDue(ctx context.Context, id string) (bool, error) {
	row, e := m.DB.One(ctx, "SELECT 1 FROM go_executor_disposals WHERE executor_task_id=? AND eligible_after<=?", id, time.Now().UnixMilli())
	return row != nil, e
}

// Called while holding the task lock, after remote terminal acknowledgement.
// Keep the marker until filesystem cleanup succeeds, including across crashes.
var disposableTaskID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func (m *Manager) releaseDiscardLocked(ctx context.Context, id string) error {
	if !filepath.IsAbs(m.Root) || filepath.Clean(m.Root) == string(filepath.Separator) || !disposableTaskID.MatchString(id) {
		return errors.New("invalid preview cleanup ownership")
	}

	result, e := m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state='released',output_path='',updated_at=? WHERE id=? AND acknowledged=1 AND state IN ('accepted','failed','cancelled','released')", database.Now(), id)
	if e != nil {
		return e
	}
	count, e := result.RowsAffected()
	if e != nil {
		return e
	}
	if count != 1 {
		return errors.New("preview cleanup requires terminal acknowledgement")
	}
	if e := os.RemoveAll(filepath.Join(m.Root, id)); e != nil {
		return e
	}
	_, e = m.DB.Exec(ctx, "DELETE FROM go_executor_disposals WHERE executor_task_id=?", id)
	return e
}

// Package background provides a renewable single-writer business worker lease.
package background

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"sync"
	"sync/atomic"
	"time"
)

type Class func(context.Context, string, func() bool) (bool, error)
type Scheduler struct {
	DB      *database.Store
	Ready   func(context.Context) (bool, error)
	Classes []Class
	// Once must be called serially: it owns the shared worker lease for the
	// duration of the class it runs. The rotation state is only guarded so a
	// stray concurrent call cannot corrupt the round-robin order.
	nextMu sync.Mutex
	next   int
}

func (s *Scheduler) Once(ctx context.Context) (bool, error) {
	if s.Ready != nil {
		ready, e := s.Ready(ctx)
		if e != nil || !ready {
			return false, e
		}
	}
	if len(s.Classes) == 0 {
		return false, nil
	}
	owner, e := database.NewID()
	if e != nil {
		return false, e
	}
	now := time.Now().UnixMilli()
	change, e := s.DB.Exec(ctx, "INSERT INTO worker_lock VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at WHERE worker_lock.expires_at<=?", owner, now+45000, now)
	if e != nil {
		return false, e
	}
	n, e := change.RowsAffected()
	if e != nil || n == 0 {
		return false, e
	}
	runCtx, cancel := context.WithCancel(ctx)
	var lost atomic.Bool
	owns := func() bool {
		if lost.Load() || runCtx.Err() != nil {
			return false
		}
		r, e := s.DB.One(runCtx, "SELECT 1 FROM worker_lock WHERE id=1 AND owner=? AND expires_at>?", owner, time.Now().UnixMilli())
		return e == nil && r != nil
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-tick.C:
				update, e := s.DB.Exec(runCtx, "UPDATE worker_lock SET expires_at=? WHERE id=1 AND owner=? AND expires_at>?", time.Now().UnixMilli()+45000, owner, time.Now().UnixMilli())
				if e != nil {
					lost.Store(true)
					cancel()
					return
				}
				n, e := update.RowsAffected()
				if e != nil || n != 1 {
					lost.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	defer func() {
		cancel()
		wg.Wait()
		cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		_, _ = s.DB.Exec(cleanup, "DELETE FROM worker_lock WHERE id=1 AND owner=?", owner)
	}()
	start := s.rotate()
	for i := 0; i < len(s.Classes); i++ {
		if !owns() {
			return false, nil
		}
		index := (start + i) % len(s.Classes)
		worked, e := s.Classes[index](runCtx, owner, owns)
		if worked || e != nil {
			s.advance(index)
			return worked, e
		}
	}
	return false, nil
}

// rotate claims the next starting class and reserves the following one, so a
// worked class is skipped until every other queue had a turn.
func (s *Scheduler) rotate() int {
	s.nextMu.Lock()
	defer s.nextMu.Unlock()
	start := s.next
	s.next = (start + 1) % len(s.Classes)
	return start
}

func (s *Scheduler) advance(index int) {
	s.nextMu.Lock()
	defer s.nextMu.Unlock()
	s.next = (index + 1) % len(s.Classes)
}

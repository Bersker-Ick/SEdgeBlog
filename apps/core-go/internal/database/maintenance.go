package database

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var ErrMaintenance = errors.New("instance is in update maintenance")

// WorkGate fences whole business operations, allowing their nested database writes
// to finish before FreezeWrites prevents every subsequent SQL mutation.
type WorkGate struct {
	mu     sync.Mutex
	closed bool
	active int
	frozen atomic.Bool
}

func (g *WorkGate) Enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.active++
	return true
}
func (g *WorkGate) Leave()       { g.mu.Lock(); defer g.mu.Unlock(); g.active-- }
func (g *WorkGate) Close()       { g.mu.Lock(); g.closed = true; g.mu.Unlock() }
func (g *WorkGate) Closed() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.closed }
func (g *WorkGate) Open()        { g.mu.Lock(); g.frozen.Store(false); g.closed = false; g.mu.Unlock() }
func (g *WorkGate) Wait(ctx context.Context) error {
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		g.mu.Lock()
		n := g.active
		g.mu.Unlock()
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}
func (s *Store) FreezeWrites(ctx context.Context) error {
	if err := s.acquireWriter(ctx); err != nil {
		if errors.Is(err, ErrMaintenance) {
			return nil
		}
		return err
	}
	defer s.releaseWriter()
	s.Maintenance.frozen.Store(true)
	return nil
}

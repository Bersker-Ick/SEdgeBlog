package background

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"path/filepath"
	"sync"
	"testing"
)

func TestFairLeaseAndStolenFence(t *testing.T) {
	db, e := database.Open(filepath.Join(t.TempDir(), "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ctx := context.Background()
	calls := []int{}
	scheduler := Scheduler{DB: db}
	for index := 0; index < 3; index++ {
		scheduler.Classes = append(scheduler.Classes, func(ctx context.Context, owner string, owns func() bool) (bool, error) {
			if !owns() {
				t.Fatal("class missing lease")
			}
			calls = append(calls, index)
			return true, nil
		})
	}
	for i := 0; i < 6; i++ {
		worked, e := scheduler.Once(ctx)
		if e != nil || !worked {
			t.Fatal(worked, e)
		}
	}
	for i, value := range calls {
		if value != i%3 {
			t.Fatal("busy class starved other queues", calls)
		}
	}
	scheduler.Classes = []Class{func(ctx context.Context, owner string, owns func() bool) (bool, error) {
		_, e := db.Exec(ctx, "UPDATE worker_lock SET owner='replacement' WHERE id=1")
		if e != nil {
			t.Fatal(e)
		}
		if owns() {
			t.Fatal("lost fence accepted")
		}
		return true, nil
	}}
	scheduler.next = 0
	if _, e = scheduler.Once(ctx); e != nil {
		t.Fatal(e)
	}
	row, _ := db.One(ctx, "SELECT owner FROM worker_lock")
	if row.String("owner") != "replacement" {
		t.Fatal("cleanup removed successor lease")
	}
	if worked, e := scheduler.Once(ctx); e != nil || worked {
		t.Fatal("active other owner was stolen")
	}
}

func TestConcurrentRotationStaysRaceFree(t *testing.T) {
	db, e := database.Open(filepath.Join(t.TempDir(), "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ctx := context.Background()
	scheduler := Scheduler{DB: db}
	for i := 0; i < 3; i++ {
		scheduler.Classes = append(scheduler.Classes, func(ctx context.Context, owner string, owns func() bool) (bool, error) {
			return false, nil
		})
	}
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, e := scheduler.Once(ctx); e != nil {
				t.Error(e)
			}
		}()
	}
	group.Wait()
	scheduler.nextMu.Lock()
	defer scheduler.nextMu.Unlock()
	if scheduler.next < 0 || scheduler.next >= len(scheduler.Classes) {
		t.Fatal("rotation left an unusable state", scheduler.next)
	}
}

package rendering

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
)

func renderFixture(t *testing.T) *Service {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	return &Service{DB: db, Root: t.TempDir(), Executors: &executor.Manager{DB: db, Root: t.TempDir(), Bindings: map[string]executor.TemplateBinding{"render": {ExecutorDigest: strings.Repeat("a", 64)}}}}
}
func TestRetryOnlyTerminalFailurePreservesReceipt(t *testing.T) {
	for _, state := range []string{"failed", "cancelled", "queued", "running", "unknown", "accepted", "released"} {
		t.Run(state, func(t *testing.T) {
			s := renderFixture(t)
			ctx := context.Background()
			id := database.MustID()
			key := s.key("markdown", "body")
			directory := filepath.Join(s.Executors.Root, id)
			if e := os.Mkdir(directory, 0700); e != nil {
				t.Fatal(e)
			}
			os.WriteFile(filepath.Join(directory, "input"), []byte("frozen input"), 0600)
			_, e := s.DB.Exec(ctx, `INSERT INTO go_executor_tasks(id,kind,input_path,input_digest,executor_digest,resource_revision,instance_id,epoch,attempt,fence,execution_key,state,created_at,updated_at) VALUES(?,'render',?,'digest','executor','revision','instance','epoch',1,1,'key',?,?,?)`, id, filepath.Join(directory, "input"), state, database.Now(), database.Now())
			if e != nil {
				t.Fatal(e)
			}
			if _, e = s.DB.Exec(ctx, "INSERT INTO go_render_cache VALUES(?,?,?)", key, id, database.Now()); e != nil {
				t.Fatal(e)
			}
			e = s.Retry(ctx, "markdown", "body")
			terminal := state == "failed" || state == "cancelled"
			if terminal && e != nil || !terminal && e == nil {
				t.Fatal("retry boundary", state, e)
			}
			mapping, e := s.DB.One(ctx, "SELECT * FROM go_render_cache WHERE cache_key=?", key)
			if e != nil {
				t.Fatal(e)
			}
			if terminal && mapping != nil || !terminal && mapping == nil {
				t.Fatal("mapping changed incorrectly")
			}
			row, e := s.DB.One(ctx, "SELECT state FROM go_executor_tasks WHERE id=?", id)
			if e != nil || row.String("state") != state {
				t.Fatal("old receipt changed")
			}
			_, e = os.Stat(directory)
			if terminal && !os.IsNotExist(e) || !terminal && e != nil {
				t.Fatal("task file retention", e)
			}
		})
	}
}
func TestReferencesCacheIsBoundedAndTransactionNeverEnqueues(t *testing.T) {
	s := renderFixture(t)
	ctx := context.Background()
	key := s.key("markdown", "body")
	if e := os.WriteFile(filepath.Join(s.Root, key+".json"), []byte(`{"urls":["https://asset.test/a.png"]}`), 0600); e != nil {
		t.Fatal(e)
	}
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		refs, e := s.References(ctx, "markdown", "body")
		if e != nil || len(refs) != 1 {
			t.Fatal(refs, e)
		}
		_, e = s.References(ctx, "markdown", "uncached")
		if e == nil {
			t.Fatal("uncached parsing admitted inside writer")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	f, e := os.Create(filepath.Join(s.Root, key+".json"))
	if e != nil {
		t.Fatal(e)
	}
	f.Truncate(64 << 20)
	f.Close()
	if _, e = s.References(ctx, "markdown", "body"); e == nil {
		t.Fatal("oversized cache accepted")
	}
	if e = s.Retry(ctx, "markdown", "no-mapping"); e == nil {
		t.Fatal("missing mapping retried")
	} else {
		var coded interface{ ErrorCode() string }
		if !errors.As(e, &coded) || coded.ErrorCode() != "RENDER_RETRY_UNAVAILABLE" {
			t.Fatal(e)
		}
	}
}

package operations

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

type remoteObject struct {
	bytes []byte
	want  Expected
}
type memoryRemote struct {
	mu        sync.Mutex
	objects   map[string]remoteObject
	puts      int
	uncertain bool
	identity  string
}

func (r *memoryRemote) Identity() string {
	if r.identity != "" {
		return r.identity
	}
	return "synthetic-independent-private-oss"
}
func (r *memoryRemote) Prefix() string                      { return "backups" }
func (r *memoryRemote) AssertPrivate(context.Context) error { return nil }
func (r *memoryRemote) Inspect(_ context.Context, key string, want Expected) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, ok := r.objects[key]
	if !ok {
		return false, nil
	}
	if o.want != want {
		return false, remoteMismatch{}
	}
	return true, nil
}
func (r *memoryRemote) Put(_ context.Context, key, path string, want Expected) error {
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.objects[key]; ok {
		return remoteMismatch{}
	}
	r.puts++
	r.objects[key] = remoteObject{b, want}
	if r.uncertain && r.puts == 2 {
		return errors.New("connection lost after server accepted bytes")
	}
	return nil
}
func TestBackupUnknownRequiresReadOnlyReconciliation(t *testing.T) {
	s, p := fixture(t)
	s.DB.Read.SetMaxOpenConns(1)
	ctx := context.Background()
	remote := &memoryRemote{objects: map[string]remoteObject{}, uncertain: true}
	s.Options.Remote = func(context.Context) (BackupRemote, error) { return remote, nil }
	if _, e := s.DB.Exec(ctx, "UPDATE ops_settings SET value=json_set(value,'$.remoteEnabled',json('true')) WHERE id=1"); e != nil {
		t.Fatal(e)
	}
	op := database.MustID()
	v, e := s.EnqueueBackup(ctx, p, op)
	if e != nil {
		t.Fatal(e)
	}
	id := str(v, "id")
	again, e := s.EnqueueBackup(ctx, p, op)
	if e != nil || str(again, "id") != id {
		t.Fatalf("enqueue replay %v %v", again, e)
	}
	worked, e := s.RunOne(ctx, "worker", nil)
	if e != nil || !worked {
		t.Fatalf("run %v %v", worked, e)
	}
	row, _ := s.DB.One(ctx, "SELECT * FROM ops_backups WHERE id=?", id)
	if row.String("state") != "unknown" || remote.puts != 2 {
		t.Fatalf("unknown receipt %v puts=%d", row, remote.puts)
	}
	if e = s.RetryBackup(ctx, id, false, p); e == nil {
		t.Fatal("unknown blindly retried")
	}
	if e = s.RetryBackup(ctx, id, true, p); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RunOne(ctx, "worker", nil); e != nil {
		t.Fatal(e)
	}
	row, _ = s.DB.One(ctx, "SELECT * FROM ops_backups WHERE id=?", id)
	if row.String("state") != "succeeded" || !row.Bool("remote_verified") || remote.puts != 2 {
		t.Fatalf("reconcile wrote or failed %v puts=%d", row, remote.puts)
	}
}
func TestBackupRevokedActorAndLeaseExclusion(t *testing.T) {
	s, p := fixture(t)
	ctx := context.Background()
	v, e := s.EnqueueBackup(ctx, p, database.MustID())
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec(ctx, "UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?", p.AccountID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RunOne(ctx, "worker", nil); e != nil {
		t.Fatal(e)
	}
	row, _ := s.DB.One(ctx, "SELECT * FROM ops_backups WHERE id=?", str(v, "id"))
	if row.String("state") != "failed" || row.String("backup_id") != "" {
		t.Fatalf("revoked actor backup executed %v", row)
	}
	if _, e = s.DB.Exec(ctx, "INSERT INTO ops_lock VALUES(1,'other',9999999999999)"); e != nil {
		t.Fatal(e)
	}
	if worked, e := s.RunOne(ctx, "worker", nil); e != nil || worked {
		t.Fatalf("stole live lock %v %v", worked, e)
	}
}

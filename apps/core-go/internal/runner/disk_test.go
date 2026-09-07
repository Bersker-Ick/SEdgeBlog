package runner

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

func TestDiskSlotRejectsOrdinaryDirectory(t *testing.T) {
	path := t.TempDir()
	_, _, err := verifyBoundedFilesystem(DiskSlot{Path: path, MaxBytes: 1 << 60, MaxInodes: 1 << 60}, path)
	if err == nil {
		t.Fatal("ordinary directory admitted as hard-bounded disk")
	}
	want := "DISK_SLOT_NOT_INDEPENDENT_FILESYSTEM"
	if runtime.GOOS != "linux" {
		want = "DISK_QUOTA_REQUIRES_LINUX"
	}
	if err.Error() != want {
		t.Fatal(err)
	}
}

// Run in an isolated Linux mount namespace with a bounded ext4 filesystem.
func TestActualBoundedDiskQuotaAndLeaseRecovery(t *testing.T) {
	path := os.Getenv("SEDGE_TEST_DISK")
	if path == "" {
		t.Skip("set SEDGE_TEST_DISK to an isolated 32 MiB ext4 test filesystem")
	}
	slot := DiskSlot{Name: "test-disk", Pool: "test", Path: path, HostPath: path, MaxBytes: 32 << 20, MaxInodes: 1024}
	state := t.TempDir()
	size, inodes, err := verifyBoundedFilesystem(slot, state)
	if err != nil {
		t.Fatal(err)
	}
	if size > 32<<20 || inodes > 1024 {
		t.Fatal("unbounded filesystem")
	}
	cfg, err := resources.Resolve([]byte("profile: compact\nexecutors:\n  build:\n    workStorage: disk\n    diskPool: test\n    workBytes: 32MiB\n    workInodes: 1024\n"), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Root: state, Resources: cfg, DiskSlots: []DiskSlot{slot}, Tokens: map[string]string{"site-a": strings.Repeat("x", 32)}, Templates: map[string]Template{"build": {Image: "sha256:" + strings.Repeat("a", 64), ExecutorDigest: strings.Repeat("b", 64)}}}
	engine := newFake()
	c, err := Open(config, engine)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.RegisterEpoch("site-a", "epoch-1", ""); err != nil {
		t.Fatal(err)
	}
	req := request(t, c, []byte("disk-test"))
	r, err := c.Submit(req)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	if !c.assignDiskLocked(&r) {
		t.Fatal("disk reservation failed")
	}
	r.State = Creating
	err = c.saveLocked(r)
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = c.prepareDisk(r); err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	c, err = Open(config, engine)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.disks[slot.Name].lease != r.Key {
		t.Fatal("disk lease lost on restart")
	}
	f, err := os.Create(filepath.Join(path, r.Key, "byte-limit"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.CopyN(f, zeroReader{}, 40<<20)
	f.Close()
	if !isNoSpace(err) {
		t.Fatalf("byte quota was not enforced: %v", err)
	}
	os.Remove(filepath.Join(path, r.Key, "byte-limit"))
	var inodeErr error
	for i := 0; i < 1200; i++ {
		f, e := os.CreateTemp(filepath.Join(path, r.Key), "inode-")
		if e != nil {
			inodeErr = e
			break
		}
		f.Close()
	}
	if !isNoSpace(inodeErr) {
		t.Fatalf("inode quota was not enforced: %v", inodeErr)
	}
	c.mu.Lock()
	err = c.releaseDiskLocked(r)
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(path, r.Key)); !os.IsNotExist(err) {
		t.Fatal("disk task directory retained")
	}
	t.Logf("hard byte and inode quotas enforced; lease persisted and recovered: %d bytes, %d inodes", size, inodes)
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }
func isNoSpace(err error) bool {
	if e, ok := err.(*os.PathError); ok {
		return e.Err == syscall.ENOSPC
	}
	return err == syscall.ENOSPC
}

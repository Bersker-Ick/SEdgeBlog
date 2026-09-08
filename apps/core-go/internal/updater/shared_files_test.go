package updater

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSharedWriterModeSurvivesRestrictiveUmask(t *testing.T) {
	root := t.TempDir()
	old := syscall.Umask(0077)
	defer syscall.Umask(old)
	for name, mode := range map[string]os.FileMode{"writer.lock": 0660, "channel.key": 0640} {
		path := filepath.Join(root, name)
		if err := writeSharedFile(path, []byte("private-test"), mode, os.Getuid(), os.Getgid()); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm() != mode {
			t.Fatalf("shared mode narrowed by umask: %s %v %v", name, st, err)
		}
	}
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := writeSharedFile(link, []byte("overwrite"), 0660, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("shared channel followed symlink")
	}
	data, _ := os.ReadFile(target)
	if string(data) != "preserve" {
		t.Fatal("shared file changed symlink target")
	}
}

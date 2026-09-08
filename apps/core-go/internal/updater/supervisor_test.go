package updater

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSupervisorInvalidCandidateFallsBackWithoutReplacingSupervisor(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "previous")
	script := []byte("#!/bin/sh\nprintf '%s\\n' '0.1.0' >&3\nexit 0\n")
	if err = os.WriteFile(binary, script, 0700); err != nil {
		t.Fatal(err)
	}
	previous := UpdaterVersion{Version: "0.1.0", Binary: binary, SHA256: digest(script)}
	if err = store.Put("updater-active.json", previous); err != nil {
		t.Fatal(err)
	}
	if err = store.Put("updater-pending.json", UpdaterVersion{Version: "0.2.0", Binary: filepath.Join(root, "missing-candidate"), SHA256: "invalid", Previous: &previous}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err = SuperviseWithRegistry(ctx, store, "instance", filepath.Join(root, "registry")); err != nil {
		t.Fatal(err)
	}
	var active UpdaterVersion
	if err = store.Read("updater-active.json", &active); err != nil {
		t.Fatal(err)
	}
	if active.Binary != binary || active.Version != previous.Version {
		t.Fatal("previous updater not restored")
	}
	var receipt any
	if err = store.Read("updater-last-failure.json", &receipt); err != nil {
		t.Fatal("fallback receipt absent", err)
	}
}

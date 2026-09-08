package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestControllerSocketRestartsAfterUncleanExit(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "runner-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "controller.sock")
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	listener, err := listenControllerUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("recovered socket permissions are not private")
	}
}

func TestControllerSocketRefusesActiveOrNonSocket(t *testing.T) {
	for _, kind := range []string{"active", "file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "runner-socket-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			path := filepath.Join(dir, "controller.sock")
			switch kind {
			case "active":
				listener, e := net.Listen("unix", path)
				if e != nil {
					t.Fatal(e)
				}
				defer listener.Close()
			case "file":
				err = os.WriteFile(path, []byte("preserve"), 0600)
			case "symlink":
				err = os.Symlink("missing-target", path)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if listener, err := listenControllerUnix(path); err == nil {
				listener.Close()
				t.Fatal("unsafe socket replacement accepted")
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("rejected socket path was modified")
			}
		})
	}
}

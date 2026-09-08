package updatefeed

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestLocalFailuresStaySafeAndDistinct(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		text string
		want error
	}{
		{"disk-full", errors.New("daemon exit"), "secret-path: no space left on device", ErrLocalStorage},
		{"quota", errors.New("daemon exit"), "disk quota exceeded", ErrLocalStorage},
		{"readonly", errors.New("daemon exit"), "read-only file system", ErrLocalStorage},
		{"io", errors.New("daemon exit"), "input/output error", ErrLocalStorage},
		{"daemon", errors.New("daemon exit"), "private daemon endpoint unavailable", ErrLocalImageImport},
		{"path", &os.PathError{Op: "write", Path: "private", Err: syscall.ENOSPC}, "", ErrLocalStorage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := localDockerError(tc.err, []byte(tc.text))
			if !errors.Is(got, tc.want) || strings.Contains(got.Error(), "secret") || strings.Contains(got.Error(), "private") {
				t.Fatalf("unsafe or wrong classification: %v", got)
			}
		})
	}
	network := errors.New("network unavailable")
	if localStorageError(network) != network {
		t.Fatal("network failure misclassified")
	}
	if localDockerError(nil, nil) != nil {
		t.Fatal("success misclassified")
	}
}
func TestLocalDiagnosticIsBounded(t *testing.T) {
	var d localDiagnostic
	input := []byte(strings.Repeat("x", 8192))
	for i := 0; i < 3; i++ {
		n, err := d.Write(input)
		if n != len(input) || err != nil {
			t.Fatal("must consume entire output")
		}
	}
	if len(d.data) != 4096 {
		t.Fatalf("unexpected retained bytes %d", len(d.data))
	}
}

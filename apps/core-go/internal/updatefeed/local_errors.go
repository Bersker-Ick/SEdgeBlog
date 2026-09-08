package updatefeed

import (
	"errors"
	"io/fs"
	"strings"
	"syscall"
)

// These errors deliberately contain no daemon output, paths, or credentials.
var (
	ErrExpectedReleaseChanged = errors.New("planned update manifest changed")
	ErrLocalStorage           = errors.New("local update storage unavailable")
	ErrLocalImageImport       = errors.New("local Docker image import or verification failed")
)

func localStorageError(err error) error {
	if err == nil {
		return nil
	}
	var pathError *fs.PathError
	if errors.As(err, &pathError) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EIO) {
		return ErrLocalStorage
	}
	return err
}

// Retain a bounded diagnostic prefix only long enough to classify a local
// daemon failure. Its bytes must never be returned or logged.
type localDiagnostic struct{ data []byte }

func (b *localDiagnostic) Write(p []byte) (int, error) {
	n := len(p)
	if remaining := 4096 - len(b.data); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		b.data = append(b.data, p...)
	}
	return n, nil
}
func localDockerError(err error, diagnostic []byte) error {
	if err == nil {
		return nil
	}
	if errors.Is(localStorageError(err), ErrLocalStorage) {
		return ErrLocalStorage
	}
	message := strings.ToLower(string(diagnostic))
	for _, marker := range []string{"no space left on device", "disk quota exceeded", "read-only file system", "input/output error"} {
		if strings.Contains(message, marker) {
			return ErrLocalStorage
		}
	}
	return ErrLocalImageImport
}

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"time"
)

// The caller must hold the controller's exclusive state lock for the listener's
// lifetime. Only a positively identified, unbound socket may be reclaimed.
func listenControllerUnix(path string) (net.Listener, error) {
	before, err := os.Lstat(path)
	if err == nil {
		if before.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("controller socket path is not a socket")
		}
		conn, dialErr := net.DialTimeout("unix", path, time.Second)
		if dialErr == nil {
			conn.Close()
			return nil, fmt.Errorf("controller socket is already active")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("controller socket liveness is uncertain")
		}
		after, statErr := os.Lstat(path)
		if statErr != nil || after.Mode()&os.ModeSocket == 0 || !os.SameFile(before, after) {
			return nil, fmt.Errorf("controller socket changed during recovery")
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

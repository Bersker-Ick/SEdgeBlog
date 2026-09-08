package updater

import (
	"os"
	"syscall"
)

// Shared channel modes are exact capabilities. Creation mode alone is narrowed
// by the caller's umask and cannot establish group access for the core process.
func writeSharedFile(path string, body []byte, mode os.FileMode, uid, gid int) error {
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_TRUNC|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	if err = file.Chown(uid, gid); err != nil {
		return err
	}
	if err = file.Chmod(mode); err != nil {
		return err
	}
	if _, err = file.Write(body); err != nil {
		return err
	}
	return file.Sync()
}

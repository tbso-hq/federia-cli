//go:build !windows

package main

import (
	"os"
	"syscall"
)

func processGone(pid int) bool {
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

// Keep the file in place. The kernel releases its lock even if the process crashes.
func tryLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, errBusy
		}
		return nil, err
	}
	return file, nil
}

func folderInUse(string) bool { return false }

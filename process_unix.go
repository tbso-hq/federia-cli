//go:build !windows

package main

import "syscall"

func processGone(pid int) bool {
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

func folderInUse(string) bool { return false }

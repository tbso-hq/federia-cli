package main

import "syscall"

func processGone(pid int) bool {
	const queryLimitedInformation = 0x1000
	const invalidParameter = syscall.Errno(87)
	handle, err := syscall.OpenProcess(queryLimitedInformation, false, uint32(pid))
	if err == nil {
		_ = syscall.CloseHandle(handle)
	}
	return err == invalidParameter
}

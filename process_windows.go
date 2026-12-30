package main

import "syscall"

func processGone(pid int) bool {
	const synchronize = 0x100000
	const invalidParameter = syscall.Errno(87)
	handle, err := syscall.OpenProcess(synchronize, false, uint32(pid))
	if err == nil {
		defer syscall.CloseHandle(handle)
		state, err := syscall.WaitForSingleObject(handle, 0)
		return err == nil && state == syscall.WAIT_OBJECT_0
	}
	return err == invalidParameter
}

// Windows holds a working directory open without sharing delete access.
// Check before removing its contents, even if the client did not report a PID.
func folderInUse(dir string) bool {
	name, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return true
	}
	const deleteAccess = 0x10000
	h, err := syscall.CreateFile(name, deleteAccess, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return true
	}
	_ = syscall.CloseHandle(h)
	return false
}

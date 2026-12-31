package main

import (
	"os"
	"syscall"
)

func isTerminal(file *os.File) bool {
	var mode uint32
	return syscall.GetConsoleMode(syscall.Handle(file.Fd()), &mode) == nil
}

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

// Exclusive access lasts until this handle closes. Let disconnect remove the file.
func tryLock(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_WRITE, syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	const sharingViolation = syscall.Errno(32)
	if err == sharingViolation {
		return nil, errBusy
	}
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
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

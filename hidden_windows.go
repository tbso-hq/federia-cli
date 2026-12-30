package main

import (
	"os"
	"os/exec"
	"syscall"
)

// startHidden starts `federia run` without a console window, and logs to ~/.federia/run.log.
func startHidden() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(folder("run.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	const createNoWindow = 0x08000000
	command := exec.Command(self, "run", "--background")
	command.Stdout, command.Stderr = log, log
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	return command.Start()
}

// Check only Federia's Run value. Access denied is not evidence of absence.
func windowsEntryMissing() bool {
	path, _ := syscall.UTF16PtrFromString(windowsKey[len(`HKCU\`):])
	var key syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, path, 0, syscall.KEY_QUERY_VALUE, &key); err != nil {
		return err == syscall.ERROR_FILE_NOT_FOUND
	}
	defer syscall.RegCloseKey(key)
	name, _ := syscall.UTF16PtrFromString("Federia")
	var size uint32
	return syscall.RegQueryValueEx(key, name, nil, nil, nil, &size) == syscall.ERROR_FILE_NOT_FOUND
}

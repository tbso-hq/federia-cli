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

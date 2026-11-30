//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

func armSignalTarget(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// CTRL_BREAK can be aimed at this group. os.Process.Signal cannot send it.
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

func interruptStartup(cmd *exec.Cmd) error {
	return signalStartup(cmd)
}

func signalStartup(cmd *exec.Cmd) error {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("GenerateConsoleCtrlEvent")
	const ctrlBreak = 1
	r, _, err := proc.Call(ctrlBreak, uintptr(cmd.Process.Pid))
	if r == 0 {
		return err
	}
	return nil
}

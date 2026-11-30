//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

func armSignalTarget(*exec.Cmd) {}

func signalStartup(cmd *exec.Cmd) error {
	return cmd.Process.Signal(syscall.SIGTERM)
}

func interruptStartup(cmd *exec.Cmd) error {
	return cmd.Process.Signal(os.Interrupt)
}

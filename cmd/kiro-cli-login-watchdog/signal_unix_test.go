//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

func armSignalTarget(*exec.Cmd) {}

func signalStartup(cmd *exec.Cmd) error {
	return cmd.Process.Signal(syscall.SIGTERM)
}

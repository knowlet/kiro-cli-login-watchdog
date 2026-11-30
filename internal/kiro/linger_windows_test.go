//go:build windows

package kiro

import (
	"errors"
	"io"
	"os/exec"
	"syscall"
)

func detachLinger(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func descendantSocketClosed(err error) bool {
	// Job termination aborts the socket, so Windows reports a reset rather
	// than a graceful EOF. Either one means the process has exited.
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.WSAECONNRESET) || errors.Is(err, syscall.WSAECONNABORTED)
}

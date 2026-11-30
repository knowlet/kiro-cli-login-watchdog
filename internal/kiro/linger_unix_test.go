//go:build !windows

package kiro

import (
	"errors"
	"io"
	"os/exec"
	"syscall"
)

func detachLinger(*exec.Cmd) {}

func descendantSocketClosed(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)
}

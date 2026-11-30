//go:build linux

package kiro

import (
	"bytes"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
)

const prSetChildSubreaper = 36

func becomeChildSubreaper(t *testing.T) {
	t.Helper()
	_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
}

// TestExitSocketClosesWhileZombie is the regression for treating kill(pid, 0)
// as proof a descendant is still running. A zombie stays visible to that
// signal until something reaps it, but the socket it held closes on exit.
func TestExitSocketClosesWhileZombie(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "kas", "--help")
	cmd.Env = append(os.Environ(),
		"KCLW_KAS_HELPER=1",
		"KCLW_KAS_CASE=exit-signal",
		"KCLW_KAS_LINGER_ADDR="+ln.Addr().String(),
	)
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()

	tcp, _ := ln.(*net.TCPListener)
	_ = tcp.SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err = conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var buf [1]byte
	_, err = conn.Read(buf[:])
	if err != io.EOF {
		t.Fatalf("exit socket: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !zombie(cmd.Process.Pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d did not become a zombie", cmd.Process.Pid)
		}
		runtime.Gosched()
	}
	if err = syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("kill(pid, 0) failed for a zombie: %v", err)
	}
}

func requireUnreapedExit(t *testing.T, pidPath string) {
	t.Helper()
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(bytes.TrimSpace(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("descendant pid %q: %v", raw, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !zombie(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d was reaped or is still running", pid)
		}
		runtime.Gosched()
	}
	// kill(pid, 0) succeeds for this zombie, so it cannot be the liveness check.
	if err = syscall.Kill(pid, 0); err != nil {
		t.Fatalf("kill(pid, 0) = %v for a zombie", err)
	}
}

func zombie(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(b, ')')
	return i >= 0 && i+2 < len(b) && b[i+2] == 'Z'
}

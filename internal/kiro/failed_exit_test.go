package kiro

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLoginPendingPromptAfterExit(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		for _, result := range []string{"failed", "success"} {
			t.Run(result+"-"+stream, func(t *testing.T) {
				var logs bytes.Buffer
				client := helperClient(t, result+"-pending-"+stream, log.New(&logs, "", 0))
				calls := 0
				err := client.Login(context.Background(), func(flow DeviceFlow) error {
					calls++
					if flow.Code != "ABCD-EFGH" || flow.URL != "https://example.test/activate" {
						t.Errorf("unexpected flow: %+v", flow)
					}
					return nil
				})
				if result == "failed" {
					var exitErr *exec.ExitError
					if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
						t.Errorf("want original exit code 7, got %v", err)
					}
					if calls != 0 {
						t.Errorf("failed login delivered %d pending prompts", calls)
					}
				} else if err != nil || calls != 1 {
					t.Errorf("successful exit: callbacks=%d err=%v", calls, err)
				}
				if !strings.Contains(logs.String(), "[device login URL emitted; redacted]") {
					t.Error("final output was not logged")
				}
				if strings.Contains(logs.String(), "ABCD-EFGH") || strings.Contains(logs.String(), "https://") {
					t.Error("credentials appeared in logs")
				}
			})
		}
	}
}

// A successful child can print an unterminated prompt and exit while a
// descendant inherits stderr. cmd.Run then returns ErrWaitDelay after the
// production WaitDelay. That wait error must not swallow the prompt.
func TestLoginDeliversPromptAfterSuccessfulExitWithHeldStderr(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	t.Setenv("KCLW_DESCENDANT_PID", pidFile)
	t.Cleanup(func() { releaseDescendant(t, pidFile) })

	var logs bytes.Buffer
	client := helperClient(t, "success-held-stderr", log.New(&logs, "", 0))
	calls := 0
	err := client.Login(context.Background(), func(flow DeviceFlow) error {
		calls++
		if flow.Code != "ABCD-EFGH" || flow.URL != "https://example.test/activate" {
			t.Errorf("unexpected flow: %+v", flow)
		}
		return nil
	})
	if calls != 1 {
		t.Errorf("prompt delivered %d times, want 1", calls)
	}
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Errorf("want ErrWaitDelay, got %v", err)
	}
	if !strings.Contains(logs.String(), "[device login URL emitted; redacted]") {
		t.Error("final output was not logged")
	}
	if strings.Contains(logs.String(), "ABCD-EFGH") || strings.Contains(logs.String(), "https://") {
		t.Error("credentials appeared in logs")
	}
}

func releaseDescendant(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Errorf("read descendant pid: %v", err)
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Errorf("descendant pid %q", data)
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Errorf("find descendant %d: %v", pid, err)
		return
	}
	if err := proc.Kill(); err != nil {
		t.Errorf("kill descendant %d: %v", pid, err)
	}
}

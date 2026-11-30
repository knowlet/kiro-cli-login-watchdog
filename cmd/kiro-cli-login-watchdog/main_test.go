package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/knowlet/kiro-cli-login-watchdog/internal/daemon"
)

func TestMain(m *testing.M) {
	blockBeforeStart = holdBeforeStartForTest
	if os.Getenv("KCLW_MAIN_HELPER") == "1" && len(os.Args) > 1 {
		action := os.Args[1]
		kas := action == "kas" && len(os.Args) > 2
		if kas {
			action = os.Args[2]
		}
		switch action {
		case "--help":
			if path := os.Getenv("KCLW_HELP_COUNT"); path != "" {
				file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
				if err == nil {
					_, _ = file.Write([]byte("1\n"))
					_ = file.Close()
				}
			}
			if !kas || len(os.Args) != 3 {
				os.Exit(2)
			}
			switch os.Getenv("KCLW_MAIN_CASE") {
			case "kas-unsupported":
				fmt.Println("usage: kirocrew kas [-h] {install,status,remove} ...")
			case "kas-help-error":
				fmt.Fprintln(os.Stderr, "private-help-diagnostic")
				os.Exit(2)
			case "kas-help-wait":
				time.Sleep(time.Minute)
			case "kas-help-hold":
				marker := filepath.Join(os.Getenv("KCLW_STATE_DIR"), "help-probed")
				file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err == nil {
					_ = file.Close()
					fmt.Println("usage: kirocrew kas [-h] {install,status,remove,login,whoami,logout,route} ...")
					os.Exit(0)
				}
				if !os.IsExist(err) {
					os.Exit(2)
				}
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					os.Exit(2)
				}
				if os.WriteFile(filepath.Join(os.Getenv("KCLW_STATE_DIR"), "probe-addr"), []byte(ln.Addr().String()), 0o600) != nil {
					os.Exit(2)
				}
				for {
					conn, err := ln.Accept()
					if err != nil {
						os.Exit(0)
					}
					_ = conn.Close()
				}
			case "kas-help-slow-child":
				// The parent's preflight is fast; only the detached child's probe
				// exceeds the old five-second readiness budget.
				marker := filepath.Join(os.Getenv("KCLW_STATE_DIR"), "help-probed")
				file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if os.IsExist(err) {
					time.Sleep(6 * time.Second)
				} else if err != nil {
					os.Exit(2)
				} else {
					_ = file.Close()
				}
				fmt.Println("usage: kirocrew kas [-h] {install,status,remove,login,whoami,logout,route} ...")
			case "kas-child-immediate-exit":
				// Parent preflight succeeds. The detached child's repeated probe
				// exits at once, so run never publishes a daemon record.
				marker := filepath.Join(os.Getenv("KCLW_STATE_DIR"), "help-probed")
				file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if os.IsExist(err) {
					fmt.Fprintln(os.Stderr, "child-exited-immediately")
					os.Exit(2)
				} else if err != nil {
					os.Exit(2)
				} else {
					_ = file.Close()
				}
				fmt.Println("usage: kirocrew kas [-h] {install,status,remove,login,whoami,logout,route} ...")
			default:
				fmt.Println("usage: kirocrew kas [-h] {install,status,remove,login,whoami,logout,route} ...")
			}
			os.Exit(0)
		case "whoami":
			if os.Getenv("KCLW_MAIN_CASE") == "login-hang" || os.Getenv("KCLW_MAIN_CASE") == "login-launcher" {
				message := "Not logged in"
				if kas {
					message = "Not signed in to Kiro Crew."
				}
				_, _ = fmt.Fprintln(os.Stderr, message)
				os.Exit(1)
			}
			fmt.Println(`{"authenticated":true}`)
			os.Exit(0)
		case "login":
			if os.Getenv("KCLW_MAIN_CASE") == "login-launcher" {
				// The desktop shim starts Python and waits. The worker, not this
				// process, owns the pending login.
				exe, err := os.Executable()
				if err != nil {
					os.Exit(2)
				}
				cmd := exec.Command(exe, "kas", "login")
				cmd.Env = append(os.Environ(), "KCLW_MAIN_CASE=login-hang")
				null, err := os.Open(os.DevNull)
				if err != nil {
					os.Exit(2)
				}
				defer func() { _ = null.Close() }()
				cmd.Stdin = null
				cmd.Stdout = null
				cmd.Stderr = null
				if err = cmd.Start(); err != nil {
					os.Exit(2)
				}
				_ = cmd.Wait()
				os.Exit(0)
			}
			// A listener proves the actual login child exited, rather than relying on
			// PID liveness or on a heartbeat whose timing could make a flaky test.
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				os.Exit(2)
			}
			if os.WriteFile(os.Getenv("KCLW_CHILD_MARKER"), []byte(listener.Addr().String()), 0o600) != nil {
				_ = listener.Close()
				os.Exit(2)
			}
			defer func() { _ = listener.Close() }()
			for {
				time.Sleep(time.Second)
			}
		default:
			if err := run(os.Args[1:]); err != nil {
				_, _ = fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func helperEnvironment(t *testing.T, mode string) (string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for key, value := range map[string]string{
		"KCLW_MAIN_HELPER": "1", "KCLW_MAIN_CASE": mode,
		"KCLW_BACKEND": "kiro-cli", "KCLW_KIRO_BIN": exe, "KCLW_AUTH_METHOD": "builder-id", "KCLW_STATE_DIR": dir,
		"KCLW_PID_FILE": filepath.Join(dir, "watchdog.pid"), "KCLW_LOG_FILE": filepath.Join(dir, "watchdog.log"),
		"KCLW_TELEGRAM_BOT_TOKEN": "test-placeholder", "KCLW_TELEGRAM_CHAT_ID": "0",
		"KCLW_CHECK_INTERVAL": "1h", "KCLW_COMMAND_TIMEOUT": "10s", "KCLW_LOGIN_TIMEOUT": "1m",
		"KCLW_FORCE_RELOGIN_INTERVAL": "0", "KCLW_CHILD_MARKER": filepath.Join(dir, "child-address"),
	} {
		t.Setenv(key, value)
	}
	return exe, dir
}

func invoke(exe string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, args...).CombinedOutput()
	return string(out), err
}

func requireCommand(t *testing.T, exe, command string) string {
	t.Helper()
	out, err := invoke(exe, command)
	if err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return out
}

func TestConcurrentStartLifecycle(t *testing.T) {
	exe, _ := helperEnvironment(t, "healthy")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	const workers = 8
	type result struct {
		out string
		err error
	}
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func() { defer wg.Done(); out, err := invoke(exe, "start"); results <- result{out, err} }()
	}
	wg.Wait()
	close(results)
	successes := 0
	for r := range results {
		if r.err == nil {
			successes++
		} else if !strings.Contains(r.out, "already active") {
			t.Errorf("unexpected start failure: %s", r.out)
		}
	}
	if successes != 1 {
		t.Fatalf("successful launches=%d", successes)
	}
	if out := requireCommand(t, exe, "status"); !strings.Contains(out, "running (pid") {
		t.Fatal(out)
	}
	if _, err := invoke(exe, "once"); err == nil {
		t.Fatal("once overlapped the daemon")
	}
	requireCommand(t, exe, "stop")
	if out := requireCommand(t, exe, "status"); strings.TrimSpace(out) != "stopped" {
		t.Fatal(out)
	}
	requireCommand(t, exe, "start")
	requireCommand(t, exe, "stop")
}

func TestStalePIDDoesNotIdentifyWatchdog(t *testing.T) {
	exe, dir := helperEnvironment(t, "healthy")
	// This PID is live, but never identifies a watchdog. Status must reject it
	// before the test proceeds to stop, guarding against the old signal-0 bug.
	if err := os.WriteFile(filepath.Join(dir, "watchdog.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := requireCommand(t, exe, "status"); strings.TrimSpace(out) != "stopped" {
		t.Fatalf("unrelated PID was trusted: %s", out)
	}
	if _, err := invoke(exe, "stop"); err == nil {
		t.Fatal("stale PID was stopped")
	}
	requireCommand(t, exe, "start")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	requireCommand(t, exe, "stop")
}

func waitForFile(t *testing.T, path string) []byte {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return data
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("file was not ready: %s", path)
	return nil
}

func TestStopReapsActiveLoginChild(t *testing.T) {
	exe, dir := helperEnvironment(t, "login-hang")
	requireCommand(t, exe, "start")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	address := string(waitForFile(t, filepath.Join(dir, "child-address")))
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatalf("login child not active: %v", err)
	}
	_ = conn.Close()
	requireCommand(t, exe, "stop")
	if conn, err = net.DialTimeout("tcp", address, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatal("login child survived stop")
	}
}

func TestCrashReleasesLockAndAllowsRestart(t *testing.T) {
	exe, dir := helperEnvironment(t, "healthy")
	child := exec.Command(exe, "run")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	path := filepath.Join(dir, "watchdog.pid")
	waitForFile(t, path)
	record, err := daemon.ReadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	// Waiting for the parent is not a barrier for all references to its lock:
	// a concurrent fork can retain one until exec closes inherited descriptors.
	// Assert bounded lock release, not same-instant release after process wait.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := daemon.WaitStopped(ctx, path, record); err != nil {
		t.Fatalf("crashed instance did not release its lifetime lock: %v", err)
	}
	// The retained Windows process handle/stale state is not proof of life.
	if _, running, err := daemon.Status(context.Background(), path); err != nil || running {
		t.Fatalf("running=%v err=%v", running, err)
	}
	requireCommand(t, exe, "start")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	requireCommand(t, exe, "stop")
}

func TestKASOnceAndDetachedLifecycle(t *testing.T) {
	exe, _ := helperEnvironment(t, "healthy")
	t.Setenv("KCLW_BACKEND", "kas")
	t.Setenv("KCLW_KIROCREW_BIN", exe)
	t.Setenv("KCLW_KIRO_BIN", "must-not-resolve-kiro-cli")
	requireCommand(t, exe, "once")
	requireCommand(t, exe, "start")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	requireCommand(t, exe, "status")
	requireCommand(t, exe, "stop")
}

func TestKASDetachedStartupWaitsForSlowChildCapabilityProbe(t *testing.T) {
	exe, _ := helperEnvironment(t, "kas-help-slow-child")
	t.Setenv("KCLW_BACKEND", "kas")
	t.Setenv("KCLW_KIROCREW_BIN", exe)
	t.Setenv("KCLW_KIRO_BIN", "must-not-resolve-kiro-cli")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	requireCommand(t, exe, "start")
	if out := requireCommand(t, exe, "status"); !strings.Contains(out, "running (pid") {
		t.Fatal(out)
	}
	requireCommand(t, exe, "stop")
	if out := requireCommand(t, exe, "status"); strings.TrimSpace(out) != "stopped" {
		t.Fatal(out)
	}
}

func TestKASDetachedStartupRejectsChildCapabilityTimeout(t *testing.T) {
	exe, dir := helperEnvironment(t, "kas-help-slow-child")
	t.Setenv("KCLW_BACKEND", "kas")
	t.Setenv("KCLW_KIROCREW_BIN", exe)
	t.Setenv("KCLW_KIRO_BIN", "must-not-resolve-kiro-cli")
	t.Setenv("KCLW_COMMAND_TIMEOUT", "2s")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	started := time.Now()
	out, err := invoke(exe, "start")
	elapsed := time.Since(started)
	// The child probe hits its 2s command timeout and run exits. start must
	// surface that exit instead of polling out the 5s+timeout readiness budget.
	if err == nil || !strings.Contains(out, "daemon exited before becoming ready") || !strings.Contains(out, "exit status 1") {
		t.Fatalf("start: %v elapsed=%s\n%s", err, elapsed, out)
	}
	if elapsed >= 5*time.Second {
		t.Fatalf("start waited %s after the child had exited", elapsed)
	}
	logs, err := os.ReadFile(filepath.Join(dir, "watchdog.log"))
	if err != nil || !strings.Contains(string(logs), "probe kirocrew kas --help interrupted: context deadline exceeded") {
		t.Fatalf("child capability timeout not reported: %v\n%s", err, logs)
	}
	if _, err := os.Stat(filepath.Join(dir, "watchdog.pid")); !os.IsNotExist(err) {
		t.Fatalf("timed-out child created daemon state: %v", err)
	}
	if out := requireCommand(t, exe, "status"); strings.TrimSpace(out) != "stopped" {
		t.Fatal(out)
	}
}

func TestStartReturnsPromptlyWhenChildExits(t *testing.T) {
	exe, dir := helperEnvironment(t, "kas-child-immediate-exit")
	t.Setenv("KCLW_BACKEND", "kas")
	t.Setenv("KCLW_KIROCREW_BIN", exe)
	t.Setenv("KCLW_KIRO_BIN", "must-not-resolve-kiro-cli")
	// Larger than the assertion below. The old loop held the control lock for
	// five seconds plus this timeout after the child had already exited.
	t.Setenv("KCLW_COMMAND_TIMEOUT", "30s")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	started := time.Now()
	out, err := exec.CommandContext(ctx, exe, "start").CombinedOutput()
	elapsed := time.Since(started)
	text := string(out)
	if err == nil || !strings.Contains(text, "daemon exited before becoming ready") || !strings.Contains(text, "exit status 1") {
		t.Fatalf("start err=%v elapsed=%s output=%q", err, elapsed, text)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("start returned in %s; child exit must not wait out the readiness budget", elapsed)
	}
	lock, lockErr := daemon.Acquire(filepath.Join(dir, "watchdog.pid.control.lock"))
	if lockErr != nil {
		t.Fatalf("control lock still held after start returned: %v", lockErr)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "watchdog.pid")); !os.IsNotExist(statErr) {
		t.Fatalf("exited child left daemon state: %v", statErr)
	}
	logs, readErr := os.ReadFile(filepath.Join(dir, "watchdog.log"))
	if readErr != nil || !strings.Contains(string(logs), "exit status 2") {
		t.Fatalf("child probe failure not recorded: %v\n%s", readErr, logs)
	}
}

// holdBeforeStartForTest is installed by TestMain. It is not part of the
// shipped binary: an environment variable cannot open this listener.
func holdBeforeStartForTest(ctx context.Context) error {
	marker := os.Getenv("KCLW_BLOCK_BEFORE_START")
	if marker == "" {
		return nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	if err := os.WriteFile(marker, []byte(ln.Addr().String()), 0o600); err != nil {
		return err
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		accepted <- conn
	}()
	var conn net.Conn
	select {
	case <-ctx.Done():
		return ctx.Err()
	case conn = <-accepted:
	}
	defer func() { _ = conn.Close() }()
	if err := os.WriteFile(marker+".ready", []byte("1"), 0o600); err != nil {
		return err
	}
	readDone := make(chan struct{})
	go func() {
		var one [1]byte
		_, _ = conn.Read(one[:])
		close(readDone)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-readDone:
		return ctx.Err()
	}
}

func TestProductionStartupIgnoresBlockVariable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "precious")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KCLW_BLOCK_BEFORE_START", path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := defaultBlockBeforeStart(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "keep" {
		t.Fatalf("startup hook rewrote %q (%v)", got, err)
	}
}

func TestSignalAfterProbeDoesNotStart(t *testing.T) {
	for _, command := range []string{"start", "run"} {
		t.Run(command, func(t *testing.T) {
			exe, dir := helperEnvironment(t, "healthy")
			t.Setenv("KCLW_BACKEND", "kas")
			t.Setenv("KCLW_KIROCREW_BIN", exe)
			t.Setenv("KCLW_KIRO_BIN", "must-not-resolve-kiro-cli")
			pause := filepath.Join(dir, "pause-addr")
			t.Setenv("KCLW_BLOCK_BEFORE_START", pause)
			countPath := filepath.Join(dir, "help-count")
			t.Setenv("KCLW_HELP_COUNT", countPath)
			pidPath := filepath.Join(dir, "watchdog.pid")
			cmd := exec.Command(exe, command)
			armSignalTarget(cmd)
			var output strings.Builder
			cmd.Stdout = &output
			cmd.Stderr = &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			finished := false
			t.Cleanup(func() {
				if record, err := daemon.ReadRecord(pidPath); err == nil {
					if proc, err := os.FindProcess(record.PID); err == nil {
						_ = proc.Kill()
					}
				}
				if finished || cmd.Process == nil {
					return
				}
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
			})
			waitForPause(t, pause, pidPath)
			conn, err := net.DialTimeout("tcp", string(waitForFile(t, pause)), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			waitForFile(t, pause+".ready")
			if err = signalStartup(cmd); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err = <-done:
				finished = true
				if err == nil {
					t.Fatalf("startup succeeded after signal: %s", output.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("startup continued after the signal")
			}
			if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
				t.Fatalf("daemon state exists after signal: %v", err)
			}
			probes, readErr := os.ReadFile(countPath)
			if readErr != nil || strings.Count(string(probes), "1\n") != 1 {
				t.Fatalf("help probes=%q err=%v", probes, readErr)
			}
		})
	}
}

func waitForPause(t *testing.T, pause, pidPath string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pidPath); err == nil {
			t.Fatal("daemon state was published before the post-probe barrier")
		}
		if data, err := os.ReadFile(pause); err == nil && len(data) > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("startup did not reach the post-probe barrier")
}

func TestInterruptDuringChildProbeAbortsStart(t *testing.T) {
	exe, dir := helperEnvironment(t, "kas-help-hold")
	t.Setenv("KCLW_BACKEND", "kas")
	t.Setenv("KCLW_KIROCREW_BIN", exe)
	t.Setenv("KCLW_KIRO_BIN", "must-not-resolve-kiro-cli")
	t.Setenv("KCLW_COMMAND_TIMEOUT", "30s")
	cmd := exec.Command(exe, "start")
	armSignalTarget(cmd)
	var output strings.Builder
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	finished := false
	t.Cleanup(func() {
		if finished || cmd.Process == nil {
			return
		}
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	address := string(waitForFile(t, filepath.Join(dir, "probe-addr")))
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatalf("child probe not active: %v", err)
	}
	_ = conn.Close()
	if err = interruptStartup(cmd); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
		finished = true
		if err == nil || !strings.Contains(output.String(), "startup interrupted") {
			t.Fatalf("start err=%v output=%s", err, output.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("readiness wait ignored the interrupt")
	}
	lock, lockErr := daemon.Acquire(filepath.Join(dir, "watchdog.pid.control.lock"))
	if lockErr != nil {
		t.Fatalf("lifecycle lock still held: %v", lockErr)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if again, err := net.DialTimeout("tcp", address, 200*time.Millisecond); err == nil {
		_ = again.Close()
		t.Fatal("child probe survived the interrupted start")
	}
}

func TestKASStopReapsLoginLauncherChild(t *testing.T) {
	exe, dir := helperEnvironment(t, "login-launcher")
	t.Setenv("KCLW_BACKEND", "kas")
	t.Setenv("KCLW_KIROCREW_BIN", exe)
	t.Setenv("KCLW_KIRO_BIN", "must-not-resolve-kiro-cli")
	requireCommand(t, exe, "start")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	address := string(waitForFile(t, filepath.Join(dir, "child-address")))
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatalf("login worker not active: %v", err)
	}
	_ = conn.Close()
	requireCommand(t, exe, "stop")
	if conn, err = net.DialTimeout("tcp", address, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatal("login worker survived stop")
	}
}

func TestKASStopReapsActiveLoginChild(t *testing.T) {
	exe, dir := helperEnvironment(t, "login-hang")
	t.Setenv("KCLW_BACKEND", "kas")
	t.Setenv("KCLW_KIROCREW_BIN", exe)
	t.Setenv("KCLW_KIRO_BIN", "must-not-resolve-kiro-cli")
	requireCommand(t, exe, "start")
	t.Cleanup(func() { _, _ = invoke(exe, "stop") })
	address := string(waitForFile(t, filepath.Join(dir, "child-address")))
	requireCommand(t, exe, "stop")
	if conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatal("KAS login child survived stop")
	}
}

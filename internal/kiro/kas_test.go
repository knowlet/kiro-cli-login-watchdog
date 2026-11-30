package kiro

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/knowlet/kiro-cli-login-watchdog/internal/config"
)

// Re-exec the test binary: exercise argv, pipes and cancellation on every CI OS
// without KiroCrew, a shell, network access or a real credential store.
func runKASHelper(args []string) int {
	if raw := os.Getenv("KCLW_KAS_EXPECT"); raw != "" {
		var want []string
		if json.Unmarshal([]byte(raw), &want) != nil || !reflect.DeepEqual(args, want) {
			return 91
		}
	}
	if os.Getenv("KCLW_KAS_SCRUB") == "1" {
		for _, entry := range os.Environ() {
			key, _, ok := strings.Cut(entry, "=")
			if ok && (strings.EqualFold(key, "PYTHONPATH") || strings.EqualFold(key, "PYTHONHOME")) {
				return 94
			}
		}
	}
	args = stripBundledPythonArgs(args)
	if len(args) < 2 || args[0] != "kas" {
		return 90
	}
	if want := os.Getenv("KCLW_KAS_HOME"); want != "" && os.Getenv("KIROCREW_HOME") != want {
		return 92
	}
	mode := os.Getenv("KCLW_KAS_CASE")
	switch args[1] {
	case "--help":
		switch mode {
		case "localized-help":
			// GNU gettext consults LANGUAGE before LC_ALL. A translated
			// heading is what a localized argparse prints unless the probe
			// clears LANGUAGE and sets LC_ALL=C.
			if os.Getenv("LC_ALL") != "C" || os.Getenv("LANGUAGE") != "" {
				fmt.Println("utilisation : kirocrew kas [-h] {install,status,remove,login,whoami,logout} ...")
				return 0
			}
		case "huge-help":
			fmt.Print(strings.Repeat("x", kasHelpProbeLimit+1))
			return 0
		case "linger-help":
			// Exit immediately, but leave a descendant holding the inherited
			// stdout pipe so the parent's read does not see EOF.
			exe, err := os.Executable()
			if err != nil {
				return 2
			}
			cmd := exec.Command(exe, "kas", "--help")
			cmd.Env = append(os.Environ(), "KCLW_KAS_CASE=linger-hold")
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			detachLinger(cmd)
			if err = cmd.Start(); err != nil {
				return 2
			}
			if path := os.Getenv("KCLW_KAS_LINGER_PID"); path != "" {
				_ = os.WriteFile(path, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
			}
			return 0
		case "exit-signal":
			conn := dialExitSignal()
			if conn != nil {
				_ = conn.Close()
			}
			return 0
		case "linger-hold":
			conn := dialExitSignal()
			if conn != nil {
				defer func() { _ = conn.Close() }()
			}
			time.Sleep(20 * time.Second)
			return 0
		case "closed-fds-help":
			// Close both output descriptors, then keep a descendant that has
			// also closed them. The parent's read returns before the deadline
			// and Wait is what blocks.
			exe, err := os.Executable()
			if err != nil {
				return 2
			}
			null, err := os.Open(os.DevNull)
			if err != nil {
				return 2
			}
			cmd := exec.Command(exe, "kas", "--help")
			cmd.Env = append(os.Environ(), "KCLW_KAS_CASE=closed-fds-hold")
			cmd.Stdin = null
			cmd.Stdout = null
			cmd.Stderr = null
			detachLinger(cmd)
			if err = cmd.Start(); err != nil {
				return 2
			}
			if path := os.Getenv("KCLW_KAS_LINGER_PID"); path != "" {
				_ = os.WriteFile(path, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
			}
			_ = os.Stdout.Close()
			_ = os.Stderr.Close()
			time.Sleep(30 * time.Second)
			return 0
		case "closed-fds-hold":
			conn := dialExitSignal()
			if conn != nil {
				defer func() { _ = conn.Close() }()
			}
			_ = os.Stdout.Close()
			_ = os.Stderr.Close()
			time.Sleep(30 * time.Second)
			return 0
		}
		fmt.Println("usage: kirocrew kas [-h] {install,status,remove,login,whoami,logout} ...")
		return 0
	case "whoami", "logout":
		switch mode {
		case "signed-out":
			fmt.Fprintln(os.Stderr, "Not signed in to Kiro Crew.")
			return 1
		case "ansi-signed-out":
			fmt.Fprintln(os.Stderr, "\x1b[31mNot signed in to Kiro Crew.\x1b[0m")
			return 1
		case "legacy":
			fmt.Fprintln(os.Stderr, "Not logged in")
			return 1
		case "traceback":
			fmt.Fprintln(os.Stderr, "Traceback: vault unavailable")
			return 1
		case "mixed":
			fmt.Fprintln(os.Stderr, "Not signed in to Kiro Crew.\nConnection failed")
			return 1
		case "wrong-exit":
			fmt.Fprintln(os.Stderr, "Not signed in to Kiro Crew.")
			return 2
		case "flags":
			fmt.Fprintln(os.Stderr, "usage: kirocrew: invalid choice: 'whoami'")
			return 2
		case "empty":
			return 1
		case "wait":
			time.Sleep(time.Minute)
		}
		fmt.Println("Signed in to Kiro Crew: BuilderId (builder_id)")
		return 0
	case "login":
		if mode == "launcher-hold" {
			return runLoginLauncher()
		}
		if mode == "stdout-orphan" {
			return runStdoutOrphan(0)
		}
		if mode == "stdout-orphan-fail" {
			return runStdoutOrphan(7)
		}
		if mode == "stdout-hold" {
			conn := dialExitSignal()
			if conn != nil {
				defer func() { _ = conn.Close() }()
			}
			time.Sleep(30 * time.Second)
			return 0
		}
		if mode == "login-hold" {
			conn := dialExitSignal()
			if conn != nil {
				defer func() { _ = conn.Close() }()
			}
			time.Sleep(30 * time.Second)
			return 0
		}
		// The exact upstream prompt, including a URL that has neither /device nor
		// user_code. Its code arrives on the following line.
		fmt.Println("Open https://example.test/activate in a browser on any device")
		fmt.Println("code: ABCD-EFGH")
		fmt.Println("Waiting for approval; this prompt expires at 2026-10-27T12:00:00Z ...")
		if mode == "wait" {
			time.Sleep(time.Minute)
		}
		return 0
	}
	return 93
}

func stripBundledPythonArgs(args []string) []string {
	if len(args) >= 4 && args[0] == "-s" && args[1] == "-P" && args[2] == "-m" && args[3] == "kiro_crew" {
		return args[4:]
	}
	return args
}

// runStdoutOrphan exits after starting the worker, leaving that worker
// holding the inherited stdout pipe.
func runStdoutOrphan(code int) int {
	exe, err := os.Executable()
	if err != nil {
		return 2
	}
	cmd := exec.Command(exe, "kas", "login")
	cmd.Env = append(os.Environ(), "KCLW_KAS_CASE=stdout-hold")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		return 2
	}
	return code
}

// runLoginLauncher is the desktop shim: it starts the worker that owns the
// pending login and waits. Killing only this process leaves that worker alive.
func runLoginLauncher() int {
	exe, err := os.Executable()
	if err != nil {
		return 2
	}
	cmd := exec.Command(exe, "kas", "login")
	cmd.Env = append(os.Environ(), "KCLW_KAS_CASE=login-hold")
	null, err := os.Open(os.DevNull)
	if err != nil {
		return 2
	}
	defer func() { _ = null.Close() }()
	cmd.Stdin = null
	cmd.Stdout = null
	cmd.Stderr = null
	if err = cmd.Start(); err != nil {
		return 2
	}
	_ = cmd.Wait()
	return 0
}

// dialExitSignal keeps a TCP connection open until this process exits.
// The test observes EOF on its accepted socket, which happens when the
// process dies even if the PID remains a zombie.
func dialExitSignal() io.Closer {
	addr := os.Getenv("KCLW_KAS_LINGER_ADDR")
	if addr == "" {
		return nil
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	return conn
}

func kasClient(t *testing.T, mode string, logger *log.Logger) *Client {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KCLW_KAS_HELPER", "1")
	t.Setenv("KCLW_KAS_CASE", mode)
	t.Setenv("KCLW_KAS_EXPECT", "")
	t.Setenv("KCLW_KAS_HOME", "")
	return New(config.Config{Backend: config.BackendKAS, KiroCrewBin: exe,
		KiroBin: "must-not-run-kiro-cli", AuthMethod: config.AuthBuilderID,
		CommandTimeout: 3 * time.Second, LoginTimeout: 5 * time.Second}, logger)
}

func expectKASArgs(t *testing.T, args ...string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KCLW_KAS_EXPECT", string(raw))
}

func TestKASLoginArguments(t *testing.T) {
	url := "https://example.awsapps.com/start; echo $(whoami) & ignored"
	for _, tc := range []struct {
		method string
		args   []string
	}{
		{config.AuthIdentityCenter, []string{"kas", "login", "--provider", "idc", "--start-url", url, "--region", "ap-northeast-1"}},
		{config.AuthBuilderID, []string{"kas", "login", "--provider", "builder_id"}},
		{config.AuthGoogle, []string{"kas", "login", "--provider", "google"}},
		{config.AuthGitHub, []string{"kas", "login", "--provider", "github"}},
	} {
		t.Run(tc.method, func(t *testing.T) {
			c := kasClient(t, "healthy", nil)
			c.authMethod = tc.method
			c.identityURL = url
			c.region = "ap-northeast-1"
			expectKASArgs(t, tc.args...)
			if err := c.Login(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestKASWhoAmIClassification(t *testing.T) {
	for _, tc := range []struct {
		mode             string
		healthy, wantErr bool
	}{
		{"healthy", true, false}, {"signed-out", false, false}, {"ansi-signed-out", false, false},
		{"legacy", false, true}, {"traceback", false, true}, {"mixed", false, true},
		{"wrong-exit", false, true}, {"flags", false, true}, {"empty", false, true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			c := kasClient(t, tc.mode, nil)
			expectKASArgs(t, "kas", "whoami")
			healthy, _, err := c.WhoAmI(context.Background())
			if healthy != tc.healthy || (err != nil) != tc.wantErr {
				t.Fatalf("healthy=%v err=%v", healthy, err)
			}
			if err != nil && !strings.Contains(err.Error(), "kirocrew kas whoami") {
				t.Fatal(err)
			}
		})
	}
	t.Run("missing executable does not fall back", func(t *testing.T) {
		c := kasClient(t, "healthy", nil)
		c.bin += " ; echo injected"
		if ok, _, err := c.WhoAmI(context.Background()); ok || err == nil {
			t.Fatalf("healthy=%v err=%v", ok, err)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		c := kasClient(t, "wait", nil)
		c.commandTimeout = 50 * time.Millisecond
		if _, _, err := c.WhoAmI(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		c := kasClient(t, "healthy", nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, _, err := c.WhoAmI(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestKASLogoutAndInheritedHome(t *testing.T) {
	c := kasClient(t, "healthy", nil)
	home := t.TempDir()
	t.Setenv("KIROCREW_HOME", home)
	t.Setenv("KCLW_KAS_HOME", home)
	expectKASArgs(t, "kas", "logout")
	if err := c.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KCLW_KAS_CASE", "traceback")
	if err := c.Logout(context.Background()); err == nil {
		t.Fatal("logout failure ignored")
	}
}

func TestKASDeviceFlowAndRedaction(t *testing.T) {
	var logs bytes.Buffer
	c := kasClient(t, "healthy", log.New(&logs, "", 0))
	calls := 0
	if err := c.Login(context.Background(), func(flow DeviceFlow) error {
		calls++
		if flow.Code != "ABCD-EFGH" || flow.URL != "https://example.test/activate" {
			return fmt.Errorf("unexpected flow: %+v", flow)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("callbacks=%d", calls)
	}
	if strings.Contains(logs.String(), "ABCD") || strings.Contains(logs.String(), "https://") {
		t.Fatalf("credential leaked: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "kirocrew kas:") {
		t.Fatal("missing KAS log label")
	}
}

func TestBundledLauncherPreservesStartURL(t *testing.T) {
	url := "https://d-example.awsapps.com/start?directory_id=d-example&client_id=abc"
	root := t.TempDir()
	python := filepath.Join(root, "python.exe")
	copyExecutable(t, python)
	shim := filepath.Join(root, "bin", "kirocrew.cmd")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim, []byte(bundleKiroCrewShim), 0o755); err != nil {
		t.Fatal(err)
	}
	c := kasClient(t, "healthy", nil)
	c.bin = shim
	c.authMethod = config.AuthIdentityCenter
	c.identityURL = url
	c.region = "ap-northeast-1"
	if runtime.GOOS != "windows" {
		got, err := c.command(context.Background(), c.LoginArgs()...)
		if err != nil {
			t.Fatal(err)
		}
		if got.Path != shim {
			t.Fatalf("non-Windows launcher rewritten to %s", got.Path)
		}
		return
	}
	t.Setenv("PYTHONPATH", "injected")
	t.Setenv("PYTHONHOME", "injected")
	t.Setenv("KCLW_KAS_SCRUB", "1")
	expectKASArgs(t, "-s", "-P", "-m", "kiro_crew", "kas", "login", "--provider", "idc", "--start-url", url, "--region", "ap-northeast-1")
	if err := c.Login(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestCustomCmdLauncherIsNotBypassed(t *testing.T) {
	root := t.TempDir()
	python := filepath.Join(root, "python.exe")
	if err := os.WriteFile(python, []byte("not a substitute"), 0o755); err != nil {
		t.Fatal(err)
	}
	custom := "@echo off\r\nsetlocal\r\nset \"KIROCREW_HOME=D:\\other-vault\"\r\n\"%~dp0..\\python.exe\" -s -P -m kiro_crew %*\r\n"
	shim := filepath.Join(root, "bin", "kirocrew.cmd")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim, []byte(custom), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{config.BackendKAS, config.BackendKiroCLI} {
		c := kasClient(t, "healthy", nil)
		c.backend = backend
		c.bin = shim
		got, err := c.command(context.Background(), "whoami")
		if err == nil && got.Path != shim {
			t.Fatalf("%s bypassed custom launcher: %s", backend, got.Path)
		}
		if runtime.GOOS == "windows" && err == nil {
			t.Fatalf("%s accepted an unrecognized batch launcher", backend)
		}
	}
	if runtime.GOOS == "windows" {
		c := kasClient(t, "healthy", nil)
		c.bin = shim
		err := c.CheckCapabilities(context.Background())
		if err == nil || !strings.Contains(err.Error(), "KCLW_KIROCREW_BIN") || !strings.Contains(err.Error(), "&") {
			t.Fatal(err)
		}
	}
}

func TestWindowsBatchLauncherPolicy(t *testing.T) {
	root := t.TempDir()
	python := filepath.Join(root, "python.exe")
	if err := os.WriteFile(python, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	exact := filepath.Join(root, "bin", "kirocrew.cmd")
	if err := os.MkdirAll(filepath.Dir(exact), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exact, []byte(bundleKiroCrewShim), 0o644); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(root, "custom.cmd")
	if err := os.WriteFile(custom, []byte("@echo off\r\nset \"KIROCREW_HOME=D:\\other-vault\"\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := windowsBatchLauncherError("windows", config.BackendKAS, custom); err == nil || !strings.Contains(err.Error(), "KCLW_KIROCREW_BIN") {
		t.Fatal(err)
	}
	if err := windowsBatchLauncherError("windows", config.BackendKiroCLI, custom); err == nil || !strings.Contains(err.Error(), "KCLW_KIRO_BIN") {
		t.Fatal(err)
	}
	if err := windowsBatchLauncherError("windows", config.BackendKiroCLI, exact); err == nil {
		t.Fatal("kiro-cli bundle shim would still be parsed by cmd.exe")
	}
	if err := windowsBatchLauncherError("linux", config.BackendKAS, custom); err != nil {
		t.Fatal(err)
	}
	if err := windowsBatchLauncherError("windows", config.BackendKAS, exact); err != nil {
		t.Fatal(err)
	}
	if err := windowsBatchLauncherError("windows", config.BackendKAS, python); err != nil {
		t.Fatal(err)
	}
}

func TestCancelAfterHelpParseIsHonored(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	afterHelpParse = func(context.Context) { cancel() }
	t.Cleanup(func() { afterHelpParse = nil })
	c := kasClient(t, "healthy", nil)
	err := c.CheckCapabilities(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func copyExecutable(t *testing.T, dst string) {
	t.Helper()
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLoginPipeDelayKillsStdoutWorker(t *testing.T) {
	for _, mode := range []string{"stdout-orphan", "stdout-orphan-fail"} {
		t.Run(mode, func(t *testing.T) {
			conn := listenForDescendant(t)
			c := kasClient(t, mode, nil)
			err := c.Login(context.Background(), nil)
			var exitErr *exec.ExitError
			switch mode {
			case "stdout-orphan":
				if !errors.Is(err, exec.ErrWaitDelay) {
					t.Fatalf("err=%v", err)
				}
			default:
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 || errors.Is(err, exec.ErrWaitDelay) {
					t.Fatalf("err=%v", err)
				}
			}
			requireDescendantEOF(t, <-conn)
		})
	}
}

func TestReplacedBundleShimIsRejected(t *testing.T) {
	root := t.TempDir()
	python := filepath.Join(root, "python.exe")
	if err := os.WriteFile(python, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(root, "bin", "kirocrew.cmd")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim, []byte(bundleKiroCrewShim), 0o644); err != nil {
		t.Fatal(err)
	}
	path, _, scrub, err := resolveExecutable("windows", config.BackendKAS, shim, []string{"kas", "whoami"})
	if err != nil || !scrub || filepath.Base(path) != "python.exe" {
		t.Fatalf("path=%s scrub=%v err=%v", path, scrub, err)
	}
	custom := "@echo off\r\nset \"KIROCREW_HOME=D:\\other-vault\"\r\n"
	if err := os.WriteFile(shim, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = resolveExecutable("windows", config.BackendKAS, shim, []string{"kas", "login"}); err == nil {
		t.Fatal("replaced batch launcher was accepted")
	}
	if runtime.GOOS == "windows" {
		c := kasClient(t, "healthy", nil)
		c.bin = shim
		if _, err := c.command(context.Background(), "whoami"); err == nil {
			t.Fatal("command constructed an unrecognized batch launcher")
		}
	}
}

func TestKASLoginTimeoutKillsLauncherChild(t *testing.T) {
	conn := listenForDescendant(t)
	c := kasClient(t, "launcher-hold", nil)
	c.loginTimeout = 2 * time.Second
	started := time.Now()
	err := c.Login(context.Background(), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("elapsed=%s err=%v", time.Since(started), err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatalf("login returned after %s", time.Since(started))
	}
	requireDescendantEOF(t, <-conn)
}

func TestKASLoginCancellation(t *testing.T) {
	t.Run("notification failure", func(t *testing.T) {
		c := kasClient(t, "wait", nil)
		sentinel := errors.New("notification unavailable")
		if err := c.Login(context.Background(), func(DeviceFlow) error { return sentinel }); !errors.Is(err, sentinel) {
			t.Fatal(err)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		c := kasClient(t, "wait", nil)
		c.loginTimeout = 80 * time.Millisecond
		if err := c.Login(context.Background(), nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}

func TestKASPromptCueIsSpecific(t *testing.T) {
	for _, line := range []string{
		"Documentation: https://example.test/activate",
		"Open https://example.test/activate for documentation",
		"Could not open https://example.test/activate",
	} {
		if got := deviceURLCandidates(line); len(got) != 0 {
			t.Fatalf("accepted non-prompt %q", line)
		}
	}
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/knowlet/kiro-cli-login-watchdog/internal/config"
	"github.com/knowlet/kiro-cli-login-watchdog/internal/daemon"
	"github.com/knowlet/kiro-cli-login-watchdog/internal/kiro"
	"github.com/knowlet/kiro-cli-login-watchdog/internal/notifier"
	"github.com/knowlet/kiro-cli-login-watchdog/internal/watchdog"
)

const version = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usageError()
	}
	command := args[0]
	switch command {
	case "run", "once", "start", "stop", "status":
		fs := flag.NewFlagSet(command, flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		envFile := fs.String("env-file", "", "load configuration from KEY=VALUE file")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageError()
		}
		if err := config.LoadEnvFile(*envFile); err != nil {
			return err
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		if command == "run" || command == "once" || command == "start" {
			if err := cfg.ValidateRuntime(); err != nil {
				return err
			}
			bin, envKey := cfg.Executable()
			resolved, err := exec.LookPath(bin)
			if err != nil {
				return fmt.Errorf("resolve %s: %w", envKey, err)
			}
			resolved, err = filepath.Abs(resolved)
			if err != nil {
				return fmt.Errorf("resolve executable path: %w", err)
			}
			if cfg.Backend == config.BackendKAS {
				cfg.KiroCrewBin = resolved
			} else {
				cfg.KiroBin = resolved
			}
			// One signal context covers the help probe and the decision to publish
			// state or spawn the detached child. Cancelling it after the probe
			// drops a SIGTERM that arrives while help output is parsed.
			sigCtx, stopSignals := signalContext()
			defer stopSignals()
			if err := kiro.New(cfg, nil).CheckCapabilities(sigCtx); err != nil {
				return err
			}
			if err := blockBeforeStart(sigCtx); err != nil {
				return err
			}
			if err := sigCtx.Err(); err != nil {
				return err
			}
			switch command {
			case "run":
				return runForeground(sigCtx, cfg, false)
			case "once":
				return runForeground(sigCtx, cfg, true)
			case "start":
				return startDaemon(sigCtx, cfg)
			}
		}
		switch command {
		case "stop":
			return stopDaemon(cfg)
		case "status":
			return statusDaemon(cfg)
		}
	case "version", "--version", "-v":
		fmt.Printf("kiro-cli-login-watchdog %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
		return nil
	case "help", "--help", "-h":
		printUsage()
		return nil
	default:
		return usageError()
	}
	return nil
}

func runForeground(ctx context.Context, cfg config.Config, once bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	instance, err := daemon.Start(cfg.PIDFile, cancel)
	if err != nil {
		return fmt.Errorf("claim watchdog instance: %w", err)
	}
	defer instance.Close()
	logger := log.New(os.Stderr, "kclw ", log.LstdFlags|log.Lmsgprefix)
	client := kiro.New(cfg, logger)
	n := notifier.NewTelegram(cfg.TelegramBotToken, cfg.TelegramChatID)
	w := watchdog.New(cfg, client, n, logger)
	if once {
		return w.Check(ctx)
	}
	return w.Run(ctx)
}

func startDaemon(ctx context.Context, cfg config.Config) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Serialize launch/stop transitions. The child independently acquires and
	// holds the instance lock for its entire lifetime, including foreground mode.
	transition, err := daemon.Acquire(cfg.PIDFile + ".control.lock")
	if err != nil {
		return err
	}
	defer func() { _ = transition.Close() }()
	probe, err := daemon.Acquire(cfg.PIDFile + ".lock")
	if err != nil {
		return err
	}
	if err := probe.Close(); err != nil {
		return fmt.Errorf("release instance probe: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(cfg.LogFile), 0o700); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	logFile, err := os.OpenFile(cfg.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	defer func() { _ = logFile.Close() }()
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	// Only re-exec this binary; no shell and no user-supplied executable/argv.
	// The env file was already loaded. Inherit it rather than loading it twice.
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command(exe, "run")
	cmd.Env = os.Environ()
	cmd.Stdout, cmd.Stderr = logFile, logFile
	daemon.Detach(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	pid := cmd.Process.Pid
	// Wait owns this handle. Release would race with it. The child is in its
	// own session, so when start returns successfully this process can exit
	// and abandon the wait without signaling the daemon.
	exitCh := make(chan error, 1)
	go func() { exitCh <- cmd.Wait() }()

	watchCtx, cancelWatch := context.WithCancel(context.Background())
	defer cancelWatch()
	readyCh := make(chan struct{}, 1)
	go watchDaemonReady(watchCtx, cfg.PIDFile, pid, readyCh)

	timer := time.NewTimer(daemonReadinessBudget(cfg))
	defer timer.Stop()
	select {
	case err := <-exitCh:
		return daemonExitedBeforeReady(err, cfg.LogFile)
	case <-readyCh:
		fmt.Printf("started kiro-cli-login-watchdog (pid %d)\nlog: %s\n", pid, cfg.LogFile)
		return nil
	case <-timer.C:
		select {
		case err := <-exitCh:
			return daemonExitedBeforeReady(err, cfg.LogFile)
		default:
			// Retained child handle from Start, never a PID loaded from a file.
			_ = cmd.Process.Kill()
			err := <-exitCh
			if err != nil {
				return fmt.Errorf("daemon did not become ready: %w; inspect %s", err, cfg.LogFile)
			}
			return fmt.Errorf("daemon did not become ready; inspect %s", cfg.LogFile)
		}
	}
}

// daemonReadinessBudget is how long start waits for the detached child to
// publish a live control record. KAS repeats its bounded compatibility probe
// before that record exists, so the budget includes the probe's full timeout.
func daemonReadinessBudget(cfg config.Config) time.Duration {
	budget := 5 * time.Second
	if cfg.Backend == config.BackendKAS {
		budget += cfg.CommandTimeout
	}
	return budget
}

func daemonExitedBeforeReady(err error, logFile string) error {
	if err == nil {
		return fmt.Errorf("daemon exited before becoming ready; inspect %s", logFile)
	}
	return fmt.Errorf("daemon exited before becoming ready: %w; inspect %s", err, logFile)
}

func watchDaemonReady(ctx context.Context, pidFile string, pid int, ready chan<- struct{}) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		record, readErr := daemon.ReadRecord(pidFile)
		if readErr == nil && record.PID == pid && daemon.Control(ctx, record, false) == nil {
			select {
			case ready <- struct{}{}:
			case <-ctx.Done():
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func stopDaemon(cfg config.Config) error {
	transition, err := daemon.Acquire(cfg.PIDFile + ".control.lock")
	if err != nil {
		return err
	}
	defer func() { _ = transition.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	record, running, err := daemon.Status(ctx, cfg.PIDFile)
	if err != nil {
		return err
	}
	if !running {
		return errors.New("watchdog is not running")
	}
	// Authenticated graceful cancellation on every OS, including Windows.
	// CommandContext terminates and reaps the active kiro-cli before unlocking.
	if err := daemon.Control(ctx, record, true); err != nil {
		return err
	}
	if err := daemon.WaitStopped(ctx, cfg.PIDFile, record); err != nil {
		return fmt.Errorf("wait for watchdog shutdown: %w", err)
	}
	fmt.Printf("stopped kiro-cli-login-watchdog (pid %d)\n", record.PID)
	return nil
}

func statusDaemon(cfg config.Config) error {
	record, running, err := daemon.Status(context.Background(), cfg.PIDFile)
	if err != nil {
		return err
	}
	if !running {
		fmt.Println("stopped")
		return nil
	}
	fmt.Printf("running (pid %d)\nlog: %s\n", record.PID, cfg.LogFile)
	return nil
}

// blockBeforeStart holds the process after preflight when
// KCLW_BLOCK_BEFORE_START names a file. The test learns the listen address
// from that file, connects, and then signals. A cancelled context returns
// before any daemon state is published.
func blockBeforeStart(ctx context.Context) error {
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

func signalContext() (context.Context, context.CancelFunc) {
	if runtime.GOOS == "windows" {
		return signal.NotifyContext(context.Background(), os.Interrupt)
	}
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func usageError() error {
	printUsage()
	return fmt.Errorf("usage: kiro-cli-login-watchdog <start|stop|status|run|once|version> [--env-file path]")
}

func printUsage() {
	fmt.Print(`kiro-cli-login-watchdog - keep Kiro CLI or KiroCrew KAS authentication alive

Usage:
  kiro-cli-login-watchdog start [--env-file .env]   Start detached daemon
  kiro-cli-login-watchdog stop  [--env-file .env]   Stop daemon
  kiro-cli-login-watchdog status [--env-file .env]  Show daemon status
  kiro-cli-login-watchdog run   [--env-file .env]   Run in foreground
  kiro-cli-login-watchdog once  [--env-file .env]   Check once and exit
  kiro-cli-login-watchdog version
`)
}

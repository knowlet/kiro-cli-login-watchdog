package kiro

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/knowlet/kiro-cli-login-watchdog/internal/config"
)

type DeviceFlow struct {
	Code string
	URL  string
}

type Client struct {
	backend        string
	bin            string
	authMethod     string
	identityURL    string
	region         string
	commandTimeout time.Duration
	loginTimeout   time.Duration
	logger         *log.Logger
}

func New(cfg config.Config, logger *log.Logger) *Client {
	bin, _ := cfg.Executable()
	return &Client{backend: cfg.Backend, bin: bin, authMethod: cfg.AuthMethod,
		identityURL: cfg.IdentityProvider, region: cfg.Region,
		commandTimeout: cfg.CommandTimeout, loginTimeout: cfg.LoginTimeout, logger: logger}
}

// command deliberately uses argv, never a shell. bin is trusted local operator
// configuration (KCLW_KIRO_BIN / KCLW_KIROCREW_BIN), not CLI output or
// notification input. Do not split it on spaces: a path can contain spaces.
//
// The Windows desktop bundle's kirocrew.cmd is a cmd.exe shim. cmd.exe splits
// an unquoted ampersand before Python starts, so that exact shim, and only
// that shim, is replaced by the adjacent python.exe using -s -P -m kiro_crew.
// Any other launcher is executed as configured so it can apply KIROCREW_HOME.
func (c *Client) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	if c.backend == config.BackendKAS {
		args = append([]string{"kas"}, args...)
	}
	bin, args, scrub, err := resolveExecutable(runtime.GOOS, c.backend, c.bin, args)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	// Bound waiting on descriptors inherited by a misbehaving descendant.
	cmd.WaitDelay = 2 * time.Second
	if scrub {
		// The shim clears PYTHONPATH and PYTHONHOME before starting Python.
		cmd.Env = withoutPythonLauncherEnv(os.Environ())
	}
	return cmd, nil
}

// resolveExecutable chooses the process to run. On Windows an unrecognized
// batch file is rejected every time, including after a running daemon's
// validated shim is replaced, instead of being handed to cmd.exe.
func resolveExecutable(goos, backend, bin string, args []string) (string, []string, bool, error) {
	if goos != "windows" {
		return bin, args, false, nil
	}
	switch strings.ToLower(filepath.Ext(bin)) {
	case ".cmd", ".bat":
	default:
		return bin, args, false, nil
	}
	if backend == config.BackendKAS {
		if python, ok := bundledKiroCrewPython(bin); ok {
			return python, append([]string{"-s", "-P", "-m", "kiro_crew"}, args...), true, nil
		}
	}
	return "", nil, false, windowsBatchLauncherError(goos, backend, bin)
}

// bundleKiroCrewShim is the desktop bundle launcher written by
// packaging/build-desktop.sh. It must match as a whole: a custom kirocrew.cmd
// that sets KIROCREW_HOME is a different launcher and has to run itself.
const bundleKiroCrewShim = "@echo off\r\nsetlocal\r\nset \"PYTHONPATH=\"\r\nset \"PYTHONHOME=\"\r\n\"%~dp0..\\python.exe\" -s -P -m kiro_crew %*\r\n"

// bundledKiroCrewPython reports the interpreter for the supported Windows
// bundle shim: "%~dp0..\python.exe" beside bin\kirocrew.cmd or Scripts\kirocrew.cmd.
func bundledKiroCrewPython(bin string) (string, bool) {
	if !strings.EqualFold(filepath.Base(bin), "kirocrew.cmd") {
		return "", false
	}
	body, err := os.ReadFile(bin)
	if err != nil || len(body) > 4096 || normalizeShim(body) != normalizeShim([]byte(bundleKiroCrewShim)) {
		return "", false
	}
	python := filepath.Clean(filepath.Join(filepath.Dir(bin), "..", "python.exe"))
	info, err := os.Stat(python)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return python, true
}

func normalizeShim(body []byte) string {
	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.TrimSpace(text)
}

// windowsBatchLauncherError rejects a .cmd or .bat the watchdog would pass to
// cmd.exe. Help does not contain '&', so the probe can succeed while login
// splits an Identity Center start URL. The supported bundle shim is allowed
// only for KAS, where it is replaced with python.exe before execution.
func windowsBatchLauncherError(goos, backend, bin string) error {
	if goos != "windows" {
		return nil
	}
	switch strings.ToLower(filepath.Ext(bin)) {
	case ".cmd", ".bat":
	default:
		return nil
	}
	if backend == config.BackendKAS {
		if _, ok := bundledKiroCrewPython(bin); ok {
			return nil
		}
	}
	key := "KCLW_KIRO_BIN"
	if backend == config.BackendKAS {
		key = "KCLW_KIROCREW_BIN"
	}
	return fmt.Errorf("%s %q is a Windows batch launcher; cmd.exe can split an Identity Center start URL at '&', and skipping the launcher would drop settings such as KIROCREW_HOME. Use a native executable, or the desktop bundle's kirocrew.cmd next to python.exe", key, bin)
}

func withoutPythonLauncherEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok && (strings.EqualFold(key, "PYTHONPATH") || strings.EqualFold(key, "PYTHONHOME")) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// run executes cmd. KAS authentication commands kill the whole process tree
// when ctx ends: kirocrew.cmd's Python child otherwise keeps polling and can
// write the vault after the direct child is gone. WaitDelay only stops the
// wait for inherited pipes.
func (c *Client) run(ctx context.Context, cmd *exec.Cmd) error {
	if c.backend != config.BackendKAS {
		return cmd.Run()
	}
	tree, err := armProbeTree(cmd)
	if err != nil {
		return err
	}
	defer tree.release()
	if err = cmd.Start(); err != nil {
		return err
	}
	if err = tree.started(); err != nil {
		tree.kill()
		_ = cmd.Wait()
		return err
	}
	reaped := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			runProbeCancelHook()
			tree.kill()
		case <-reaped:
		}
	}()
	waitErr := cmd.Wait()
	// A descendant can still hold a pipe after the launcher exits. Go reports
	// ErrWaitDelay only when the launcher's own status is success; a nonzero
	// status hides that and would skip the kill. Any failed wait drops the
	// rest of the group, and the launcher's error is what the caller sees.
	if ctx.Err() != nil || waitErr != nil {
		tree.kill()
	}
	close(reaped)
	waitForProbeStop(stopped)
	return waitErr
}

type syncBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (c *Client) output(ctx context.Context, args ...string) ([]byte, error) {
	cmd, err := c.command(ctx, args...)
	if err != nil {
		return nil, err
	}
	var buf syncBuffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = c.run(ctx, cmd)
	return buf.Bytes(), err
}

func (c *Client) commandName() string {
	if c.backend == config.BackendKAS {
		return "kirocrew kas"
	}
	return "kiro-cli"
}

func (c *Client) loggedOut(output string, exitCode int) bool {
	if c.backend == config.BackendKAS {
		// KiroCrew also uses exit 1 for Python crashes. Only its complete,
		// measured signed-out diagnostic is evidence that a login is needed.
		clean := strings.TrimSpace(ansiRE.ReplaceAllString(output, ""))
		return exitCode == 1 && clean == "Not signed in to Kiro Crew."
	}
	return exitCode > 0 && isLoggedOut(output)
}

func (c *Client) WhoAmI(ctx context.Context) (bool, string, error) {
	commandCtx, cancel := context.WithTimeout(ctx, c.commandTimeout)
	defer cancel()
	// Keep the health check compatible with Kiro CLI versions that do not support
	// `whoami --format json`. We only need the exit status plus the explicit
	// logged-out diagnostic; structured output is unnecessary here.
	out, err := c.output(commandCtx, "whoami")
	output := strings.TrimSpace(string(out))
	if commandCtx.Err() != nil {
		return false, output, fmt.Errorf("%s whoami interrupted: %w", c.commandName(), commandCtx.Err())
	}
	if err == nil {
		return true, output, nil
	}
	// A non-zero exit is not a dedicated authentication status. Only recognize
	// explicit logged-out diagnostics; flags, service, spawn and signal failures
	// must not start an interactive login. Do not log raw command output here.
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && c.loggedOut(output, exitErr.ExitCode()) {
		return false, output, nil
	}
	return false, output, fmt.Errorf("%s whoami failed: %w", c.commandName(), err)
}

var loggedOutRE = regexp.MustCompile("(?i)^(?:error:\\s*)?(?:you are )?not logged in[.!]?(?:\\s+(?:please (?:log in with|run)|run) `?kiro-cli login`?\\.?)?$")

func isLoggedOut(output string) bool {
	clean := strings.TrimSpace(ansiRE.ReplaceAllString(output, ""))
	if loggedOutRE.MatchString(clean) {
		return true
	}
	var diagnostic struct {
		Error string `json:"error"`
	}
	return json.Unmarshal([]byte(clean), &diagnostic) == nil && loggedOutRE.MatchString(diagnostic.Error)
}

func (c *Client) Logout(ctx context.Context) error {
	commandCtx, cancel := context.WithTimeout(ctx, c.commandTimeout)
	defer cancel()
	_, err := c.output(commandCtx, "logout")
	if commandCtx.Err() != nil {
		return fmt.Errorf("%s logout interrupted: %w", c.commandName(), commandCtx.Err())
	}
	if err != nil {
		return fmt.Errorf("%s logout: %w", c.commandName(), err)
	}
	return nil
}

func (c *Client) Login(ctx context.Context, onDeviceFlow func(DeviceFlow) error) error {
	loginCtx, cancel := context.WithTimeout(ctx, c.loginTimeout)
	defer cancel()
	parser := NewDeviceFlowParser(func(flow DeviceFlow) error {
		// Output may still drain after cancellation. Never send a newly parsed
		// prompt once the attempt has already expired or been stopped.
		if loginCtx.Err() != nil {
			return nil
		}
		if onDeviceFlow != nil {
			if err := onDeviceFlow(flow); err != nil {
				cancel()
				return err
			}
		}
		return nil
	})
	stdout := &loginOutput{client: c, parser: parser, cancel: cancel}
	stderr := &loginOutput{client: c, parser: parser, cancel: cancel}
	cmd, cmdErr := c.command(loginCtx, c.LoginArgs()...)
	if cmdErr != nil {
		return cmdErr
	}
	// With Writer outputs, os/exec owns the reader goroutines and Wait drains
	// both streams before returning. No StdoutPipe/Wait close-before-read race.
	cmd.Stdout, cmd.Stderr = stdout, stderr
	stopFallback := startDeviceFlowFallback(loginCtx, parser)
	waitErr := c.run(loginCtx, cmd)
	// Join the waiter before reading parser errors or returning to the caller.
	stopFallback()
	stdout.flush()
	stderr.flush()
	if loginCtx.Err() == nil {
		parser.Finalize()
	}
	if err := parser.Err(); err != nil {
		return err
	}
	if stdout.err != nil {
		return stdout.err
	}
	if stderr.err != nil {
		return stderr.err
	}
	if loginCtx.Err() != nil {
		return fmt.Errorf("%s login interrupted: %w", c.commandName(), loginCtx.Err())
	}
	if waitErr != nil {
		return fmt.Errorf("%s login failed: %w", c.commandName(), waitErr)
	}
	return nil
}

// The fixed window starts with the first complete weak candidate. It is not
// reset by output chatter: a CLI waiting for the user must receive a prompt.
// Stronger candidates arriving within the window still take precedence.
const weakDeviceURLGrace = 500 * time.Millisecond

func startDeviceFlowFallback(ctx context.Context, parser *DeviceFlowParser) func() {
	fallbackCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-fallbackCtx.Done():
			return
		case <-parser.weakReady:
		}
		timer := time.NewTimer(weakDeviceURLGrace)
		defer timer.Stop()
		select {
		case <-fallbackCtx.Done():
			return
		case <-timer.C:
			if fallbackCtx.Err() == nil {
				parser.Finalize()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// LoginArgs returns subcommand arguments; command adds the KAS namespace.
func (c *Client) LoginArgs() []string {
	if c.backend == config.BackendKAS {
		// KiroCrew owns the vault and always uses a device flow here. kiro-agent
		// itself is an ACP server, not a login CLI; legacy flags do not apply.
		switch c.authMethod {
		case config.AuthIdentityCenter:
			return []string{"login", "--provider", "idc", "--start-url", c.identityURL, "--region", c.region}
		case config.AuthBuilderID:
			return []string{"login", "--provider", "builder_id"}
		default:
			return []string{"login", "--provider", c.authMethod}
		}
	}
	args := []string{"login"}
	switch c.authMethod {
	case config.AuthIdentityCenter:
		// Match the operator-verified Identity Center invocation exactly. Some Kiro
		// CLI versions accept `--license pro`, but older builds can fail while
		// constructing the request when it is combined with an explicit identity
		// provider. The identity-provider/region pair is sufficient to select the
		// organization flow.
		args = append(args, "--identity-provider", c.identityURL, "--region", c.region)
	case config.AuthGoogle:
		args = append(args, "--social", "google")
	case config.AuthGitHub:
		args = append(args, "--social", "github")
	case config.AuthBuilderID:
		args = append(args, "--license", "free")
	}
	return append(args, "--use-device-flow")
}

const maxLoginLine = 1024 * 1024

// Each stream has one Writer; os/exec joins both copying goroutines before
// Login inspects err or flushes a final line without a newline.
type loginOutput struct {
	client             *Client
	parser             *DeviceFlowParser
	cancel             context.CancelFunc
	pending            []byte
	token              []byte
	ansiState          uint8
	incrementalBlocked bool
	err                error
}

func (w *loginOutput) Write(data []byte) (int, error) {
	total := len(data)
	for len(data) > 0 {
		n := bytes.IndexByte(data, '\n')
		complete := n >= 0
		if !complete {
			n = len(data)
		}
		if len(w.pending)+n > maxLoginLine {
			w.err = fmt.Errorf("%s login output line exceeds 1 MiB", w.client.commandName())
			w.pending = nil
			w.cancel()
			return total - len(data), w.err
		}
		chunk := data[:n]
		w.pending = append(w.pending, chunk...)
		data = data[n:]
		if complete {
			w.flush()
			data = data[1:]
		} else {
			w.feedDelimited(chunk)
		}
	}
	return total, nil
}

// feedDelimited scans only new bytes, retaining token/ANSI state across writes.
// Only code-bearing URLs can be emitted before line end, so cue context is not
// needed here. Lower-ranked candidates remain buffered for the whole-line parser.
func (w *loginOutput) feedDelimited(data []byte) {
	if w.incrementalBlocked || w.parser.complete() {
		return
	}
	for _, ch := range data {
		switch w.ansiState {
		case 1: // ESC must start a supported CSI sequence.
			if ch != '[' {
				w.incrementalBlocked = true
				return
			}
			w.ansiState = 2
			continue
		case 2, 3: // CSI parameters, followed by optional intermediates.
			if w.ansiState == 2 && (ch >= '0' && ch <= '9' || ch == ';' || ch == '?') {
				continue
			}
			if ch >= ' ' && ch <= '/' {
				w.ansiState = 3
				continue
			}
			if ch >= '@' && ch <= '~' {
				w.ansiState = 0
				continue
			}
			w.incrementalBlocked = true
			return
		}
		if ch == '\x1b' {
			w.ansiState = 1
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\f' {
			token := string(w.token)
			w.token = w.token[:0]
			candidates := deviceURLCandidates(token)
			if len(candidates) > 0 && candidates[0].strength == deviceURLWithCode {
				w.parser.Feed(token)
				if w.parser.complete() {
					return
				}
			}
			continue
		}
		w.token = append(w.token, ch)
	}
}

func (w *loginOutput) flush() {
	w.token = w.token[:0]
	w.ansiState = 0
	w.incrementalBlocked = false
	if len(w.pending) == 0 {
		return
	}
	line := string(w.pending)
	w.pending = w.pending[:0]
	if w.client.logger != nil {
		w.client.logger.Printf("%s: %s", w.client.commandName(), sanitizeLogLine(line))
	}
	w.parser.Feed(line)
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func sanitizeLogLine(line string) string {
	clean := ansiRE.ReplaceAllString(line, "")
	if codeRE.MatchString(clean) {
		return "[device code emitted; redacted]"
	}
	if len(deviceURLs(clean)) > 0 {
		return "[device login URL emitted; redacted]"
	}
	return clean
}

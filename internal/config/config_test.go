package config

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoadExplicitStateDirWithoutHome(t *testing.T) {
	stateDir := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "AppData", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "KCLW_PID_FILE", "KCLW_LOG_FILE"} {
		t.Setenv(key, "")
	}
	t.Setenv("KCLW_STATE_DIR", stateDir)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load with explicit state directory: %v", err)
	}
	if cfg.StateDir != stateDir {
		t.Errorf("StateDir = %q, want %q", cfg.StateDir, stateDir)
	}
	if want := filepath.Join(stateDir, "watchdog.pid"); cfg.PIDFile != want {
		t.Errorf("PIDFile = %q, want %q", cfg.PIDFile, want)
	}
	if want := filepath.Join(stateDir, "watchdog.log"); cfg.LogFile != want {
		t.Errorf("LogFile = %q, want %q", cfg.LogFile, want)
	}
}

func TestLoadStateDirectoryPaths(t *testing.T) {
	home := t.TempDir()
	explicit := filepath.Join(home, "explicit")
	appData := filepath.Join(home, "app-data")
	xdgState := filepath.Join(home, "xdg-state")
	defaultDir := filepath.Join(xdgState, "kiro-cli-login-watchdog")
	switch runtime.GOOS {
	case "darwin":
		defaultDir = filepath.Join(home, "Library", "Application Support", "kiro-cli-login-watchdog")
	case "windows":
		defaultDir = filepath.Join(appData, "kiro-cli-login-watchdog")
	}
	for _, key := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(key, home)
	}
	t.Setenv("AppData", appData)
	t.Setenv("XDG_STATE_HOME", xdgState)
	t.Setenv("XDG_CONFIG_HOME", "")
	for _, tt := range []struct {
		name, value, want string
	}{
		{"explicit", explicit, explicit},
		{"trimmed explicit", "  " + explicit + "  ", explicit},
		{"home expansion", "~/explicit", explicit},
		{"trimmed home expansion", "  ~/explicit  ", explicit},
		{"bare home", "~", home},
		{"home slash", "~/", home},
		{"home backslash", `~\`, home},
		{"trimmed bare home", "  ~  ", home},
		{"windows home separator", `~\explicit`, explicit},
		{"platform default", "", defaultDir},
		{"whitespace default", "  ", defaultDir},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KCLW_STATE_DIR", tt.value)
			pidFile := filepath.Join(home, "custom.pid")
			logFile := filepath.Join(home, "custom.log")
			t.Setenv("KCLW_PID_FILE", pidFile)
			t.Setenv("KCLW_LOG_FILE", logFile)
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.StateDir != tt.want {
				t.Errorf("StateDir = %q, want %q", cfg.StateDir, tt.want)
			}
			if cfg.PIDFile != pidFile || cfg.LogFile != logFile {
				t.Errorf("explicit file paths changed: PIDFile = %q, LogFile = %q", cfg.PIDFile, cfg.LogFile)
			}
		})
	}
}

func TestLoadWithoutStateDirectoryOrHomeFails(t *testing.T) {
	for _, key := range []string{"HOME", "USERPROFILE", "AppData", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "KCLW_STATE_DIR"} {
		t.Setenv(key, "")
	}
	if _, err := Load(); err == nil {
		t.Fatal("Load without an explicit or default state directory succeeded")
	}
}

func TestLoadTildePathsWithoutHomeFail(t *testing.T) {
	for _, key := range []string{"HOME", "USERPROFILE", "AppData", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "KCLW_STATE_DIR", "KCLW_PID_FILE", "KCLW_LOG_FILE"} {
		t.Setenv(key, "")
	}
	stateDir := t.TempDir()
	for _, tt := range []struct {
		name, key, value string
	}{
		{"state slash", "KCLW_STATE_DIR", "~/state"},
		{"state bare", "KCLW_STATE_DIR", "~"},
		{"state backslash", "KCLW_STATE_DIR", `~\state`},
		{"pid", "KCLW_PID_FILE", "~/watchdog.pid"},
		{"log", "KCLW_LOG_FILE", `~\watchdog.log`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KCLW_STATE_DIR", "")
			t.Setenv("KCLW_PID_FILE", "")
			t.Setenv("KCLW_LOG_FILE", "")
			if tt.key == "KCLW_STATE_DIR" {
				t.Setenv(tt.key, tt.value)
			} else {
				t.Setenv("KCLW_STATE_DIR", stateDir)
				t.Setenv(tt.key, tt.value)
			}
			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load accepted literal tilde %s=%q (StateDir=%q PIDFile=%q LogFile=%q)", tt.key, tt.value, cfg.StateDir, cfg.PIDFile, cfg.LogFile)
			}
		})
	}
}

func TestLoadTildePathRejectsNonAbsoluteHome(t *testing.T) {
	for _, home := range []string{"~", "relative-home"} {
		t.Run(home, func(t *testing.T) {
			for _, key := range []string{"HOME", "USERPROFILE"} {
				t.Setenv(key, home)
			}
			t.Setenv("KCLW_PID_FILE", "")
			t.Setenv("KCLW_LOG_FILE", "")
			t.Setenv("KCLW_STATE_DIR", "~/state")
			_, err := Load()
			if err == nil {
				t.Fatal("Load accepted a tilde state directory from a non-absolute home")
			}
			want := fmt.Sprintf("home directory %q is not absolute", home)
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("Load error = %q, want it to contain %q", err, want)
			}
		})
	}
}

func TestLoadUnsupportedTildePrefixFails(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(key, home)
	}
	t.Setenv("KCLW_PID_FILE", "")
	t.Setenv("KCLW_LOG_FILE", "")
	for _, value := range []string{"~user", "~user/state", `~user\state`} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("KCLW_STATE_DIR", value)
			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load accepted StateDir=%q", cfg.StateDir)
			}
		})
	}
}

func TestLoadDefaultLiteralTildeHomeFails(t *testing.T) {
	for _, key := range []string{"HOME", "USERPROFILE", "AppData", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "KCLW_STATE_DIR", "KCLW_PID_FILE", "KCLW_LOG_FILE"} {
		t.Setenv(key, "")
	}
	t.Setenv("HOME", "~")
	t.Setenv("USERPROFILE", "~")
	cfg, err := Load()
	if runtime.GOOS == "darwin" {
		want := filepath.Join("~/Library/Application Support", "kiro-cli-login-watchdog")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.StateDir != want {
			t.Errorf("StateDir = %q, want %q", cfg.StateDir, want)
		}
		return
	}
	if err == nil {
		t.Fatalf("Load accepted default StateDir=%q", cfg.StateDir)
	}
	if !strings.Contains(err.Error(), `unexpanded tilde path "~"`) {
		t.Fatalf("Load error = %q, want the unexpanded home", err)
	}
}

func TestLoadRelativeHomeDefaultStateDir(t *testing.T) {
	for _, key := range []string{"KCLW_STATE_DIR", "KCLW_PID_FILE", "KCLW_LOG_FILE", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(key, "")
	}
	const home = "relative-home"
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".local", "state", "kiro-cli-login-watchdog")
	if runtime.GOOS == "darwin" {
		want = filepath.Join(home+"/Library/Application Support", "kiro-cli-login-watchdog")
	}
	if cfg.StateDir != want {
		t.Errorf("StateDir = %q, want %q", cfg.StateDir, want)
	}
	if got := cfg.PIDFile; got != filepath.Join(want, "watchdog.pid") {
		t.Errorf("PIDFile = %q, want %q", got, filepath.Join(want, "watchdog.pid"))
	}
	if got := cfg.LogFile; got != filepath.Join(want, "watchdog.log") {
		t.Errorf("LogFile = %q, want %q", got, filepath.Join(want, "watchdog.log"))
	}
}

func TestLoadXDGLiteralTildeFails(t *testing.T) {
	for _, key := range []string{"HOME", "USERPROFILE", "AppData", "XDG_CONFIG_HOME", "KCLW_STATE_DIR", "KCLW_PID_FILE", "KCLW_LOG_FILE"} {
		t.Setenv(key, "")
	}
	const stateHome = "~/xdg"
	t.Setenv("XDG_STATE_HOME", stateHome)
	_, err := Load()
	if err == nil {
		t.Fatal("Load accepted an unexpanded XDG state directory")
	}
	if !strings.Contains(err.Error(), stateHome) {
		t.Fatalf("Load error = %q, want it to name %s", err, stateHome)
	}
}

func TestLoadBareTildeKeepsHomeVerbatim(t *testing.T) {
	home := "/srv/link/../user"
	if runtime.GOOS == "windows" {
		home = `C:\srv\link\..\user`
	}
	for _, key := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(key, home)
	}
	t.Setenv("KCLW_PID_FILE", "")
	t.Setenv("KCLW_LOG_FILE", "")
	t.Setenv("KCLW_STATE_DIR", "~")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StateDir != home {
		t.Errorf("StateDir = %q, want %q", cfg.StateDir, home)
	}
}

func TestLoadDotSlashTildeStateDir(t *testing.T) {
	for _, key := range []string{"KCLW_PID_FILE", "KCLW_LOG_FILE"} {
		t.Setenv(key, "")
	}
	const stateDir = "./~cache"
	t.Setenv("KCLW_STATE_DIR", stateDir)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load %s: %v", stateDir, err)
	}
	if cfg.StateDir != stateDir {
		t.Errorf("StateDir = %q, want %q", cfg.StateDir, stateDir)
	}
	if want := filepath.Join(stateDir, "watchdog.pid"); cfg.PIDFile != want {
		t.Errorf("PIDFile = %q, want %q", cfg.PIDFile, want)
	}
	if want := filepath.Join(stateDir, "watchdog.log"); cfg.LogFile != want {
		t.Errorf("LogFile = %q, want %q", cfg.LogFile, want)
	}
}

func TestLoadLiteralTildeComponent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a~b")
	for _, key := range []string{"HOME", "USERPROFILE", "KCLW_PID_FILE", "KCLW_LOG_FILE"} {
		t.Setenv(key, "")
	}
	t.Setenv("KCLW_STATE_DIR", dir)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load literal tilde component: %v", err)
	}
	if cfg.StateDir != dir {
		t.Errorf("StateDir = %q, want %q", cfg.StateDir, dir)
	}
}

func TestLoadTildePIDAndLog(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(key, home)
	}
	t.Setenv("KCLW_STATE_DIR", home)
	t.Setenv("KCLW_PID_FILE", "~/custom.pid")
	t.Setenv("KCLW_LOG_FILE", `~\custom.log`)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "custom.pid"); cfg.PIDFile != want {
		t.Errorf("PIDFile = %q, want %q", cfg.PIDFile, want)
	}
	if want := filepath.Join(home, "custom.log"); cfg.LogFile != want {
		t.Errorf("LogFile = %q, want %q", cfg.LogFile, want)
	}
}

package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// One entry per system, for your user only, never as administrator. All of them run `federia run`.
const (
	launchAgent = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>ai.federia.cli</string>
  <key>ProgramArguments</key><array><string>%s</string><string>run</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`
	systemdUnit = `[Unit]
Description=Federia: start Claude Code and Codex when a task arrives

[Service]
ExecStart="%s" run
Restart=always
RestartSec=5
KillMode=process
StandardError=append:%s

[Install]
WantedBy=default.target
`
	windowsKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
)

// autostartFile is the file that registers the service. Windows uses a registry value instead.
func autostartFile() string {
	home := filepath.Dir(folder())
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "LaunchAgents", "ai.federia.cli.plist")
	}
	return filepath.Join(home, ".config", "systemd", "user", "federia.service")
}

func linuxService(self, log string) (string, error) {
	if strings.ContainsAny(self+log, "\r\n") {
		return "", fmt.Errorf("service paths cannot contain line breaks")
	}
	// ExecStart parses quoted words. StandardError takes the path literally.
	// Both directives expand % specifiers.
	quote := strings.NewReplacer("%", "%%", `\`, `\\`, `"`, `\"`)
	return fmt.Sprintf(systemdUnit, quote.Replace(self), strings.ReplaceAll(log, "%", "%%")), nil
}

func autostartWarning(self string) string {
	standard := filepath.Join(filepath.Dir(folder()), ".local", "bin", "federia")
	if runtime.GOOS == "windows" {
		standard = filepath.Join(os.Getenv("LOCALAPPDATA"), "Federia", "federia.exe")
		if strings.EqualFold(self, standard) {
			return ""
		}
	}
	if self == standard {
		return ""
	}
	return fmt.Sprintf("The background service will use %s. Keep it there or run connect from the standard installation at %s.", self, standard)
}

func enableAutostart() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if warning := autostartWarning(self); warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}
	var unit string
	if runtime.GOOS == "linux" {
		unit, err = linuxService(self, folder("run.log"))
		if err != nil {
			return err
		}
	}
	disableAutostart()
	switch runtime.GOOS {
	case "darwin":
		if err := writeFile(autostartFile(), fmt.Sprintf(launchAgent, escape(self), escape(folder("run.log")))); err != nil {
			return err
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) { // macOS refuses while it still unloads an earlier service
			err = runBounded("launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), autostartFile())
			if err == nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		return err
	case "linux":
		if err := writeFile(autostartFile(), unit); err != nil {
			return err
		}
		return runBounded("systemctl", "--user", "enable", "--now", "federia")
	case "windows":
		// savePairing already started the listener for this session.
		return runBounded("reg", "add", windowsKey, "/v", "Federia", "/d", `"`+self+`" start`, "/f")
	}
	return fmt.Errorf("no background service on %s", runtime.GOOS)
}

func disableAutostart() error { return disableStartupEntry(runtime.GOOS, windowsEntryMissing) }

// A cancelled first connection may never have registered a startup entry.
// Confirm absence after a failed removal, within the same time budget.
func disableStartupEntry(system string, missing func() bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	switch system {
	case "darwin":
		err = exec.CommandContext(ctx, "launchctl", "bootout", fmt.Sprintf("gui/%d/ai.federia.cli", os.Getuid())).Run()
		if failedRemoval(err) {
			listing := startupOutput(ctx, "launchctl", "list")
			if strings.HasPrefix(listing, "PID\tStatus\tLabel\n") && !strings.Contains(listing, "ai.federia.cli") {
				err = nil
			}
		}
	case "linux":
		err = runBounded("systemctl", "--user", "disable", "--now", "federia")
	case "windows":
		err = exec.CommandContext(ctx, "reg", "delete", windowsKey, "/v", "Federia", "/f").Run()
		if failedRemoval(err) && missing() {
			return nil
		}
		return err
	}
	if removeErr := os.Remove(autostartFile()); removeErr != nil && !os.IsNotExist(removeErr) {
		return errors.Join(err, removeErr)
	}
	return err
}

func failedRemoval(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() > 0
}

func startupOutput(ctx context.Context, program string, args ...string) string {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.WaitDelay = time.Second
	out := capture{limit: 1 << 20}
	cmd.Stdout = &out
	if cmd.Run() != nil || len(out.data) == out.limit {
		return ""
	}
	return string(out.data)
}

func writeFile(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func escape(text string) string {
	var out strings.Builder
	_ = xml.EscapeText(&out, []byte(text))
	return out.String()
}

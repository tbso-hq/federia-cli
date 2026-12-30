package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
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

func enableAutostart() error {
	self, err := os.Executable()
	if err != nil {
		return err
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
		if err := writeFile(autostartFile(), fmt.Sprintf(systemdUnit, self, folder("run.log"))); err != nil {
			return err
		}
		return runBounded("systemctl", "--user", "enable", "--now", "federia")
	case "windows":
		// savePairing already started the listener for this session.
		return runBounded("reg", "add", windowsKey, "/v", "Federia", "/d", `"`+self+`" start`, "/f")
	}
	return fmt.Errorf("no background service on %s", runtime.GOOS)
}

func disableAutostart() error {
	var err error
	switch runtime.GOOS {
	case "darwin":
		err = runBounded("launchctl", "bootout", fmt.Sprintf("gui/%d/ai.federia.cli", os.Getuid()))
	case "linux":
		err = runBounded("systemctl", "--user", "disable", "--now", "federia")
	case "windows":
		return runBounded("reg", "delete", windowsKey, "/v", "Federia", "/f")
	}
	if removeErr := os.Remove(autostartFile()); removeErr != nil && !os.IsNotExist(removeErr) {
		return errors.Join(err, removeErr)
	}
	return err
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

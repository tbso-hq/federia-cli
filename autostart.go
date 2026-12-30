package main

import (
	"encoding/xml"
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
		for range 20 { // macOS refuses while it still unloads an earlier service
			err = exec.Command("launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), autostartFile()).Run()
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
		return exec.Command("systemctl", "--user", "enable", "--now", "federia").Run()
	case "windows":
		// savePairing already started the listener for this session.
		return exec.Command("reg", "add", windowsKey, "/v", "Federia", "/d", `"`+self+`" start`, "/f").Run()
	}
	return fmt.Errorf("no background service on %s", runtime.GOOS)
}

// disableAutostart ignores errors: there may be nothing to remove.
func disableAutostart() {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/ai.federia.cli", os.Getuid())).Run()
		_ = os.Remove(autostartFile())
	case "linux":
		_ = exec.Command("systemctl", "--user", "disable", "--now", "federia").Run()
		_ = os.Remove(autostartFile())
	case "windows":
		_ = exec.Command("reg", "delete", windowsKey, "/v", "Federia", "/f").Run()
	}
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

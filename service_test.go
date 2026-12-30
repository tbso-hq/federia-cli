package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallerUpdatesConnectedService(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX installer")
	}
	for _, system := range []string{"Linux", "Darwin"} {
		t.Run(system, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("PATH", home+":"+os.Getenv("PATH"))
			mock := func(name, script string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(home, name), []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			mock("uname", fmt.Sprintf("case $1 in -s) echo %s;; -m) echo arm64;; esac", system))
			mock("curl", `case "$PWD" in "$HOME"/.local/bin/.federia-install.*) ;; *) echo "wrong download directory"; exit 1;; esac
case " $* " in *" --proto =https --proto-redir =https "*) ;; *) echo "require HTTPS"; exit 1;; esac
for url; do :; done
case "$url" in
  */SHA256SUMS) printf '%s  %s\n' "${HASH:-11507a0e2f5e69d5dfa40a62a1bd7b6ee57e6bcd85c67c9b8431b36fff21c437}" "$(cat target)" > SHA256SUMS ;;
  *) echo "${url##*/}" > target; printf new > "${url##*/}" ;;
esac`)
			for _, cmd := range []string{"systemctl", "launchctl"} {
				mock(cmd, `test "$(cat "$HOME/.local/bin/federia")" = new
echo "$*" >> "$HOME/calls"`)
			}
			run := func() string {
				t.Helper()
				out, err := exec.Command("sh", "install.sh").CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				return string(out)
			}
			if !strings.Contains(run(), "federia connect") {
				t.Fatal("missing first connection instructions")
			}
			if _, err := os.Stat(filepath.Join(home, "calls")); !os.IsNotExist(err) {
				t.Fatal("fresh install touched service")
			}
			if err := writeFile(folder("config.json"), "{}"); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(home, ".local", "bin", "federia")
			if err := os.WriteFile(bin, []byte("old"), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HASH", strings.Repeat("0", 64))
			if err := exec.Command("sh", "install.sh").Run(); err == nil {
				t.Fatal("accepted bad checksum")
			}
			if old, _ := os.ReadFile(bin); string(old) != "old" {
				t.Fatal("replaced installed program on failure")
			}
			t.Setenv("HASH", "")
			if out := run(); strings.Contains(out, "federia connect") {
				t.Fatal(out)
			}
			calls, _ := os.ReadFile(filepath.Join(home, "calls"))
			want := "--user try-restart federia"
			if system == "Darwin" {
				want = fmt.Sprintf("kickstart -k gui/%d/ai.federia.cli", os.Getuid())
			}
			if !strings.Contains(string(calls), want) {
				t.Fatalf("expected %q, got %q", want, calls)
			}
			if dirs, _ := filepath.Glob(filepath.Join(filepath.Dir(bin), ".federia-install.*")); len(dirs) > 0 {
				t.Fatal(dirs)
			}
		})
	}
}

func TestWindowsUpdateInstructions(t *testing.T) {
	script, err := os.ReadFile("install.ps1")
	if err != nil || !strings.Contains(string(script), "sign out and back in") {
		t.Fatal("missing Windows restart instructions")
	}
}

func TestUserApplications(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	name := "TestApp"
	if macApp(name) != "" {
		t.Fatal("missing app reported installed")
	}
	app := filepath.Join(home, "Applications", name+".app")
	if err := os.MkdirAll(app, 0700); err != nil {
		t.Fatal(err)
	}
	if got := macApp(name); got != app {
		t.Errorf("want %q got %q", app, got)
	}
}

func TestSystemdPaths(t *testing.T) {
	text, err := linuxService(`/home/joe %h/"quoted"\name/federia`, `/home/joe %h/.federia/run.log`)
	if err != nil || !strings.Contains(text, `ExecStart="/home/joe %%h/\"quoted\"\\name/federia" run`) || !strings.Contains(text, `StandardError=append:/home/joe %%h/.federia/run.log`) {
		t.Fatalf("%v: %s", err, text)
	}
	if _, err := linuxService("/home/name\nwith newline/federia", "/home/name/log"); err == nil {
		t.Error("accepted newline in unit")
	}
}

func TestAutostartLocationWarning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", home)
	expected := filepath.Join(home, ".local", "bin", "federia")
	if runtime.GOOS == "windows" {
		expected = filepath.Join(home, "Federia", "federia.exe")
	}
	if warning := autostartWarning(expected); warning != "" {
		t.Error(warning)
	}
	other := filepath.Join(home, "Downloads", "federia")
	if warning := autostartWarning(other); !strings.Contains(warning, other) || !strings.Contains(warning, expected) {
		t.Error("missing registered and standard paths", warning)
	}
}

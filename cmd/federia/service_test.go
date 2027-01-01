package main

import (
	"crypto/sha256"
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
	template, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"Linux-arm64", "Linux-amd64", "Darwin-arm64", "Darwin-amd64"} {
		system, arch, _ := strings.Cut(target, "-")
		t.Run(target, func(t *testing.T) {
			home := t.TempDir()
			installer := filepath.Join(home, "install.sh")
			sums := fmt.Sprintf("%x  federia-%s\n", sha256.Sum256([]byte("new")), strings.ToLower(target))
			pin := fmt.Sprintf("%x", sha256.Sum256([]byte(sums)))
			if err := os.WriteFile(installer, []byte(strings.ReplaceAll(string(template), "SUMS_SHA256", pin)), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("PATH", home+":"+os.Getenv("PATH"))
			mock := func(name, script string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(home, name), []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			mock("uname", fmt.Sprintf("case $1 in -s) echo %s;; -m) echo %s;; esac", system, arch))
			mock("curl", `case "$PWD" in "$HOME"/.local/bin/.federia-install.*) ;; *) echo "wrong download directory"; exit 1;; esac
case " $* " in *" --proto =https --proto-redir =https "*) ;; *) echo "require HTTPS"; exit 1;; esac
for url; do :; done
case "$url" in
  */SHA256SUMS) printf '%s  %s\n' "${HASH:-11507a0e2f5e69d5dfa40a62a1bd7b6ee57e6bcd85c67c9b8431b36fff21c437}" "$(cat target)" > SHA256SUMS ;;
  *) echo "${url##*/}" > target; printf %s "${BINARY:-new}" > "${url##*/}" ;;
esac`)
			for _, cmd := range []string{"systemctl", "launchctl"} {
				mock(cmd, `test "$(cat "$HOME/.local/bin/federia")" = new
echo "$*" >> "$HOME/calls"`)
			}
			run := func() string {
				t.Helper()
				out, err := exec.Command("sh", installer).CombinedOutput()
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
			if err := exec.Command("sh", installer).Run(); err == nil {
				t.Fatal("accepted bad checksum")
			}
			if old, _ := os.ReadFile(bin); string(old) != "old" {
				t.Fatal("replaced installed program on failure")
			}
			t.Setenv("BINARY", "other")
			for _, hash := range []string{"", fmt.Sprintf("%x", sha256.Sum256([]byte("other")))} {
				t.Setenv("HASH", hash)
				if err := exec.Command("sh", installer).Run(); err == nil {
					t.Fatal("accepted a different download")
				}
				if old, _ := os.ReadFile(bin); string(old) != "old" {
					t.Fatal("replaced installed program on failure")
				}
				if _, err := os.Stat(filepath.Join(home, "calls")); !os.IsNotExist(err) {
					t.Fatal("restarted service on failure")
				}
			}
			t.Setenv("BINARY", "")
			t.Setenv("HASH", "")
			if out := run(); strings.Contains(out, "federia connect") || !strings.Contains(out, "setup-claude") {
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

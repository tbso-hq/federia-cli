package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Hold a real executable open for the duration of a Windows update.
func TestRunningInstall(t *testing.T) {
	if os.Getenv("TEST_RUNNING_INSTALL") == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
}

func TestWindowsUpdate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("USERPROFILE", home)
	if err := writeFile(folder("config.json"), "{}"); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(home, "Federia", "federia.exe")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Dir(program), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, old, 0700); err != nil {
		t.Fatal(err)
	}
	running := exec.CommandContext(t.Context(), program, "-test.run=^TestRunningInstall$")
	running.Env = append(os.Environ(), "TEST_RUNNING_INSTALL=1")
	in, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = in.Close()
		if err := running.Wait(); err != nil {
			t.Errorf("old process: %v", err)
		}
	}()
	const update = "next version"
	var valid, altered atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SHA256SUMS" {
			hash := sha256.Sum256([]byte("invalid"))
			if altered.Load() {
				hash = sha256.Sum256([]byte("other"))
			} else if valid.Load() {
				hash = sha256.Sum256([]byte(update))
			}
			for _, arch := range []string{"amd64", "arm64"} {
				fmt.Fprintf(w, "%x  federia-windows-%s.exe\n", hash, arch)
			}
			return
		}
		if altered.Load() {
			fmt.Fprint(w, "other")
			return
		}
		fmt.Fprint(w, update)
	}))
	defer server.Close()
	data, err := os.ReadFile("../../install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, "install.ps1")
	local := strings.Replace(string(data), "https://github.com/tbso-hq/federia-cli/releases/download/$version", server.URL, 1)
	hash := sha256.Sum256([]byte(update))
	sums := fmt.Sprintf("%x  federia-windows-amd64.exe\n%x  federia-windows-arm64.exe\n", hash, hash)
	local = strings.ReplaceAll(local, "SUMS_SHA256", fmt.Sprintf("%x", sha256.Sum256([]byte(sums))))
	if err := writeFile(script, local); err != nil {
		t.Fatal(err)
	}
	run := func() (string, error) {
		out, err := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script).CombinedOutput()
		return string(out), err
	}
	if out, err := run(); err == nil || !strings.Contains(out, "SHA-256") {
		t.Fatalf("checksum failure: %v %s", err, out)
	}
	if data, err := os.ReadFile(program); err != nil || sha256.Sum256(data) != sha256.Sum256(old) {
		t.Fatal("failed download replaced the installed program")
	}
	altered.Store(true)
	if out, err := run(); err == nil || !strings.Contains(out, "SHA-256") {
		t.Fatalf("accepted replacement manifest: %v %s", err, out)
	}
	if data, err := os.ReadFile(program); err != nil || sha256.Sum256(data) != sha256.Sum256(old) {
		t.Fatal("replaced the installed program before validating the manifest")
	}
	altered.Store(false)
	valid.Store(true)
	if out, err := run(); err != nil || !strings.Contains(out, "sign out and back in") || !strings.Contains(out, "setup-claude") {
		t.Fatalf("update: %v %s", err, out)
	}
	if data, err := os.ReadFile(program); err != nil || string(data) != update {
		t.Fatal("new version missing")
	}
	if data, err := os.ReadFile(program + ".old"); err != nil || sha256.Sum256(data) != sha256.Sum256(old) {
		t.Fatal("running program was not retained")
	}
}

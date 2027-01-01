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

func TestBuildScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exercise POSIX script on Linux and macOS")
	}
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"build.sh", ".gitignore", "install.sh", "install.ps1", "go.mod"} {
		data, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatal(err)
		}
		write(name, string(data))
	}
	if err := os.MkdirAll(filepath.Join(dir, "cmd", "federia"), 0700); err != nil {
		t.Fatal(err)
	}
	write("cmd/federia/main.go", "package main\nfunc main() {}\n")
	run := func(args ...string) (string, error) {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, args := range [][]string{{"git", "init"}, {"git", "add", "."}, {"git", "-c", "user.name=Builder", "-c", "user.email=builder@example.org", "commit", "-m", "fixture"}} {
		if out, err := run(args...); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "dist"), 0700); err != nil {
		t.Fatal(err)
	}
	write("dist/keep", "keep")
	reject := func(version, reason string) {
		t.Helper()
		out, err := run("sh", "build.sh", version)
		if err == nil || !strings.Contains(out, reason) {
			t.Fatalf("%q: want %q, got %v %s", version, reason, err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "dist/keep")); err != nil {
			t.Fatal(err)
		}
	}
	for _, version := range []string{"1.2.3", "v1.2", "v1.2.3-rc1", "v1.2.3'", "v1.2.3&", "v1.2.3\nv2.3.4", "v1.2.3\n", "v01.2.3", "v1.02.3", "v1.2.03", "v00.1.2", ""} {
		reject(version, "invalid version")
	}
	write("untracked", "dirty")
	reject("v1.2.3", "clean working tree")
	if err := os.Remove(filepath.Join(dir, "untracked")); err != nil {
		t.Fatal(err)
	}
	reject("v1.2.3", "tag")
	if out, err := run("git", "tag", "v1.2.3"); err != nil {
		t.Fatalf("tag: %v %s", err, out)
	}
	reject("v0.1.7", "tag")
	for _, version := range []string{"v1.2.3", "--snapshot"} {
		if out, err := run("sh", "build.sh", version); err != nil {
			t.Fatalf("%q: %v %s", version, err, out)
		}
		if version == "--snapshot" {
			version = "unreleased"
		}
		sums, err := os.ReadFile(filepath.Join(dir, "dist", "SHA256SUMS"))
		if err != nil {
			t.Fatal(err)
		}
		pin := fmt.Sprintf("%x", sha256.Sum256(sums))
		for _, name := range []string{"install.sh", "install.ps1"} {
			data, err := os.ReadFile(filepath.Join(dir, "dist", name))
			if err != nil || !strings.Contains(string(data), version) || !strings.Contains(string(data), pin) {
				t.Fatalf("%s: missing %s (%v)", name, version, err)
			}
		}
	}
}

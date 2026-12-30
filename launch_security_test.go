package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTaskFolders(t *testing.T) {
	tempHome(t)
	home := filepath.Dir(folder())
	t.Setenv("RECORD_WORK_DIR", filepath.Join(home, ".claude"))
	bin, server := fakeAgents(t, "claude", "codex"), newServer(t)
	server.deliveries = 4
	fakeApp(t, fmt.Sprintf(prompt, testTask))
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", ".claude/settings.json", "notes"} {
		if err := writeFile(filepath.Join(home, "Federia", name), "keep"); err != nil {
			t.Fatal(err)
		}
	}
	for _, client := range []string{"claude", "claude", "codex", "codex"} {
		if err := (agent{client, "secret"}).poll(server.URL); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(bin, "dirs"))
	if err != nil {
		t.Fatal(err)
	}
	dirs := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(dirs) != 8 || dirs[2] != dirs[3] || dirs[3] != dirs[4] || dirs[5] != dirs[6] || dirs[6] != dirs[7] {
		t.Fatalf("launch folders: %q", dirs)
	}
	seen := map[string]bool{}
	for _, dir := range []string{dirs[0], dirs[1], dirs[2], dirs[5]} {
		parent, err := os.Stat(folder("tasks"))
		if err != nil {
			t.Fatal(err)
		}
		actual, err := os.Stat(filepath.Dir(dir))
		if err != nil || seen[dir] || !os.SameFile(parent, actual) {
			t.Fatalf("unexpected folder %s", dir)
		}
		seen[dir] = true
		info, err := os.Stat(dir)
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0700 {
			t.Fatalf("private folder: %v %v", info, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "notes")); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range dirs[:2] {
		if _, err := os.Stat(dir + ".pid"); err != nil {
			t.Fatalf("missing background session: %v", err)
		}
	}
	if err := forget(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(folder("tasks")); !os.IsNotExist(err) {
		t.Fatalf("tasks: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(home, "Federia", "notes")); string(data) != "keep" {
		t.Fatal("legacy files changed")
	}
}

func recordWorkingFolder(folder, name string) {
	if os.Getenv("RECORD_WORK_DIR") != "" && (os.Args[1] == "--bg" || name == "codex" && os.Args[1] != "login") {
		dir, _ := os.Getwd()
		f, _ := os.OpenFile(filepath.Join(folder, "dirs"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		fmt.Fprintln(f, dir)
		f.Close()
		if os.Args[1] == "--bg" || os.Args[1] == "exec" {
			if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
				os.Exit(2)
			}
			if err := os.WriteFile("notes", []byte("draft"), 0600); err != nil {
				os.Exit(3)
			}
		}
		if os.Args[1] == "--bg" {
			data, _ := json.Marshal(map[string]any{"cwd": dir, "pid": os.Getpid(), "name": os.Args[slices.Index(os.Args, "--name")+1], "startedAt": time.Now().UnixMilli(), "bridgeSessionId": "session_Test"})
			_ = writeFile(filepath.Join(os.Getenv("RECORD_WORK_DIR"), "sessions", "test.json"), string(data))
		}
	}
}

func TestCleanupNeedsACompleteSessionRecord(t *testing.T) {
	tempHome(t)
	dir, err := newTaskFolder()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+".pid", []byte("2147483647"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanTaskFolders()
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("removed folder with partial session record")
	}
	if err := os.Remove(dir + ".pid"); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other")
	if err := writeFile(other, "2147483647\n"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, dir+".pid"); err != nil {
		t.Skip(err)
	}
	cleanTaskFolders()
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("removed folder using linked session record")
	}
}

func TestSessionFolderAliases(t *testing.T) {
	tempHome(t)
	home := filepath.Dir(folder())
	alias := filepath.Join(t.TempDir(), "home")
	if runtime.GOOS == "windows" {
		alias = strings.ToUpper(home)
	} else {
		second := filepath.Join(t.TempDir(), "second")
		if err := os.Symlink(home, second); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(second, alias); err != nil {
			t.Fatal(err)
		}
		home = second
	}
	t.Setenv("HOME", alias)
	t.Setenv("USERPROFILE", alias)
	dir, err := newTaskFolder()
	if err != nil {
		t.Fatal(err)
	}
	actual := filepath.Join(home, ".federia", "tasks", filepath.Base(dir))
	data, _ := json.Marshal(map[string]any{"cwd": actual, "pid": os.Getpid(), "name": "Project", "startedAt": time.Now().UnixMilli(), "bridgeSessionId": "session_Test"})
	if err := writeFile(filepath.Join(home, ".claude", "sessions", "current.json"), string(data)); err != nil {
		t.Fatal(err)
	}
	fakeApp(t, "")
	if err := showClaude(dir, "Project", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir + ".pid"); err != nil {
		t.Fatal(err)
	}
}

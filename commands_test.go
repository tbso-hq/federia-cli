package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A help request must never touch a real service, client or home directory,
// even if a regression dispatches disconnect.
func TestCommandArguments(t *testing.T) {
	program := filepath.Join(t.TempDir(), "federia")
	if out, err := exec.Command("go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	for _, tc := range []struct {
		args string
		ok   bool
		want string
	}{
		{"--help", true, "connect"},
		{"--version", true, "federia "},
		{"disconnect --help", true, "all connected agents"},
		{"disconnect -h", true, "task files"},
		{"connect --help", true, "claude"},
		{"run -h", true, "terminal"},
		{"disconnect --dry-run", false, "disconnect"},
		{"disconnect codex", false, "disconnect"},
		{"disconnect --help extra", false, "disconnect"},
		{"run extra", false, "run"},
		{"connect claude codex", false, "connect"},
		{"connect claude https://example.invalid extra", false, "connect"},
		{"typo", false, "help"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			log := cleanupPrograms(t)
			server := newServer(t)
			if err := saveConfigAtomic(config{Server: server.URL, Agents: []agent{{"claude", "test"}}}); err != nil {
				t.Fatal(err)
			}
			draft := folder("tasks", "task-1234", "draft")
			if err := writeFile(draft, "keep"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, program, strings.Fields(tc.args)...).CombinedOutput()
			if ctx.Err() != nil || (err == nil) != tc.ok || !strings.Contains(string(out), tc.want) {
				t.Errorf("%v: %s", err, out)
			}
			if tc.args == "--version" && len(strings.Fields(string(out))) != 2 {
				t.Errorf("unexpected version output: %s", out)
			}
			if calls := server.all(); calls != "" {
				t.Errorf("contacted server: %s", calls)
			}
			if data, err := os.ReadFile(draft); err != nil || string(data) != "keep" {
				t.Error("draft changed")
			}
			if _, err := os.Stat(folder("config.json")); err != nil {
				t.Error(err)
			}
			if calls, _ := os.ReadFile(log); len(calls) > 0 {
				t.Errorf("ran commands: %s", calls)
			}
			if _, err := os.Stat(folder() + ".lock"); !os.IsNotExist(err) {
				t.Error("wrote settings lock")
			}
		})
	}
}

func TestConnectAfterSetupFailure(t *testing.T) {
	for _, step := range []string{"welcome", "second client"} {
		t.Run(step, func(t *testing.T) {
			log := cleanupPrograms(t)
			server := newServer(t)
			script := `#!/bin/sh
case "$FAIL_AT:$*" in
 "welcome:--bg"*|"second client:"*"mcp add "*) exit 1 ;;
esac
exit 0
`
			name := "claude"
			if step == "second client" {
				name = "codex"
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(log), name), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FAIL_AT", step)
			err := connect("", server.URL)
			settings, _ := load()
			if step == "welcome" {
				if err != nil {
					t.Fatalf("welcome prevented startup: %v", err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "disconnect") || len(settings.Agents) != 1 || settings.Agents[0].Client != "claude" || len(settings.PendingSetup) != 1 {
					t.Fatalf("expected partial setup and recovery instructions: %v %+v", err, settings)
				}
				t.Setenv("FAIL_AT", "")
				if err := connect("", server.URL); err != nil {
					t.Fatal(err)
				}
			}
			settings, _ = load()
			if len(settings.Agents) != 2 || len(settings.PendingSetup) != 0 {
				t.Fatalf("setup incomplete: %+v", settings)
			}
			if _, err := os.Stat(autostartFile()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

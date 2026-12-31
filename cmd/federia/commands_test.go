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
		{"setup-claude --help", true, "setup-claude"},
		{"setup-claude extra", false, "setup-claude"},
		{"setup-claude", false, "interactive terminal"},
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

func TestClaudeWorkspaceSetup(t *testing.T) {
	log := cleanupPrograms(t)
	previous := interactiveTerminal
	t.Cleanup(func() { interactiveTerminal = previous })
	interactiveTerminal = func() bool { return true }
	helper := filepath.Join(filepath.Dir(log), "claude")
	script := `#!/bin/sh
echo "$PWD $*" >> "$ORDER"
`
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveConfigAtomic(config{Server: "https://example.org", Agents: []agent{{"claude", "keep"}}}); err != nil {
		t.Fatal(err)
	}
	_, before := load()
	if err := dispatch([]string{"setup-claude"}); err != nil {
		t.Fatal(err)
	}
	_, after := load()
	calls, _ := os.ReadFile(log)
	root, err := filepath.EvalSymlinks(folder("tasks"))
	if err != nil || string(calls) != root+" --setting-sources user\n" || string(before) != string(after) {
		t.Fatalf("unexpected setup or changed connection: %q, %v", calls, err)
	}
	if err := os.Mkdir(folder(".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := dispatch([]string{"setup-claude"}); err == nil || !strings.Contains(err.Error(), "Git") {
		t.Fatalf("expected a refusal to trust an enclosing repository, got %v", err)
	}
	if further, _ := os.ReadFile(log); string(calls) != string(further) {
		t.Fatal("started Claude in an enclosing repository")
	}
}

func TestClaudeTrustRecovery(t *testing.T) {
	order := cleanupPrograms(t)
	script := `#!/bin/sh
if [ "$1" = --bg ]; then
  echo "Workspace not trusted. Run claude in $PWD" >&2
  if [ "$STALL" = yes ]; then exec /bin/sleep 10; fi
  exit 1
fi
`
	if err := os.WriteFile(filepath.Join(filepath.Dir(order), "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	err := start(t.Context(), "claude", "Federia", "hello")
	if err == nil || !strings.Contains(err.Error(), "federia setup-claude") || strings.Contains(err.Error(), "task-") || reason("claude", err) != "open_failed" {
		t.Fatalf("expected parent workspace recovery, got %v", err)
	}
	t.Setenv("STALL", "yes")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = output(ctx, t.TempDir(), "claude", "--bg")
	if err == nil || !strings.Contains(err.Error(), "setup-claude") || reason("claude", err) != "timed_out" {
		t.Fatalf("expected recovery advice and timeout, got %v", err)
	}
}

func TestConnectReviewsClaudeParentBeforeWelcome(t *testing.T) {
	order := cleanupPrograms(t)
	previous := interactiveTerminal
	t.Cleanup(func() { interactiveTerminal = previous })
	interactiveTerminal = func() bool { return true }
	script := `#!/bin/sh
case "$1" in
  --setting-sources) echo "review $(pwd -P)" >> "$ORDER"; exit "$REVIEW" ;;
  --bg) echo "welcome $(pwd -P)" >> "$ORDER"; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(filepath.Dir(order), "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	server := newServer(t)
	t.Setenv("REVIEW", "0")
	if err := connect("claude", server.URL); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(folder("tasks"))
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(order)
	if !strings.Contains(string(calls), "review "+root+"\nwelcome "+filepath.Join(root, "task-")) {
		t.Fatalf("unexpected setup order or scope: %s", calls)
	}
	t.Setenv("REVIEW", "1")
	if err := connect("claude", server.URL); err != nil {
		t.Fatal(err)
	}
	calls, _ = os.ReadFile(order)
	if strings.Count(string(calls), "review ") != 2 || strings.Count(string(calls), "welcome ") != 1 {
		t.Fatalf("started welcome after cancellation: %s", calls)
	}
}

func TestClaudeSetupRejectsNullDevice(t *testing.T) {
	tempHome(t)
	bin := fakeAgents(t, "claude")
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	stdin, stdout := os.Stdin, os.Stdout
	defer func() { os.Stdin, os.Stdout = stdin, stdout }()
	os.Stdin, os.Stdout = null, null
	if err := dispatch([]string{"setup-claude"}); err == nil || !strings.Contains(err.Error(), "interactive terminal") || started(bin) != "" {
		t.Fatalf("expected an interactive terminal requirement, got %v, %q", err, started(bin))
	}
}

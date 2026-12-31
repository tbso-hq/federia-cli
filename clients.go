package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// engines lists where each agent's program can be, in order: your PATH, or the Mac app that ships it.
// Codex comes first from the ChatGPT app, because its conversations run there.
var engines = map[string][]string{
	"claude": {"claude", filepath.Join(filepath.Dir(folder()), "Library/Application Support/Claude/claude-code-fixed/*/claude.app/Contents/MacOS/claude")},
	"codex":  codexEngines(),
}

func codexEngines() []string {
	var paths []string
	if runtime.GOOS == "darwin" {
		for _, app := range macAppPaths("ChatGPT") {
			paths = append(paths, filepath.Join(app, "Contents", "Resources", "codex-cli", "bin", "codex"))
		}
	}
	return append(paths, "codex")
}

// engine finds the program again each time, because an app update moves it. It is empty when there is none.
func engine(client string) string {
	for _, place := range engines[client] {
		if client == "claude" && filepath.IsAbs(place) {
			if found, _ := filepath.Glob(place); len(found) > 0 {
				return found[0]
			}
		}
		if path, err := exec.LookPath(place); err == nil {
			return path
		}
	}
	return ""
}

// apps names the app that shows each agent's conversations, and where you get what is missing.
var apps = map[string]struct{ name, agent, link, command string }{
	"claude": {"Claude", "Claude Code", "https://code.claude.com/docs/en/desktop-quickstart", "https://code.claude.com/docs/en/setup"},
	"codex":  {"ChatGPT", "Codex", "https://learn.chatgpt.com/docs/app", "https://learn.chatgpt.com/docs/codex/cli"},
}

// missing says what to install before this agent can be connected. You install it yourself.
func missing(client string) string {
	app := apps[client]
	if !hasApp(client, app.name) {
		return "the " + app.name + " app: " + app.link
	}
	if engine(client) == "" {
		return "the " + client + " command: " + app.command
	}
	return ""
}

func macAppPaths(name string) []string {
	return []string{filepath.Join("/Applications", name+".app"), filepath.Join(filepath.Dir(folder()), "Applications", name+".app")}
}

func macApp(name string) string {
	for _, path := range macAppPaths(name) {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return path
		}
	}
	return ""
}

// hasApp looks for the app, or for the program that opens its claude:// or codex:// links.
var hasApp = func(client, name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		return macApp(name) != ""
	case "windows":
		command = exec.CommandContext(ctx, "reg", "query", `HKCR\`+client)
	default:
		command = exec.CommandContext(ctx, "xdg-mime", "query", "default", "x-scheme-handler/"+client)
	}
	command.WaitDelay = time.Second
	found, err := command.Output()
	return err == nil && len(bytes.TrimSpace(found)) > 0
}

// signedIn asks the agent itself. Without an answer, it lets the agent start.
func signedIn(client string) bool {
	status := map[string][]string{"claude": {"auth", "status"}, "codex": {"login", "status"}}[client]
	limit, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(limit, engine(client), status...).Run() == nil || limit.Err() != nil
}

// Non-interactive helpers must not hold up the next cleanup step.
func runBounded(program string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, program, args...).Run()
}

func removeServer(client, path string) error {
	args := []string{"mcp", "remove", "federia"}
	if client == "claude" {
		args = append(args, "--scope", "user")
	}
	return runBounded(path, args...)
}

func interactive(client string, args ...string) error {
	return interactiveIn(folder(), client, args...)
}

func interactiveIn(dir, client string, args ...string) error {
	command := exec.Command(engine(client), args...)
	command.Dir = dir
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}

var interactiveTerminal = func() bool {
	for _, file := range []*os.File{os.Stdin, os.Stdout} {
		info, err := file.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

// Only Claude's own interactive prompt can grant workspace trust.
func setupClaude() error {
	if !interactiveTerminal() {
		return fmt.Errorf("run federia setup-claude in an interactive terminal")
	}
	if engine("claude") == "" {
		return fmt.Errorf("install Claude Code first: %s", apps["claude"].command)
	}
	if err := privateFolder(); err != nil {
		return err
	}
	if err := ensureTaskRoot(); err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(folder("tasks"))
	if err != nil {
		return err
	}
	// Inside a Git checkout Claude can grant trust to the entire repository.
	for dir := root; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return fmt.Errorf("keep %s outside Git repositories before reviewing workspace trust", root)
		} else if !os.IsNotExist(err) {
			return err
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	fmt.Printf("Claude Code will open in %s. Review the folder and approve only if you trust it and its task subfolders. Type /exit to return.\n", root)
	return interactiveIn(root, "claude", "--setting-sources", "user")
}

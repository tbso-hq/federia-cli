// Federia CLI: connects Claude Code and Codex to Federia, and starts them when a task arrives.
//
// main.go       the commands: connect, run, disconnect
// run.go        the loop that waits for tasks and starts an agent
// autostart.go  starts `federia run` when you log in
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"time"
)

const (
	defaultServer = "https://federia.ai"
	help          = `federia %s

  federia connect [server]  Connect Claude Code and Codex to Federia, and start them when a task arrives
  federia run               Wait for tasks in this terminal (connect already does it in the background)
  federia disconnect        Undo everything connect did on this computer
`
)

// config is ~/.federia/config.json, readable by you only. It is the only state the CLI keeps.
type config struct {
	Server string  `json:"server"`
	Path   string  `json:"path"` // your PATH, so that the background service finds claude and codex
	Agents []agent `json:"agents"`
}

type agent struct {
	Client string `json:"client"` // "claude" or "codex"
	Token  string `json:"token"`  // lists and reports wakes for this agent, and nothing else
}

func main() {
	args := append(os.Args[1:], "", "")
	var err error
	switch args[0] {
	case "connect":
		err = connect(args[1])
	case "run":
		err = run()
	case "start": // Windows only, see autostart.go
		err = startHidden()
	case "disconnect":
		err = disconnect()
	default:
		fmt.Printf(help, version())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "federia:", err)
		os.Exit(1)
	}
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version // the git tag, recorded by the Go compiler
	}
	return "unknown"
}

// folder is ~/.federia.
func folder(name ...string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	return filepath.Join(append([]string{home, ".federia"}, name...)...)
}

// workFolder is ~/Federia, where woken agents work. disconnect keeps what they wrote there.
func workFolder() string { return filepath.Join(filepath.Dir(folder()), "Federia") }

// engines lists where each agent's program can be, in order: your PATH, or the Mac app that ships it.
// Codex comes first from the ChatGPT app, because its conversations run there.
var engines = map[string][]string{
	"claude": {"claude", filepath.Join(filepath.Dir(folder()), "Library/Application Support/Claude/claude-code-fixed/*/claude.app/Contents/MacOS/claude")},
	"codex":  {"/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex", "codex"},
}

// engine finds the program again each time, because an app update moves it. It is empty when there is none.
func engine(client string) string {
	for _, place := range engines[client] {
		if found, _ := filepath.Glob(place); filepath.IsAbs(place) && len(found) > 0 {
			return found[0]
		}
		if path, err := exec.LookPath(place); err == nil {
			return path
		}
	}
	return ""
}

func connect(server string) error {
	if err := pair(server); err != nil {
		return err
	}
	if engine("claude") != "" {
		// While you are here: Claude Code asks you to trust ~/Federia, and you see where tasks will show up.
		if err := interactive("claude", claudeArguments("Federia", "Tell your user in one sentence that Federia is connected, and stop.")...); err != nil {
			return fmt.Errorf("Claude Code did not start a conversation (%w), run the command again", err)
		}
	}
	if err := enableAutostart(); err != nil {
		fmt.Printf("Connected. The background service did not start (%v): keep `federia run` open instead.\n", err)
		return nil
	}
	fmt.Println("Connected. Tasks now start your agents, also after a restart. Undo with: federia disconnect")
	return nil
}

// pair approves this computer in the browser, connects each agent and saves the config.
func pair(server string) error {
	if server == "" {
		server = defaultServer
	}
	origin, err := url.Parse(server)
	if err != nil || origin.Host == "" || (origin.Scheme != "https" && origin.Hostname() != "127.0.0.1") {
		return errors.New("the server must be an https:// address")
	}
	server = origin.Scheme + "://" + origin.Host

	clients := []string{}
	for _, client := range []string{"claude", "codex"} {
		if engine(client) != "" {
			clients = append(clients, client)
		}
	}
	if len(clients) == 0 {
		return errors.New("install Claude Code (https://code.claude.com) or Codex (https://developers.openai.com/codex) first")
	}

	// You approve this computer in the browser, where you are signed in to Federia.
	host, _ := os.Hostname()
	machine, _, _ := strings.Cut(host, ".")
	var request struct{ Code, Secret string }
	if err := call(server, "", "POST", "mac-requests", map[string]any{"providers": clients, "machine": machine}, &request); err != nil {
		return err
	}
	if !regexp.MustCompile(`^[A-Z0-9]{3}-[A-Z0-9]{3}$`).MatchString(request.Code) {
		return errors.New("unexpected answer from the server")
	}
	fmt.Printf("Open this page to approve this computer:\n\n  %s/app/agents/mac#%s\n\n", server, request.Code)
	var answer struct {
		Status string
		Agents []struct {
			Provider, Token string
			Address         string `json:"mcp_url"`
		}
	}
	for answer.Status = "pending"; answer.Status == "pending"; {
		time.Sleep(pollPause)
		if err := call(server, "", "POST", "mac-requests/poll", map[string]any{"secret": request.Secret}, &answer); err != nil {
			return err
		}
	}
	if answer.Status != "connected" {
		return fmt.Errorf("the request was %q, nothing was connected", answer.Status)
	}

	// Claude Code and Codex add Federia and sign in with their own commands.
	if err := os.MkdirAll(workFolder(), 0o700); err != nil {
		return err
	}
	settings := config{Server: server, Path: os.Getenv("PATH")}
	address := regexp.MustCompile(`^` + regexp.QuoteMeta(server) + `/mcp/machine/[A-Za-z0-9_-]+$`)
	for _, a := range answer.Agents {
		if !address.MatchString(a.Address) {
			return errors.New("unexpected address from the server")
		}
		switch a.Provider {
		case "claude":
			if exec.Command(engine("claude"), "auth", "status").Run() != nil {
				_ = interactive("claude", "auth", "login")
			}
			removeServer("claude") // from an earlier connect
			err = interactive("claude", "mcp", "add", "--scope", "user", "--transport", "http", "federia", a.Address)
			if err == nil {
				err = interactive("claude", "mcp", "login", "federia")
			}
		case "codex":
			if exec.Command(engine("codex"), "login", "status").Run() != nil {
				_ = interactive("codex", "login")
			}
			removeServer("codex")
			// Also signs in. The ChatGPT app reads its sign-ins from this storage.
			err = interactive("codex", "-c", "features.secret_auth_storage=true", "mcp", "add", "federia", "--url", a.Address)
		default:
			continue
		}
		if err != nil {
			return fmt.Errorf("%s did not connect to Federia (%w), run the command again", a.Provider, err)
		}
		settings.Agents = append(settings.Agents, agent{a.Provider, a.Token})
	}

	if err := os.MkdirAll(folder(), 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(settings, "", "  ")
	return os.WriteFile(folder("config.json"), data, 0o600)
}

func disconnect() error {
	disableAutostart()
	removeServer("claude")
	removeServer("codex")
	_ = os.Remove(workFolder()) // only if it is empty
	if err := forget(); err != nil {
		return err
	}
	fmt.Println("Disconnected. To also remove these agents from your account, open Agents in Federia.")
	return nil
}

// removeServer ignores errors: the agent may be missing, or already disconnected.
func removeServer(client string) {
	args := []string{"mcp", "remove", "federia"}
	if client == "claude" {
		args = append(args, "--scope", "user")
	}
	_ = exec.Command(engine(client), args...).Run()
}

// forget deletes ~/.federia. A running `federia run` ends once config.json is gone.
func forget() (err error) {
	for range 20 { // Windows refuses while that process still has a file open
		if err = os.RemoveAll(folder()); err == nil {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return err
}

func interactive(client string, args ...string) error {
	command := exec.Command(engine(client), args...)
	command.Dir = workFolder()
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}

var client = &http.Client{
	Timeout: 30 * time.Second,
	// Never carry a token to another address.
	CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("unexpected redirect") },
}

// call is the only function that talks to the network, and it only talks to the server you chose.
func call(server, token, method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, server+"/v1/bridge/"+path, body)
	if err != nil {
		return err
	}
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("User-Agent", "federia-cli/"+version())
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return fmt.Errorf("the server answered %d", response.StatusCode)
	}
	if output == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(output)
}

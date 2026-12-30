// Federia CLI: connects Claude Code and Codex to Federia, and starts them when a task arrives.
//
// main.go       the commands: connect, run, disconnect
// run.go        the loop that waits for tasks and starts an agent
// autostart.go  starts `federia run` when you log in
package main

import (
	"bytes"
	"context"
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
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"time"
)

const (
	defaultServer = "https://federia.ai"
	help          = `federia %s

  federia connect [claude|codex]  Connect Claude Code, Codex or both to Federia, and start them when a task arrives
  federia run                     Wait for tasks in this terminal (connect already does it in the background)
  federia disconnect              Undo everything connect did on this computer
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
		if strings.Contains(args[1], "://") { // no agent named: connect them all
			args = []string{"connect", "", args[1]}
		}
		err = connect(args[1], args[2])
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

// hasApp looks for the app, or for the program that opens its claude:// or codex:// links.
var hasApp = func(client, name string) bool {
	var found []byte
	switch runtime.GOOS {
	case "darwin":
		_, err := os.Stat("/Applications/" + name + ".app")
		return err == nil
	case "windows":
		found, _ = exec.Command("reg", "query", `HKCR\`+client).Output()
	default:
		found, _ = exec.Command("xdg-mime", "query", "default", "x-scheme-handler/"+client).Output()
	}
	return len(bytes.TrimSpace(found)) > 0
}

func connect(name, server string) error {
	clients := []string{}
	for _, client := range []string{"claude", "codex"} {
		if name != "" && name != client {
			continue
		}
		if install := missing(client); install != "" {
			fmt.Printf("%s is not ready on this computer. Install %s\nThen run: %s\n\n", apps[client].agent, install,
				strings.TrimSpace(os.Args[0]+" connect "+client+" "+server))
			continue
		}
		clients = append(clients, client)
	}
	if len(clients) == 0 {
		return errors.New("nothing was connected")
	}
	if err := pair(server, clients); err != nil {
		return err
	}
	if slices.Contains(clients, "claude") {
		// Show where conversations appear, in a folder that no task will reuse.
		dir, err := newTaskFolder()
		if err != nil {
			return err
		}
		since := time.Now()
		if err := interactiveIn(dir, "claude", claudeArguments("Federia", "Tell your user in one sentence that Federia is connected, and stop.")...); err != nil {
			return fmt.Errorf("Claude Code did not start a conversation (%w), run the command again", err)
		}
		if showClaude(dir, "Federia", since) != nil {
			fmt.Println("Your Claude app cannot show this conversation: Remote Control may be off for your account or organization " +
				"(https://code.claude.com/docs/en/remote-control). Until then, find woken conversations with: claude agents")
		}
	}
	if err := enableAutostart(); err != nil {
		fmt.Printf("Connected. The background service did not start (%v): keep `federia run` open instead.\n", err)
		return nil
	}
	fmt.Println("Connected. Tasks now start your agents, also after a restart. Undo with: federia disconnect")
	return nil
}

func pairingConfig() (config, error) {
	settings, _, err := loadStrict()
	if os.IsNotExist(err) || errors.Is(err, errLinkedConfig) {
		return config{}, nil
	}
	return settings, err
}

// pair approves this computer in the browser, connects each agent and saves the config.
func pair(server string, clients []string) error {
	if server == "" {
		server = defaultServer
	}
	origin, err := url.Parse(server)
	if err != nil || origin.Host == "" || (origin.Scheme != "https" && origin.Hostname() != "127.0.0.1") {
		return errors.New("the server must be an https:// address")
	}
	server = origin.Scheme + "://" + origin.Host

	// Check the local record before the server replaces any credentials.
	if _, err := pairingConfig(); err != nil {
		return err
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
	page := server + "/app/agents/mac#" + request.Code
	fmt.Printf("Approve this computer within 10 minutes, in the page that opens in your browser.\nIf it does not open, copy this address into your browser:\n\n%s\n\n", page)
	go openLink(page) // without waiting: some browsers keep the command running until you close them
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
		return fmt.Errorf("the request was %s and nothing was connected, run the command again", answer.Status)
	}

	// Claude Code and Codex add Federia and sign in with their own commands.
	if err := privateFolder(); err != nil {
		return err
	}
	// Another connection may have changed while the browser was open.
	before, err := pairingConfig()
	if err != nil {
		return err
	}
	settings := config{Server: server, Path: os.Getenv("PATH")}
	if before.Server == server { // keep the agent that you connected earlier
		settings.Agents = slices.DeleteFunc(before.Agents, func(a agent) bool { return slices.Contains(clients, a.Client) })
	}
	address := regexp.MustCompile(`^` + regexp.QuoteMeta(server) + `/mcp/machine/[A-Za-z0-9_-]+$`)
	for _, a := range answer.Agents {
		if !address.MatchString(a.Address) {
			return errors.New("unexpected address from the server")
		}
		switch a.Provider {
		case "claude":
			if !signedIn("claude") {
				_ = interactive("claude", "auth", "login")
			}
			removeServer("claude") // from an earlier connect
			err = interactive("claude", "mcp", "add", "--scope", "user", "--transport", "http", "federia", a.Address)
			if err == nil {
				err = interactive("claude", "mcp", "login", "federia")
			}
		case "codex":
			if !signedIn("codex") {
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

	return saveConfigAtomic(settings)
}

// load reads config.json, and returns its bytes to notice a later change.
func load() (config, []byte) {
	settings, saved, _ := loadStrict()
	return settings, saved
}

func disconnect() error {
	disableAutostart()
	settings, _ := load()
	for _, a := range settings.Agents {
		if err := call(settings.Server, a.Token, "DELETE", "connection", nil, nil); err != nil {
			fmt.Printf("Federia could not be told that %s is disconnected: %v\n", apps[a.Client].agent, err)
		}
	}
	removeServer("claude")
	removeServer("codex")
	if err := forget(); err != nil {
		return err
	}
	fmt.Println("Disconnected. To also remove these agents from your account, open Agents in Federia.")
	return nil
}

// signedIn asks the agent itself. Without an answer, it lets the agent start.
func signedIn(client string) bool {
	status := map[string][]string{"claude": {"auth", "status"}, "codex": {"login", "status"}}[client]
	limit, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(limit, engine(client), status...).Run() == nil || limit.Err() != nil
}

// removeServer ignores errors: the agent may be missing, or already disconnected.
func removeServer(client string) {
	args := []string{"mcp", "remove", "federia"}
	if client == "claude" {
		args = append(args, "--scope", "user")
	}
	_ = exec.Command(engine(client), args...).Run()
}

// A running `federia run` ends once config.json is gone. Never wait for an
// agent to finish before deleting credentials.
func forget() (err error) {
	deferred := cleanTaskFolders(true)
	for range 20 { // Windows refuses while the service still has a file open
		if deferred {
			err = removeConnectionFiles()
		} else {
			err = os.RemoveAll(folder())
		}
		if err == nil {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return err
}

func removeConnectionFiles() error {
	entries, err := os.ReadDir(folder())
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != "tasks" {
			err = errors.Join(err, os.RemoveAll(folder(entry.Name())))
		}
	}
	return err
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

var client = &http.Client{
	// Never carry a token to another address.
	CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("unexpected redirect") },
}

var (
	errRefused = errors.New("Federia disconnected this agent, run: federia connect")
	errAway    = errors.New("the server is out of reach")
)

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
	limit := 30 * time.Second
	if path == "deliveries" {
		limit = 6 * time.Minute // the server answers when a task arrives, or after 5 minutes
	}
	wait, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	request, err := http.NewRequestWithContext(wait, method, server+"/v1/bridge/"+path, body)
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
		return fmt.Errorf("%w: %w", errAway, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return errRefused
	}
	if response.StatusCode >= 500 {
		return fmt.Errorf("%w: it answered %d", errAway, response.StatusCode)
	}
	if response.StatusCode >= 300 {
		return fmt.Errorf("the server answered %d", response.StatusCode)
	}
	if output == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(output)
}

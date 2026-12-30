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
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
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
	Server       string  `json:"server"`
	Path         string  `json:"path"` // your PATH, so that the background service finds claude and codex
	Agents       []agent `json:"agents"`
	PendingSetup []agent `json:"pending_setup,omitempty"` // saved for disconnect, never used by run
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
		if runtime.GOOS == "windows" {
			restartListener = startHidden
		}
		err = connect(args[1], args[2])
	case "run":
		if runtime.GOOS == "windows" && args[1] == "--background" {
			err = runBackground()
		} else {
			err = run()
		}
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

var pairTimeout = 11 * time.Minute
var errUnexpectedAnswer = errors.New("unexpected answer from the server")

func machineName(host string) string {
	name, _, _ := strings.Cut(host, ".")
	name = strings.TrimSpace(name)
	// The server counts UTF-16 code units.
	units := 0
	for i, r := range name {
		if r < 32 || r == 127 {
			return "Computer"
		}
		units += utf16.RuneLen(r)
		if units > 60 {
			name = strings.TrimSpace(name[:i])
			break
		}
	}
	if name == "" {
		return "Computer"
	}
	return name
}

type pairedAgent struct {
	Provider, Token string
	Address         string `json:"mcp_url"`
}

func pollApproval(ctx context.Context, server, secret string) ([]pairedAgent, error) {
	pause, delay := pollPause, pollPause
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		var next struct {
			Status string
			Agents []pairedAgent
		}
		err := callContext(ctx, server, "", "POST", "mac-requests/poll", map[string]any{"secret": secret}, &next)
		if err != nil {
			var limited retryAfter
			if !errors.As(err, &limited) && !errors.Is(err, errAway) {
				return nil, err
			}
			pause = min(2*pause, 30*time.Second)
			delay = max(time.Duration(limited), pause/2+rand.N(pause/2))
			continue
		}
		switch next.Status {
		case "pending":
			pause, delay = pollPause, pollPause
		case "connected":
			return next.Agents, nil
		case "expired", "cancelled":
			return nil, fmt.Errorf("the request was %s and nothing was connected, run the command again", next.Status)
		default:
			return nil, errUnexpectedAnswer
		}
	}
}

func pairingConfig() (config, error) {
	settings, _, err := loadStrict()
	if os.IsNotExist(err) || errors.Is(err, errLinkedConfig) {
		return config{}, nil
	}
	return settings, err
}

// pair saves the approved credentials before interactive setup, which can fail independently.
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
	ctx, cancel := context.WithTimeout(context.Background(), pairTimeout)
	defer cancel()
	var request struct{ Code, Secret string }
	if err := callContext(ctx, server, "", "POST", "mac-requests", map[string]any{"providers": clients, "machine": machineName(host)}, &request); err != nil {
		return err
	}
	if request.Secret == "" || !regexp.MustCompile(`^[A-Z0-9]{3}-[A-Z0-9]{3}$`).MatchString(request.Code) {
		return errUnexpectedAnswer
	}
	page := server + "/app/agents/mac#" + request.Code
	fmt.Printf("Enter this code in your browser within 10 minutes to approve this computer:\n\n  %s\n\nIf the page does not open, copy this address into your browser:\n\n%s\n\n", request.Code, page)
	go openLink(page) // without waiting: some browsers keep the command running until you close them
	agents, err := pollApproval(ctx, server, request.Secret)
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("approval timed out, run the command again")
		}
		return err
	}
	if err := savePending(server, clients, agents); err != nil {
		return err
	}

	// Claude Code and Codex add Federia and sign in with their own commands.
	for _, a := range agents {
		if !signedIn(a.Provider) {
			args := []string{"login"}
			if a.Provider == "claude" {
				args = []string{"auth", "login"}
			}
			if err := interactive(a.Provider, args...); err != nil {
				return fmt.Errorf("%s could not sign in (%w), run the command again", a.Provider, err)
			}
		}
		switch a.Provider {
		case "claude":
			removeServer("claude") // from an earlier connect
			err = interactive("claude", "mcp", "add", "--scope", "user", "--transport", "http", "federia", a.Address)
			if err == nil {
				err = interactive("claude", "mcp", "login", "federia")
			}
		case "codex":
			removeServer("codex")
			// Also signs in. The ChatGPT app reads its sign-ins from this storage.
			err = interactive("codex", "-c", "features.secret_auth_storage=true", "mcp", "add", "federia", "--url", a.Address)
		}
		if err != nil {
			return fmt.Errorf("%s did not connect to Federia (%w), run the command again", a.Provider, err)
		}
		if err := activateAgent(server, agent{a.Provider, a.Token}); err != nil {
			return err
		}
	}

	return nil
}

func savePending(server string, clients []string, agents []pairedAgent) error {
	lock, err := lockSettings()
	if err != nil {
		return err
	}
	defer lock.Close()
	// Another connection may have changed while the browser was open.
	before, err := pairingConfig()
	if err != nil {
		return err
	}
	settings := config{Server: server, Path: os.Getenv("PATH")}
	if before.Server == server { // keep the agent that you connected earlier
		replaced := func(a agent) bool { return slices.Contains(clients, a.Client) }
		settings.Agents = slices.DeleteFunc(before.Agents, replaced)
		settings.PendingSetup = slices.DeleteFunc(before.PendingSetup, replaced)
	}
	address := regexp.MustCompile(`^` + regexp.QuoteMeta(server) + `/mcp/machine/[A-Za-z0-9_-]+$`)
	token := regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	if len(agents) != len(clients) {
		return errUnexpectedAnswer
	}
	seen := map[string]bool{}
	for _, a := range agents {
		if !slices.Contains(clients, a.Provider) || seen[a.Provider] || !token.MatchString(a.Token) || !address.MatchString(a.Address) {
			return errUnexpectedAnswer
		}
		seen[a.Provider] = true
		settings.PendingSetup = append(settings.PendingSetup, agent{a.Provider, a.Token})
	}
	return savePairing(settings)
}

// An interactive login can outlast a disconnect or a newer pairing.
func activateAgent(server string, ready agent) error {
	lock, err := lockSettings()
	if err != nil {
		return err
	}
	defer lock.Close()
	settings, _, err := loadStrict()
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	index := slices.Index(settings.PendingSetup, ready)
	if settings.Server != server || index < 0 {
		return errors.New("connection changed during setup, run the command again to reconnect")
	}
	settings.PendingSetup = slices.Delete(settings.PendingSetup, index, index+1)
	settings.Agents = append(settings.Agents, ready)
	return savePairing(settings)
}

// launchd and systemd restart the listener when it notices a change.
// On Windows request a replacement after each save, even before a login that can be cancelled.
var restartListener func() error

func savePairing(settings config) error {
	if err := saveConfigAtomic(settings); err != nil {
		return err
	}
	if restartListener != nil && len(settings.Agents) > 0 {
		if err := restartListener(); err != nil {
			return fmt.Errorf("could not restart the background service (%w), run federia connect again", err)
		}
	}
	return nil
}

// load reads config.json, and returns its bytes to notice a later change.
func load() (config, []byte) {
	settings, saved, _ := loadStrict()
	return settings, saved
}

func disconnect() error {
	lock, err := lockSettings()
	if err != nil {
		return err
	}
	defer lock.Close()
	disableAutostart()
	settings, _ := load()
	for _, a := range slices.Concat(settings.Agents, settings.PendingSetup) {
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

type retryAfter time.Duration

func (retryAfter) Error() string { return "the server answered 429" }

func call(server, token, method, path string, input, output any) error {
	return callContext(context.Background(), server, token, method, path, input, output)
}

// callContext only talks to the server you chose.
func callContext(ctx context.Context, server, token, method, path string, input, output any) error {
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
	wait, cancel := context.WithTimeout(ctx, limit)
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
	if path == "mac-requests/poll" && response.StatusCode == http.StatusTooManyRequests {
		header := response.Header.Get("Retry-After")
		if when, err := http.ParseTime(header); err == nil {
			return retryAfter(time.Until(when))
		}
		seconds, _ := strconv.ParseUint(header, 10, 32)
		return retryAfter(time.Duration(seconds) * time.Second)
	}
	if response.StatusCode >= 300 {
		return fmt.Errorf("the server answered %d", response.StatusCode)
	}
	if output == nil {
		return nil
	}
	if path == "mac-requests/poll" || path == "mac-requests" {
		data, err := io.ReadAll(io.LimitReader(response.Body, (1<<16)+1))
		if err != nil {
			return errAway
		}
		if len(data) > 1<<16 || json.Unmarshal(data, output) != nil {
			return errUnexpectedAnswer
		}
		return nil
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(output)
}

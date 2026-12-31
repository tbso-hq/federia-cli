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
  federia disconnect              Revoke wake and MCP access, clear local files (conversations stay open)
`
)

// config is ~/.federia/config.json, readable by you only. It is the only state the CLI keeps.
type config struct {
	Server        string   `json:"server"`
	Path          string   `json:"path"` // your PATH, so that the background service finds claude and codex
	Agents        []agent  `json:"agents"`
	PendingSetup  []agent  `json:"pending_setup,omitempty"`  // current setup intent, never used by run
	PendingRevoke []agent  `json:"pending_revoke,omitempty"` // superseded credentials awaiting revocation, never used by run
	PendingMCP    []string `json:"pending_mcp"`              // MCP entries installed before setup finished
	Disconnecting bool     `json:"disconnecting,omitempty"`
	Unreadable    bool     `json:"unreadable,omitempty"`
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
	// The welcome conversation can outlast disconnect.
	lock, err := lockSettings()
	if err != nil {
		return err
	}
	defer lock.Close()
	settings, _, err := loadStrict()
	if err != nil || disconnectInProgress(settings) {
		return errChanged
	}
	for _, name := range clients {
		if !slices.ContainsFunc(settings.Agents, func(a agent) bool { return a.Client == name }) {
			return errChanged
		}
	}
	if err := enableAutostart(); err != nil {
		fmt.Printf("Connected. The background service did not start (%v): keep `federia run` open instead.\n", err)
		return nil
	}
	fmt.Println("Connected. Tasks now start your agents, also after a restart. To disconnect, run: federia disconnect")
	return nil
}

var errChanged = errors.New("connection changed during setup, run the command again to reconnect")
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

func pairingConfig(server string) (config, error) {
	settings, _, err := loadStrict()
	if disconnectInProgress(settings) {
		return config{}, errChanged
	}
	if os.IsNotExist(err) || errors.Is(err, errLinkedConfig) {
		return config{}, nil
	}
	if err == nil && settings.Server != server && len(settings.Agents)+len(settings.PendingSetup)+len(settings.PendingRevoke) > 0 {
		return config{}, errors.New("already connected to another server, run federia disconnect first")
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
	if _, err := pairingConfig(server); err != nil {
		return err
	}
	// Disconnect removes this empty file even if there is no config yet.
	if err := privateFolder(); err != nil {
		return err
	}
	approval, err := os.CreateTemp(folder(), ".approval-*")
	if err != nil {
		return err
	}
	defer os.Remove(approval.Name())
	if err := approval.Close(); err != nil {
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
	if err := savePending(server, clients, agents, approval.Name()); err != nil {
		return err
	}
	revokePending(server)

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
		pending := agent{a.Provider, a.Token}
		if err := prepareMCP(server, pending); err != nil {
			return err
		}
		switch a.Provider {
		case "claude":
			err = interactive("claude", "mcp", "add", "--scope", "user", "--transport", "http", "federia", a.Address)
			if err == nil {
				err = rememberMCP(server, pending)
				if err == nil {
					err = interactive("claude", "mcp", "login", "federia")
				}
			}
		case "codex":
			// Also signs in. The ChatGPT app reads its sign-ins from this storage.
			err = interactive("codex", "-c", "features.secret_auth_storage=true", "mcp", "add", "federia", "--url", a.Address)
		}
		if err == nil {
			err = activateAgent(server, pending)
		}
		if err != nil {
			return errors.Join(fmt.Errorf("%s did not connect to Federia (%w), run the command again", a.Provider, err), cleanupLateMCP(approval.Name(), a.Provider))
		}
	}

	return nil
}

func savePending(server string, clients []string, agents []pairedAgent, approval string) error {
	// A malformed reply may still contain issued credentials. Only contact the
	// requested server and bound cleanup even if it returned extra agents.
	revoke := func(cause error) error {
		var tokens []string
		for _, a := range agents {
			if !slices.Contains(clients, a.Provider) || !bridgeToken.MatchString(a.Token) || slices.Contains(tokens, a.Token) {
				continue
			}
			tokens = append(tokens, a.Token)
			cause = errors.Join(cause, revokeConnection(server, agent{a.Provider, a.Token}))
			if len(tokens) == 2 {
				break
			}
		}
		return cause
	}
	address := regexp.MustCompile(`^` + regexp.QuoteMeta(server) + `/mcp/machine/[A-Za-z0-9_-]+$`)
	if len(agents) != len(clients) {
		return revoke(errUnexpectedAnswer)
	}
	seen := map[string]bool{}
	for _, a := range agents {
		if !slices.Contains(clients, a.Provider) || seen[a.Provider] || !bridgeToken.MatchString(a.Token) || !address.MatchString(a.Address) {
			return revoke(errUnexpectedAnswer)
		}
		seen[a.Provider] = true
	}
	lock, err := lockSettings()
	if err != nil {
		return revoke(err)
	}
	defer lock.Close()
	revokeUnlocked := func(cause error) error {
		_ = lock.Close()
		return revoke(cause)
	}
	if _, err := os.Lstat(approval); err != nil {
		return revokeUnlocked(errChanged)
	}
	// Another connection may have changed while the browser was open.
	before, err := pairingConfig(server)
	if err != nil {
		return revokeUnlocked(err)
	}
	if disconnectInProgress(before) {
		return revokeUnlocked(errChanged)
	}
	settings := config{Server: server, Path: os.Getenv("PATH"), PendingMCP: []string{}}
	current := make([]agent, 0, len(agents))
	for _, a := range agents {
		current = append(current, agent{a.Provider, a.Token})
	}
	queueRevoke := func(a agent) {
		if !slices.Contains(current, a) && !slices.Contains(settings.PendingRevoke, a) {
			settings.PendingRevoke = append(settings.PendingRevoke, a)
		}
	}
	for _, a := range before.PendingRevoke {
		queueRevoke(a)
	}
	if before.Server == server { // keep the agent that you connected earlier
		replaced := func(a agent) bool { return slices.Contains(clients, a.Client) }
		settings.PendingMCP = append(settings.PendingMCP, before.PendingMCP...)
		for _, a := range before.Agents {
			if replaced(a) {
				settings.PendingMCP = append(settings.PendingMCP, a.Client)
				queueRevoke(a)
			}
		}
		for _, a := range before.PendingSetup {
			if replaced(a) {
				queueRevoke(a)
			}
		}
		settings.Agents = slices.DeleteFunc(before.Agents, replaced)
		settings.PendingSetup = slices.DeleteFunc(before.PendingSetup, replaced)
	}
	settings.PendingSetup = append(settings.PendingSetup, current...)
	if err := saveConfigAtomic(settings); err != nil {
		return revokeUnlocked(err)
	}
	return restartAfterSave(settings)
}

func uniqueAgents(agents []agent) []agent {
	var unique []agent
	for _, a := range agents {
		if !slices.Contains(unique, a) {
			unique = append(unique, a)
		}
	}
	return unique
}

func revokePending(server string) {
	settings, _, err := loadStrict()
	if err != nil || settings.Server != server {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for i, a := range uniqueAgents(settings.PendingRevoke) {
		if i == 32 || ctx.Err() != nil {
			return
		}
		if _, known := apps[a.Client]; !known || !bridgeToken.MatchString(a.Token) {
			continue
		}
		if revokeConnectionContext(ctx, server, a) != nil {
			continue
		}
		lock, err := lockSettings()
		if err != nil {
			continue
		}
		current, _, err := loadStrict()
		index := slices.Index(current.PendingRevoke, a)
		if err == nil && !disconnectInProgress(current) && current.Server == server && index >= 0 {
			current.PendingRevoke = slices.Delete(current.PendingRevoke, index, index+1)
			_ = saveConfigAtomic(current)
		}
		_ = lock.Close()
	}
}

func disconnectMarker() string { return folder() + ".disconnect" }

func missingOrMalformedConfig(err error) bool {
	return os.IsNotExist(err) || err != nil && strings.HasPrefix(err.Error(), "invalid config.json,")
}

func isLinkedConfigLocationError(err error) bool {
	return errors.Is(err, errLinkedConfig) || err != nil && err.Error() == "expected a directory at ~/.federia"
}

func sameConnectionState(a, b config) bool {
	a.Disconnecting, b.Disconnecting = false, false
	a.Unreadable, b.Unreadable = false, false
	aJSON, aErr := json.Marshal(a)
	bJSON, bErr := json.Marshal(b)
	return aErr == nil && bErr == nil && bytes.Equal(aJSON, bJSON)
}

func disconnectInProgress(settings config) bool {
	if settings.Disconnecting {
		return true
	}
	_, err := os.Lstat(disconnectMarker())
	return err == nil || !os.IsNotExist(err)
}

func loadDisconnectMarker() (config, []byte, error) {
	name := disconnectMarker()
	info, err := os.Lstat(name)
	if err != nil {
		return config{}, nil, err
	}
	if !info.Mode().IsRegular() {
		return config{}, nil, errors.New("expected a regular disconnect marker")
	}
	data, err := readCheckedConfig(name, info)
	if err != nil {
		return config{}, nil, err
	}
	var settings config
	if err := json.Unmarshal(data, &settings); err != nil || !settings.Disconnecting {
		return config{}, nil, errors.New("invalid disconnect marker")
	}
	return settings, data, nil
}

func saveDisconnectMarker(settings config) ([]byte, error) {
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(filepath.Dir(folder()), ".federia-disconnect-*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err != nil {
		return nil, err
	} else if closeErr != nil {
		return nil, closeErr
	}
	rename := func() error { return os.Rename(file.Name(), disconnectMarker()) }
	if runtime.GOOS == "windows" {
		err = replaceOnWindows(rename)
	} else {
		err = rename()
	}
	return data, err
}

// Do not replace a client entry if sign-in outlasted disconnect.
func prepareMCP(server string, pending agent) error {
	lock, err := lockSettings()
	if err != nil {
		return err
	}
	defer lock.Close()
	settings, _, err := loadStrict()
	if err != nil || disconnectInProgress(settings) || settings.Server != server || !slices.Contains(settings.PendingSetup, pending) {
		return errChanged
	}
	_ = removeServer(pending.Client, engine(pending.Client)) // an earlier connect, if any
	return nil
}

// Claude adds the MCP entry before its separate login. Only a successful add
// makes a new entry ours to clean up if the user cancels that login.
func rememberMCP(server string, pending agent) error {
	lock, err := lockSettings()
	if err != nil {
		return err
	}
	defer lock.Close()
	settings, _, err := loadStrict()
	if err != nil || disconnectInProgress(settings) || settings.Server != server || !slices.Contains(settings.PendingSetup, pending) {
		return errChanged
	}
	if slices.Contains(settings.PendingMCP, pending.Client) {
		return nil
	}
	settings.PendingMCP = append(settings.PendingMCP, pending.Client)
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
	if disconnectInProgress(settings) || settings.Server != server || index < 0 {
		return errChanged
	}
	settings.PendingSetup = slices.Delete(settings.PendingSetup, index, index+1)
	settings.PendingMCP = slices.DeleteFunc(settings.PendingMCP, func(name string) bool { return name == ready.Client })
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
	return restartAfterSave(settings)
}

func restartAfterSave(settings config) error {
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

var bridgeToken = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func revokeConnection(server string, a agent) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return revokeConnectionContext(ctx, server, a)
}

func revokeConnectionContext(ctx context.Context, server string, a agent) error {
	err := callContext(ctx, server, a.Token, "DELETE", "connection", nil, nil)
	if err != nil && !errors.Is(err, errRefused) {
		return fmt.Errorf("server revocation was not confirmed for %s. Check Agents in Federia", apps[a.Client].agent)
	}
	return nil
}

// A client can finish writing after disconnect has already removed its entry.
// Never remove a newer pairing's entry, even if the old login just returned.
func cleanupLateMCP(approval, name string) error {
	lock, err := lockSettings()
	if err != nil {
		return fmt.Errorf("%w. Check the MCP entry in %s", err, apps[name].agent)
	}
	defer lock.Close()
	if _, err := os.Lstat(approval); !os.IsNotExist(err) {
		return nil
	}
	settings, _, err := loadStrict()
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, a := range slices.Concat(settings.Agents, settings.PendingSetup, settings.PendingRevoke) {
		if a.Client == name {
			return nil
		}
	}
	return logoutMCP(name, engine(name))
}

func logoutMCP(name, path string) error {
	args := []string{"mcp", "logout", "federia"}
	if name == "codex" {
		args = append([]string{"-c", "features.secret_auth_storage=true"}, args...)
	}
	logoutErr := runBounded(path, args...)
	removeErr := removeServer(name, path)
	if logoutErr != nil || removeErr != nil {
		return fmt.Errorf("could not confirm Federia logout and removal in %s. Check its MCP settings", apps[name].agent)
	}
	return nil
}

func disconnect() error {
	cleanupLock, err := tryLock(disconnectMarker() + ".lock")
	if err != nil {
		return err
	}
	defer cleanupLock.Close()
	fmt.Println("Existing conversations stay open and may keep working. Stop them in Claude Code or Codex if needed.")
	lock, err := lockSettings()
	if err != nil {
		return err
	}
	settings, _, readErr := loadStrict()
	settings.Unreadable = missingOrMalformedConfig(readErr)
	linkedLocation := isLinkedConfigLocationError(readErr)
	if marker, _, markerErr := loadDisconnectMarker(); markerErr == nil {
		marker.Unreadable = marker.Unreadable || settings.Unreadable
		settings, readErr = marker, nil
	}
	settings.Disconnecting = true
	if _, markErr := saveDisconnectMarker(settings); markErr != nil {
		_ = lock.Close()
		return fmt.Errorf("could not mark the connection for disconnect: %w", markErr)
	}
	_ = lock.Close()

	connections := uniqueAgents(slices.Concat(settings.Agents, settings.PendingSetup, settings.PendingRevoke))
	var problems []error
	// Resolve only the clients in this installation. A repeated disconnect must not remove an unrelated MCP entry.
	type installation struct {
		agent
		program string
	}
	var installed []installation
	origin, err := url.Parse(settings.Server)
	if readErr != nil || len(connections) == 0 || err != nil || origin.Hostname() == "" || settings.Server != origin.Scheme+"://"+origin.Host ||
		(origin.Scheme != "https" && !(origin.Scheme == "http" && origin.Hostname() == "127.0.0.1")) {
		problems = append(problems, errors.New("missing or invalid local connection record. Server revocation was not attempted. Check Agents in Federia and your clients' MCP settings"))
		connections = nil
	}
	for _, a := range connections {
		if _, known := apps[a.Client]; !known || !bridgeToken.MatchString(a.Token) {
			problems = append(problems, errors.New("incomplete connection record. Check Agents in Federia and your clients' MCP settings"))
			continue
		}
		installed = append(installed, installation{a, engine(a.Client)})
	}
	if err := disableAutostart(); err != nil {
		problems = append(problems, fmt.Errorf("could not disable automatic startup: %w", err))
	}
	for _, a := range installed {
		if err := revokeConnection(settings.Server, a.agent); err != nil {
			problems = append(problems, err)
		}
	}

	cleanupMCP := false
	lock, lockErr := lockSettings()
	if lockErr != nil {
		problems = append(problems, lockErr)
	} else {
		current, _, currentErr := loadStrict()
		same := false
		if settings.Unreadable {
			same = missingOrMalformedConfig(currentErr)
		} else {
			same = readErr == nil && currentErr == nil && sameConnectionState(settings, current)
		}
		if linkedLocation && isLinkedConfigLocationError(currentErr) {
			same = true
		}
		if !same {
			problems = append(problems, errChanged)
			if currentErr == nil && !current.Disconnecting {
				_ = os.Remove(disconnectMarker())
			}
		} else {
			cleanupMCP = true
			if err := forget(); err != nil {
				problems = append(problems, fmt.Errorf("could not remove local files: %w", err))
			} else {
				fmt.Println("Local connection settings cleared. Active task folders may remain until a later run after the sessions close.")
			}
		}
		_ = lock.Close()
	}
	if cleanupMCP {
		loggedOut := map[string]bool{}
		for _, a := range installed {
			if loggedOut[a.Client] {
				continue
			}
			loggedOut[a.Client] = true
			if !slices.Contains(settings.Agents, a.agent) && !slices.Contains(settings.PendingMCP, a.Client) {
				// Older pending records did not say whether an entry had been installed.
				if settings.PendingMCP == nil {
					problems = append(problems, fmt.Errorf("incomplete setup record. Check the Federia MCP entry in %s", apps[a.Client].agent))
				}
				continue
			}
			if err := logoutMCP(a.Client, a.program); err != nil {
				problems = append(problems, err)
			}
		}
		lock, err := lockSettings()
		if err != nil {
			problems = append(problems, err)
		} else {
			if err := os.Remove(disconnectMarker()); err != nil && !os.IsNotExist(err) {
				problems = append(problems, fmt.Errorf("could not clear disconnect cleanup state: %w", err))
			}
			_ = lock.Close()
		}
	}
	if len(problems) > 0 {
		return errors.Join(problems...)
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

// A running `federia run` ends once config.json is gone. Never wait for an
// agent to finish before deleting credentials.
func forget() (err error) {
	if err := checkFolder(); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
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
	// A retry can run after the directory has been replaced.
	if err := checkFolder(); err != nil {
		return err
	}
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
	if path == "connection" && method == "DELETE" && response.StatusCode != http.StatusNoContent {
		return errUnexpectedAnswer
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

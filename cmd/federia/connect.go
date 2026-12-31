package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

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
		welcomeClaude()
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
	fmt.Println("Connected. Federia will listen for tasks at login. To disconnect, run: federia disconnect")
	return nil
}

func welcomeClaude() {
	if interactiveTerminal() {
		if err := setupClaude(); err != nil {
			fmt.Fprintf(os.Stderr, "Claude workspace setup stopped (%v). Run federia setup-claude to retry.\n", err)
			return
		}
	} else {
		fmt.Println("For Claude Code, review workspace trust in a terminal with federia setup-claude.")
	}
	// Keep the welcome session in its own folder. Never prompt for trust in a single task folder.
	dir, err := newTaskFolder()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Could not create the welcome folder (%v). Check your task folders.\n", err)
		return
	}
	since := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), startLimit)
	defer cancel()
	welcome := exec.CommandContext(ctx, engine("claude"), claudeArguments("Federia", "Tell your user in one sentence that Federia is connected, and stop.")...)
	welcome.Dir = dir
	if err := welcome.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Claude Code could not start the welcome conversation (%v). Check sign-in and run federia setup-claude to review workspace trust before assigning tasks.\n", err)
	} else if showClaude(dir, "Federia", since) != nil {
		fmt.Println("Your Claude app cannot show this conversation: Remote Control may be off for your account or organization " +
			"(https://code.claude.com/docs/en/remote-control). Until then, find woken conversations with: claude agents")
	}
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
	if err := setupClients(server, agents, approval.Name()); err != nil {
		return fmt.Errorf("%w. Setup is incomplete. Some agents may already be active. Retry connect or run federia disconnect to revoke all connections", err)
	}
	return nil
}

func setupClients(server string, agents []pairedAgent, approval string) error {
	// Claude Code and Codex add Federia and sign in with their own commands.
	for _, a := range agents {
		if !signedIn(a.Provider) {
			args := []string{"login"}
			if a.Provider == "claude" {
				args = []string{"auth", "login"}
			}
			if err := interactive(a.Provider, args...); err != nil {
				return fmt.Errorf("%s could not sign in (%w)", a.Provider, err)
			}
		}
		pending := agent{a.Provider, a.Token}
		if err := prepareMCP(server, pending); err != nil {
			return err
		}
		var err error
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
			return errors.Join(fmt.Errorf("%s did not connect to Federia (%w)", a.Provider, err), cleanupLateMCP(approval, a.Provider))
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

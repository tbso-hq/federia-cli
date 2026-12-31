package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"time"
)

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
	return os.IsNotExist(err) || errors.Is(err, errMalformedConfig)
}

func isLinkedConfigLocationError(err error) bool {
	return errors.Is(err, errLinkedConfig) || errors.Is(err, errConfigDirectory)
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

func loadDisconnectMarker() (config, error) {
	name := disconnectMarker()
	info, err := os.Lstat(name)
	if err != nil {
		return config{}, err
	}
	if !info.Mode().IsRegular() {
		return config{}, errors.New("expected a regular disconnect marker")
	}
	data, err := readCheckedConfig(name, info)
	if err != nil {
		return config{}, err
	}
	var settings config
	if err := json.Unmarshal(data, &settings); err != nil || !settings.Disconnecting {
		return config{}, errors.New("invalid disconnect marker")
	}
	return settings, nil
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
	if marker, markerErr := loadDisconnectMarker(); markerErr == nil {
		marker.Unreadable = marker.Unreadable || settings.Unreadable
		settings, readErr = marker, nil
	}
	settings.Disconnecting = true
	if markErr := saveDisconnectMarker(settings); markErr != nil {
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

package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Put only stand-ins on PATH, including the service manager.
func cleanupPrograms(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell stand-ins")
	}
	tempHome(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	log := filepath.Join(bin, "order")
	t.Setenv("ORDER", log)
	for _, program := range []string{"claude", "codex", "launchctl", "systemctl"} {
		script := `#!/bin/sh
name=${0##*/}
case "$name" in
 systemctl|launchctl) echo stop >> "$ORDER" ;;
 *) if test -e "$HOME/.federia"; then echo "settings still present" >> "$ORDER"; fi
    echo "$name $*" >> "$ORDER" ;;
esac
if test "$STALL" = yes && test "$name" != codex; then exec /bin/sleep 60; fi
`
		if err := os.WriteFile(filepath.Join(bin, program), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return log
}

func TestDisconnectOrder(t *testing.T) {
	for _, status := range []int{204, 200, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			log := cleanupPrograms(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "DELETE" || r.URL.Path != "/v1/bridge/connection" {
					t.Error("wrong request")
				}
				if _, err := os.Stat(folder("config.json")); err != nil {
					t.Error(err)
				}
				f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Error(err)
					return
				}
				fmt.Fprintln(f, r.Header.Get("Authorization"))
				f.Close()
				if r.Header.Get("Authorization") == "Bearer first" {
					w.WriteHeader(status)
				} else {
					w.WriteHeader(204)
				}
			}))
			defer server.Close()
			if err := saveConfigAtomic(config{Server: server.URL, Agents: []agent{{"claude", "first"}, {"codex", "second"}}}); err != nil {
				t.Fatal(err)
			}
			err := disconnect()
			if (err == nil) != (status == 204) || err != nil && !strings.Contains(err.Error(), "Agents") {
				t.Errorf("status %d: %v", status, err)
			}
			got, _ := os.ReadFile(log)
			const want = `stop
Bearer first
Bearer second
claude mcp logout federia
claude mcp remove federia --scope user
codex -c features.secret_auth_storage=true mcp logout federia
codex mcp remove federia
`
			if string(got) != want {
				t.Errorf("cleanup order:\n%s", got)
			}
			if _, err := os.Stat(folder()); !os.IsNotExist(err) {
				t.Error("local credentials remain")
			}
			if _, err := os.Stat(workFolder()); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestDisconnectWithoutConnectionRecord(t *testing.T) {
	for _, raw := range []string{"", "{", "{}", `{"agents":[{}]}`} {
		log := cleanupPrograms(t)
		if raw != "" {
			if err := writeFile(folder("config.json"), raw); err != nil {
				t.Fatal(err)
			}
		}
		if err := disconnect(); err == nil || !strings.Contains(err.Error(), "Agents") {
			t.Errorf("missing guidance for %q: %v", raw, err)
		}
		got, _ := os.ReadFile(log)
		if strings.Contains(string(got), "mcp") {
			t.Errorf("changed an unrelated MCP connection: %s", got)
		}
		if _, err := os.Stat(folder()); !os.IsNotExist(err) {
			t.Error("settings remain")
		}
	}
}

func TestDisconnectBoundsCleanup(t *testing.T) {
	log := cleanupPrograms(t)
	t.Setenv("STALL", "yes")
	server := newServer(t)
	if err := saveConfigAtomic(config{Server: server.URL, Agents: []agent{{"claude", "first"}, {"codex", "second"}}}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := disconnect(); err == nil || time.Since(start) > 28*time.Second {
		t.Errorf("cleanup after %v: %v", time.Since(start), err)
	}
	got, _ := os.ReadFile(log)
	if !strings.Contains(string(got), "codex mcp remove federia") || !strings.Contains(server.all(), "DELETE connection") {
		t.Errorf("incomplete cleanup: %s", got)
	}
	if _, err := os.Stat(folder()); !os.IsNotExist(err) {
		t.Error("settings remain")
	}
}

func TestDisconnectDescription(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{help, string(readme)} {
		if strings.Contains(text, "Undo everything") || !strings.Contains(text, "conversations stay open") {
			t.Error("explain what stays open after disconnect")
		}
	}
}

func TestDisconnectSkipsInvalidEntries(t *testing.T) {
	log := cleanupPrograms(t)
	server := newServer(t)
	if err := saveConfigAtomic(config{Server: server.URL, Agents: []agent{{"claude", "first"}, {"codex", "bad value"}}}); err != nil {
		t.Fatal(err)
	}
	if err := disconnect(); err == nil || !strings.Contains(err.Error(), "Agents") {
		t.Errorf("incomplete record: %v", err)
	}
	got, _ := os.ReadFile(log)
	if !strings.Contains(string(got), "claude mcp logout") || strings.Contains(string(got), "codex") || strings.Count(server.all(), "DELETE connection") != 1 {
		t.Errorf("wrong clients cleaned up: %s", got)
	}
}

func TestDisconnectKeepsActiveTaskFiles(t *testing.T) {
	cleanupPrograms(t)
	server := newServer(t)
	if err := saveConfigAtomic(config{Server: server.URL, Agents: []agent{{"claude", "first"}}}); err != nil {
		t.Fatal(err)
	}
	dir, err := newTaskFolder()
	if err != nil {
		t.Fatal(err)
	}
	trackSession(dir, os.Getpid())
	output, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = output
	defer func() { os.Stdout = previous }()
	err = disconnect()
	os.Stdout = previous
	output.Close()
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(output.Name())
	if err != nil || !strings.Contains(string(text), "connection settings") || !strings.Contains(string(text), "task folders") {
		t.Errorf("unclear cleanup: %s (%v)", text, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) {
		t.Error("connection settings remain")
	}
}

func TestDisconnectLeavesLinkedFolderAlone(t *testing.T) {
	for _, name := range []string{"home", "tasks"} {
		t.Run(name, func(t *testing.T) {
			cleanupPrograms(t)
			other := t.TempDir()
			keep := filepath.Join(other, "task-123", "keep")
			if err := writeFile(keep, "saved"); err != nil {
				t.Fatal(err)
			}
			link := folder("tasks")
			if name == "home" {
				link = folder()
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(other, link); err != nil {
				t.Fatal(err)
			}
			err := disconnect()
			if err == nil || !strings.Contains(err.Error(), "Agents") {
				t.Errorf("missing connection: %v", err)
			}
			if name == "home" {
				if _, err := os.Lstat(link); err != nil {
					t.Error("removed linked home")
				}
			}
			if data, err := os.ReadFile(keep); err != nil || string(data) != "saved" {
				t.Error("changed files through link")
			}
		})
	}
}

func checkDisconnectMarkerCleared(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(disconnectMarker()); !os.IsNotExist(err) {
		t.Error("disconnect marker remains after linked-location cleanup")
	}
	settings, _, _ := loadStrict()
	if disconnectInProgress(settings) {
		t.Error("linked location still reports a disconnect in progress")
	}
	if _, err := pairingConfig("https://federia.example"); errors.Is(err, errChanged) {
		t.Error("pairing remains blocked after linked-location cleanup")
	}
}

func TestDisconnectClearsMarkerForLinkedHome(t *testing.T) {
	cleanupPrograms(t)
	other := t.TempDir()
	keep := filepath.Join(other, "task-123", "keep")
	if err := writeFile(keep, "saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(folder()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, folder()); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	if err := disconnect(); err == nil || !strings.Contains(err.Error(), "Agents") {
		t.Errorf("linked home cleanup: %v", err)
	}
	if _, err := os.Lstat(folder()); err != nil {
		t.Error("removed linked home")
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "saved" {
		t.Error("changed files through linked home")
	}
	checkDisconnectMarkerCleared(t)
}

func TestDisconnectClearsMarkerForLinkedConfig(t *testing.T) {
	cleanupPrograms(t)
	target := filepath.Join(t.TempDir(), "config.json")
	contents := `{"server":"https://federia.example","agents":[]}`
	if err := os.WriteFile(target, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, folder("config.json")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	if err := disconnect(); err == nil || !strings.Contains(err.Error(), "Agents") || errors.Is(err, errChanged) {
		t.Errorf("linked config cleanup: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != contents {
		t.Error("changed the linked config target")
	}
	if _, err := os.Lstat(folder("config.json")); !os.IsNotExist(err) {
		t.Error("linked config remains after local cleanup")
	}
	checkDisconnectMarkerCleared(t)
}

func TestDisconnectRevokesPendingSetup(t *testing.T) {
	log := cleanupPrograms(t)
	server := newServer(t)
	if err := saveConfigAtomic(config{Server: server.URL, PendingSetup: []agent{{"codex", "pending"}}, PendingMCP: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	if err := disconnect(); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(server.all(), "DELETE connection Bearer pending") || !strings.Contains(string(calls), "mcp logout federia") {
		t.Fatal("incomplete setup was left connected")
	}
}

func TestDisconnectCancelsApprovalInFlight(t *testing.T) {
	log := cleanupPrograms(t)
	revoked := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bridge/mac-requests":
			fmt.Fprint(w, `{"code":"ABC-234","secret":"test"}`)
		case "/v1/bridge/mac-requests/poll":
			_ = disconnect() // also cancels a first pairing without an existing agent
			fmt.Fprintf(w, `{"status":"connected","agents":[{"provider":"claude","token":"late","mcp_url":"http://%s/mcp/machine/a"}]}`, r.Host)
		case "/v1/bridge/connection":
			if r.Method == "DELETE" {
				revoked <- r.Header.Get("Authorization")
			}
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	if err := pair(server.URL, []string{"claude"}); err == nil {
		t.Error("late approval reconnected after disconnect")
	}
	select {
	case token := <-revoked:
		if token != "Bearer late" {
			t.Error("wrong credential revoked")
		}
	default:
		t.Error("late credential was not revoked")
	}
	calls, _ := os.ReadFile(log)
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) || strings.Contains(string(calls), "mcp") {
		t.Fatal("late approval changed local connections")
	}
}

func TestDisconnectDuringWelcome(t *testing.T) {
	log := cleanupPrograms(t)
	script := `#!/bin/sh
case "$*" in
 *"Tell your user"*) /bin/mv "$HOME/.federia/config.json" "$HOME/old" ;;
esac
`
	if err := os.WriteFile(filepath.Join(filepath.Dir(log), "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	err := connect("claude", newServer(t).URL)
	if _, moved := os.Stat(filepath.Join(os.Getenv("HOME"), "old")); moved != nil {
		t.Fatal("welcome stand-in did not clear the connection")
	}
	if _, stat := os.Stat(autostartFile()); err == nil || !os.IsNotExist(stat) {
		t.Fatal("connect restored automatic startup or claimed success after disconnect")
	}
}

func TestDisconnectWithUntouchedMCP(t *testing.T) {
	log := cleanupPrograms(t)
	server := newServer(t)
	// Approval succeeded but the user cancelled sign-in before the first MCP command.
	script := "#!/bin/sh\nexit 1\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(log), "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := pair(server.URL, []string{"claude"}); err == nil {
		t.Fatal("expected cancelled sign-in")
	}
	if err := disconnect(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(server.all(), "DELETE connection Bearer token-claude") {
		t.Fatal("pending token was not revoked")
	}
}

func TestApprovalCannotLockSettings(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude")
	server := newServer(t)
	if err := os.Mkdir(folder()+".lock", 0700); err != nil {
		t.Fatal(err)
	}
	if err := pair(server.URL, []string{"claude"}); err == nil {
		t.Fatal("configured without a lock")
	}
	if !strings.Contains(server.all(), "DELETE connection Bearer token-claude") {
		t.Fatal("new credentials were lost without revocation")
	}
}

func TestDisconnectAfterMCPAdd(t *testing.T) {
	for _, failure := range []string{"add", "login"} {
		t.Run(failure, func(t *testing.T) {
			log := cleanupPrograms(t)
			t.Setenv("FAIL_STEP", failure)
			script := `#!/bin/sh
echo "$*" >> "$ORDER"
if [ "$2" = "$FAIL_STEP" ]; then exit 1; fi
if [ "$2" = "remove" ] && [ -f "$HOME/.federia/config.json" ]; then exit 1; fi
`
			if err := os.WriteFile(filepath.Join(filepath.Dir(log), "claude"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			server := newServer(t)
			if err := pair(server.URL, []string{"claude"}); err == nil {
				t.Fatal("expected interrupted MCP setup")
			}
			if err := disconnect(); err != nil {
				t.Fatal(err)
			}
			calls, _ := os.ReadFile(log)
			removed := strings.Contains(string(calls), "mcp logout federia") && strings.Count(string(calls), "mcp remove federia") == 2
			if removed != (failure == "login") || !strings.Contains(server.all(), "DELETE connection Bearer token-claude") {
				t.Errorf("cleanup must match successful MCP add, got %s", calls)
			}
		})
	}
}

func TestApprovalPreservesAnotherServer(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude")
	old, next := newServer(t), newServer(t)
	if err := saveConfigAtomic(config{Server: old.URL, Agents: []agent{{"claude", "old"}}}); err != nil {
		t.Fatal(err)
	}
	err := pair(next.URL, []string{"claude"})
	settings, _ := load()
	if err == nil || !strings.Contains(err.Error(), "disconnect") || next.all() != "" ||
		settings.Server != old.URL || len(settings.Agents) != 1 || settings.Agents[0].Token != "old" {
		t.Fatal("server switch overwrote an existing connection")
	}
}

func TestDisconnectLegacyPending(t *testing.T) {
	log := cleanupPrograms(t)
	server := newServer(t)
	raw := `{"server":"` + server.URL + `","pending_setup":[{"client":"claude","token":"old"}]}`
	if err := os.WriteFile(folder("config.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	err := disconnect()
	calls, _ := os.ReadFile(log)
	if err == nil || !strings.Contains(err.Error(), "MCP") || strings.Contains(string(calls), "mcp") || !strings.Contains(server.all(), "DELETE connection Bearer old") {
		t.Fatal("expected revocation and an explicit MCP warning when ownership is unknown")
	}
}

func TestDisconnectWhileMCPRuns(t *testing.T) {
	for _, step := range []string{"add", "login"} {
		t.Run(step, func(t *testing.T) {
			log := cleanupPrograms(t)
			bin := filepath.Dir(log)
			t.Setenv("SLOW_STEP", step)
			script := `#!/bin/sh
if [ "$2" = "$SLOW_STEP" ]; then
  echo wait > "$ORDER.busy"
  while [ ! -f "$ORDER.finish" ]; do /bin/sleep 0.02; done
  echo configured > "$ORDER.entry"
elif [ "$2" = remove ]; then
  /bin/rm -f "$ORDER.entry"
fi
`
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			server := newServer(t)
			result := make(chan error, 1)
			go func() { result <- pair(server.URL, []string{"claude"}) }()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(log + ".busy"); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, err := os.Stat(log + ".busy"); err != nil {
				_ = os.WriteFile(log+".finish", nil, 0600)
				t.Fatal(err)
			}
			err := disconnect()
			if err := os.WriteFile(log+".finish", nil, 0600); err != nil {
				t.Fatal(err)
			}
			if setup := <-result; err != nil || setup == nil {
				t.Fatalf("disconnect: %v, setup: %v", err, setup)
			}
			if _, err := os.Stat(log + ".entry"); !os.IsNotExist(err) {
				t.Fatal("late MCP command restored the entry")
			}
		})
	}
}

func TestDisconnectRevokesHistoricalConnections(t *testing.T) {
	log := cleanupPrograms(t)
	revoked := make(chan string, 20)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		revoked <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	savePairStoredConfig(t, pairStoredConfig{
		Server:       server.URL,
		Agents:       []agent{{"claude", "active"}},
		PendingSetup: []agent{{"claude", "pending"}},
		PendingRevoke: []agent{
			{"claude", "old-one"},
			{"claude", "active"},
			{"codex", "old-two"},
			{"codex", "old-three"},
			{"codex", "old-two"},
		},
		PendingMCP: []string{"claude", "codex"},
	})
	if err := disconnect(); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for len(revoked) > 0 {
		counts[<-revoked]++
	}
	for _, token := range []string{"active", "pending", "old-one", "old-two", "old-three"} {
		if counts["Bearer "+token] != 1 {
			t.Errorf("revocation count for %s: %d", token, counts["Bearer "+token])
		}
	}
	calls, _ := os.ReadFile(log)
	if got := strings.Count(string(calls), "mcp logout federia"); got != 2 {
		t.Errorf("client logouts: %d, want one per client\n%s", got, calls)
	}
}

func TestDisconnectBlocksPairingDuringRevocation(t *testing.T) {
	cleanupPrograms(t)
	revoking, finish := make(chan struct{}), make(chan struct{})
	revoked := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("Authorization")
		revoked <- token
		if token == "Bearer old" {
			close(revoking)
			<-finish
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	ready := agent{"claude", "pending"}
	savePairStoredConfig(t, pairStoredConfig{Server: server.URL, Agents: []agent{{"claude", "old"}}, PendingSetup: []agent{ready}, PendingMCP: []string{"claude"}})
	approval := folder(".approval-test")
	if err := os.WriteFile(approval, nil, 0600); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- disconnect() }()
	select {
	case <-revoking:
	case <-time.After(5 * time.Second):
		close(finish)
		t.Fatal("disconnect did not begin revocation")
	}
	start := time.Now()
	newAgent := pairedAgent{Provider: "claude", Token: "new", Address: server.URL + "/mcp/machine/new"}
	pairErr := savePending(server.URL, []string{"claude"}, []pairedAgent{newAgent}, approval)
	elapsed := time.Since(start)
	close(finish)
	if err := <-stopped; err != nil {
		t.Errorf("disconnect: %v", err)
	}
	if !errors.Is(pairErr, errChanged) || elapsed > 2*time.Second {
		t.Errorf("pairing during revocation returned %v after %v", pairErr, elapsed)
	}
	counts := map[string]int{}
	for len(revoked) > 0 {
		counts[<-revoked]++
	}
	if counts["Bearer new"] != 1 {
		t.Errorf("new credential was not revoked after refused pairing: %v", counts)
	}
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) {
		t.Error("disconnect left connection settings")
	}
}

func TestDisconnectBlocksPairingDuringMCPLogout(t *testing.T) {
	log := cleanupPrograms(t)
	bin := filepath.Dir(log)
	t.Setenv("LOGOUT_BUSY", log+".busy")
	t.Setenv("LOGOUT_FINISH", log+".finish")
	script := `#!/bin/sh
echo "$*" >> "$ORDER"
if [ "$1 $2" = "mcp logout" ]; then
  : > "$LOGOUT_BUSY"
  while [ ! -e "$LOGOUT_FINISH" ]; do /bin/sleep 0.02; done
fi
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	revoked := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		revoked <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	savePairStoredConfig(t, pairStoredConfig{Server: server.URL, Agents: []agent{{"claude", "old"}}, PendingMCP: []string{"claude"}})
	stopped := make(chan error, 1)
	go func() { stopped <- disconnect() }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(os.Getenv("LOGOUT_BUSY")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(os.Getenv("LOGOUT_BUSY")); err != nil {
		t.Fatal("disconnect did not begin client logout")
	}
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) {
		t.Error("client logout began before local settings were removed")
	}
	if err := os.Mkdir(folder(), 0700); err != nil {
		t.Fatal(err)
	}
	approval := folder(".approval-test")
	if err := os.WriteFile(approval, nil, 0600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	newAgent := pairedAgent{Provider: "claude", Token: "new", Address: server.URL + "/mcp/machine/new"}
	pairErr := savePending(server.URL, []string{"claude"}, []pairedAgent{newAgent}, approval)
	elapsed := time.Since(start)
	if err := os.Remove(approval); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("LOGOUT_FINISH"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("disconnect: %v", err)
	}
	if !errors.Is(pairErr, errChanged) || elapsed > 2*time.Second {
		t.Errorf("pairing during client logout returned %v after %v", pairErr, elapsed)
	}
	counts := map[string]int{}
	for len(revoked) > 0 {
		counts[<-revoked]++
	}
	if counts["Bearer new"] != 1 {
		t.Errorf("new credential was not revoked after refused pairing: %v", counts)
	}
	calls, _ := os.ReadFile(log)
	if got := strings.Count(string(calls), "mcp logout federia"); got != 1 {
		t.Errorf("client logouts: %d, want 1", got)
	}
}

func TestDisconnectPreservesConfigUntilCleanup(t *testing.T) {
	log := cleanupPrograms(t)
	var before []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		current, err := os.ReadFile(folder("config.json"))
		if err != nil {
			t.Error(err)
		}
		if !bytes.Equal(current, before) {
			t.Errorf("disconnect rewrote config before revocation:\n%s\nwant:\n%s", current, before)
		}
		if bytes.Contains(current, []byte(`"disconnecting"`)) {
			t.Error("disconnect marker was written to config.json")
		}
		if _, err := os.Stat(disconnectMarker()); err != nil {
			t.Errorf("external disconnect marker during revocation: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	settings := config{Server: server.URL, Agents: []agent{{"claude", "old"}}, PendingMCP: []string{"claude"}}
	if err := saveConfigAtomic(settings); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(folder("config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := disconnect(); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "mcp logout federia") {
		t.Error("client logout did not complete")
	}
	if _, err := os.Stat(disconnectMarker()); !os.IsNotExist(err) {
		t.Error("disconnect marker remains after cleanup and client logout")
	}
}

func TestDisconnectRecoversSnapshotBeforeDeletion(t *testing.T) {
	cleanupPrograms(t)
	server := newServer(t)
	settings := config{
		Server:        server.URL,
		Agents:        []agent{{"claude", "old"}},
		PendingRevoke: []agent{{"claude", "historic"}},
		PendingMCP:    []string{"claude"},
	}
	if err := saveConfigAtomic(settings); err != nil {
		t.Fatal(err)
	}
	marker := settings
	marker.Disconnecting = true
	if _, err := saveDisconnectMarker(marker); err != nil {
		t.Fatal(err)
	}
	if err := disconnect(); err != nil {
		t.Fatalf("snapshot recovery before config deletion: %v", err)
	}
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) {
		t.Error("recovered disconnect left connection settings")
	}
	if _, err := os.Stat(disconnectMarker()); !os.IsNotExist(err) {
		t.Error("recovered disconnect left its cleanup marker")
	}
}

func TestDisconnectRecoversMarkedConfig(t *testing.T) {
	cleanupPrograms(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	savePairStoredConfig(t, pairStoredConfig{
		Server:        server.URL,
		Agents:        []agent{{"claude", "old"}},
		PendingRevoke: []agent{{"claude", "historic"}},
		PendingMCP:    []string{"claude"},
		Disconnecting: true,
	})
	if err := disconnect(); err != nil {
		t.Fatalf("marked disconnect did not recover: %v", err)
	}
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) {
		t.Error("recovered disconnect left connection settings")
	}
}

func TestDisconnectPreservesReplacedConfig(t *testing.T) {
	log := cleanupPrograms(t)
	revoking, finish := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(revoking)
		<-finish
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	savePairStoredConfig(t, pairStoredConfig{Server: server.URL, Agents: []agent{{"claude", "old"}}, PendingMCP: []string{"claude"}})
	stopped := make(chan error, 1)
	go func() { stopped <- disconnect() }()
	select {
	case <-revoking:
	case <-time.After(5 * time.Second):
		close(finish)
		t.Fatal("disconnect did not begin revocation")
	}
	replacement := config{Server: server.URL, Agents: []agent{{"claude", "new"}}, PendingMCP: []string{"claude"}}
	if err := saveConfigAtomic(replacement); err != nil {
		t.Fatal(err)
	}
	close(finish)
	if err := <-stopped; !errors.Is(err, errChanged) {
		t.Errorf("disconnect after config replacement: %v", err)
	}
	settings, _, err := loadStrict()
	if err != nil || !slices.Equal(settings.Agents, replacement.Agents) || settings.Disconnecting {
		t.Errorf("replacement config was changed: %+v, %v", settings, err)
	}
	calls, _ := os.ReadFile(log)
	if strings.Contains(string(calls), "mcp logout") {
		t.Error("disconnect logged out a replacement client entry")
	}
}

func TestDisconnectRecoversCleanupMarker(t *testing.T) {
	cleanupPrograms(t)
	server := newServer(t)
	settings := config{
		Server:        server.URL,
		Agents:        []agent{{"claude", "old"}},
		PendingRevoke: []agent{{"claude", "historic"}},
		PendingMCP:    []string{"claude"},
		Disconnecting: true,
	}
	if err := saveConfigAtomic(settings); err != nil {
		t.Fatal(err)
	}
	if _, err := saveDisconnectMarker(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(folder("config.json")); err != nil {
		t.Fatal(err)
	}
	if err := disconnect(); err != nil {
		t.Fatalf("cleanup marker did not recover: %v", err)
	}
	if _, err := os.Stat(disconnectMarker()); !os.IsNotExist(err) {
		t.Error("completed disconnect left its cleanup marker")
	}
	if !strings.Contains(server.all(), "DELETE connection Bearer old") || !strings.Contains(server.all(), "DELETE connection Bearer historic") {
		t.Error("recovery did not revoke all saved credentials")
	}
}

func TestDisconnectSkipsPendingRevokeRewrite(t *testing.T) {
	log := cleanupPrograms(t)
	historic := agent{"claude", "historic"}
	var calls atomic.Int32
	firstStarted, secondStarted := make(chan struct{}), make(chan struct{})
	releaseFirst, releaseSecond := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer historic" {
			t.Error("unexpected credential")
		}
		switch calls.Add(1) {
		case 1:
			close(firstStarted)
			<-releaseFirst
		case 2:
			close(secondStarted)
			<-releaseSecond
		default:
			t.Error("unexpected extra revocation")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	settings := config{Server: server.URL, PendingRevoke: []agent{historic}, PendingMCP: []string{"claude"}}
	if err := saveConfigAtomic(settings); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(folder("config.json"))
	if err != nil {
		t.Fatal(err)
	}
	helperDone := make(chan struct{})
	go func() {
		revokePending(server.URL)
		close(helperDone)
	}()
	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("pending revocation did not start")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- disconnect() }()
	select {
	case <-secondStarted:
	case <-time.After(5 * time.Second):
		close(releaseFirst)
		t.Fatal("disconnect did not start its revocation")
	}
	close(releaseFirst)
	<-helperDone
	current, currentBytes, readErr := loadStrict()
	preserved := readErr == nil && slices.Contains(current.PendingRevoke, historic) && bytes.Equal(currentBytes, before)
	_, markerErr := os.Stat(disconnectMarker())
	close(releaseSecond)
	disconnectErr := <-stopped
	if !preserved {
		t.Error("pending revocation rewrote config during disconnect")
	}
	if markerErr != nil {
		t.Errorf("disconnect marker during revocation: %v", markerErr)
	}
	if disconnectErr != nil {
		t.Errorf("disconnect after pending revocation: %v", disconnectErr)
	}
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) {
		t.Error("disconnect left connection settings")
	}
	if _, err := os.Stat(disconnectMarker()); !os.IsNotExist(err) {
		t.Error("disconnect left its marker")
	}
	callsLog, _ := os.ReadFile(log)
	if got := strings.Count(string(callsLog), "mcp logout federia"); got != 1 {
		t.Errorf("client logouts: %d, want 1", got)
	}
}

func TestDisconnectRecoversMalformedSnapshot(t *testing.T) {
	cleanupPrograms(t)
	if err := os.WriteFile(folder("config.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	savePairStoredMarker(t, pairStoredConfig{Disconnecting: true, Unreadable: true})
	err := disconnect()
	if err == nil || !strings.Contains(err.Error(), "Agents") || errors.Is(err, errChanged) {
		t.Errorf("malformed snapshot recovery: %v", err)
	}
	if _, err := os.Stat(folder()); !os.IsNotExist(err) {
		t.Error("malformed settings remain after recovery")
	}
	if _, err := os.Stat(disconnectMarker()); !os.IsNotExist(err) {
		t.Error("malformed snapshot still blocks reconnection")
	}
}

func TestDisconnectPreservesConfigAfterMalformedSnapshot(t *testing.T) {
	log := cleanupPrograms(t)
	server := newServer(t)
	replacement := config{Server: server.URL, Agents: []agent{{"claude", "new"}}, PendingMCP: []string{"claude"}}
	if err := saveConfigAtomic(replacement); err != nil {
		t.Fatal(err)
	}
	savePairStoredMarker(t, pairStoredConfig{Disconnecting: true, Unreadable: true})
	if err := disconnect(); !errors.Is(err, errChanged) {
		t.Errorf("disconnect with a newer valid config: %v", err)
	}
	settings, _, err := loadStrict()
	if err != nil || !slices.Equal(settings.Agents, replacement.Agents) || settings.Server != replacement.Server {
		t.Errorf("newer valid config was changed: %+v, %v", settings, err)
	}
	calls, _ := os.ReadFile(log)
	if strings.Contains(string(calls), "mcp logout") {
		t.Error("disconnect logged out the newer client entry")
	}
	if _, err := os.Stat(disconnectMarker()); !os.IsNotExist(err) {
		t.Error("stale malformed snapshot still blocks the newer config")
	}
}

func TestLateCleanupPreservesNextPairing(t *testing.T) {
	log := cleanupPrograms(t)
	if err := saveConfigAtomic(config{Server: newServer(t).URL, Agents: []agent{{"claude", "current"}}}); err != nil {
		t.Fatal(err)
	}
	if err := cleanupLateMCP(folder(".approval-previous"), "claude"); err != nil {
		t.Fatal(err)
	}
	if calls, _ := os.ReadFile(log); len(calls) != 0 {
		t.Fatal("removed a newer connection")
	}
}

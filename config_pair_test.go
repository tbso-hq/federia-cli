package main

import (
	"encoding/json"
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

func approvalServer(t *testing.T, poll http.HandlerFunc) string {
	t.Helper()
	tempHome(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/bridge/mac-requests", func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Machine string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len([]rune(request.Machine)) > 60 || strings.TrimSpace(request.Machine) == "" {
			t.Error("invalid machine name")
		}
		fmt.Fprint(w, `{"code":"ABC-234","secret":"test"}`)
	})
	mux.HandleFunc("/v1/bridge/mac-requests/poll", poll)
	mux.HandleFunc("DELETE /v1/bridge/connection", poll)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

func TestPairRetriesTemporaryFailures(t *testing.T) {
	fakeAgents(t, "claude", "codex")
	var count atomic.Int32
	retryAt := make(chan time.Time, 1)
	server := approvalServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch count.Add(1) {
		case 1, 3:
			fmt.Fprint(w, `{"status":"pending"}`)
		case 2:
			w.WriteHeader(502)
		case 4:
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, `{"status":`)
		case 5:
			retryAt <- time.Now().Add(time.Second)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		case 6:
			if time.Now().Before(<-retryAt) {
				t.Error("polled before Retry-After elapsed")
			}
			fmt.Fprintf(w, `{"status":"connected","agents":[{"provider":"claude","token":"a","mcp_url":"http://%[1]s/mcp/machine/a"},{"provider":"codex","token":"b","mcp_url":"http://%[1]s/mcp/machine/b"}]}`, r.Host)
		default:
			w.WriteHeader(400)
		}
	})
	if err := pair(server, []string{"claude", "codex"}); err != nil {
		t.Fatal(err)
	}
	settings, _ := load()
	if len(settings.PendingSetup) != 0 || !slices.Equal(settings.Agents, []agent{{"claude", "a"}, {"codex", "b"}}) {
		t.Fatal("expected both agents")
	}
}

func TestPairRequiresCompleteAnswer(t *testing.T) {
	const first = `{"provider":"claude","token":"a","mcp_url":"SERVER/mcp/machine/a"}`
	for _, test := range []struct {
		answer string
		revoke []string
	}{
		{`{}`, nil},
		{`{"status":"unknown\u001b"}`, nil},
		{`{"status":"connected"}`, nil},
		{`{"status":"connected","agents":[` + first + `]}`, []string{"a"}},
		{`{"status":"connected","agents":[` + first + `,` + first + `]}`, []string{"a"}},
		{`{"status":"connected","agents":[` + first + `,{"provider":"codex","token":"","mcp_url":"SERVER/mcp/machine/b"}]}`, []string{"a"}},
		{`{"status":"connected","agents":[` + first + `,{"provider":"codex","token":"b","mcp_url":"https://elsewhere.example/mcp/machine/b"}]}`, []string{"a", "b"}},
		{`{"status":"connected","agents":[{"provider":"other","token":"x"},{"provider":"codex","token":"bad token"},` +
			strings.Repeat(first+",", 200) + `{"provider":"codex","token":"b"},{"provider":"codex","token":"c"}]}`, []string{"a", "b"}},
	} {
		bin := fakeAgents(t, "claude", "codex")
		var count, revoked atomic.Int32
		server := approvalServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "DELETE" {
				i := int(revoked.Add(1)) - 1
				if i >= len(test.revoke) || r.Header.Get("Authorization") != "Bearer "+test.revoke[i] {
					t.Error("unexpected credential revoked")
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			switch count.Add(1) {
			case 1:
				fmt.Fprint(w, `{"status":"pending"}`)
			case 2:
				fmt.Fprint(w, strings.ReplaceAll(test.answer, "SERVER", "http://"+r.Host))
			default:
				w.WriteHeader(400)
			}
		})
		err := pair(server, []string{"claude", "codex"})
		if _, saved := load(); err == nil || err.Error() != "unexpected answer from the server" || saved != nil || started(bin) != "" || count.Load() != 2 {
			t.Errorf("expected rejection before setup, got %v", err)
		}
		if got := int(revoked.Load()); got != len(test.revoke) {
			t.Errorf("revoked %d credentials, want %d", got, len(test.revoke))
		}
	}
}

func TestPairSavesBeforeInteractiveSetup(t *testing.T) {
	tempHome(t)
	bin := fakeAgents(t, "claude")
	if err := os.WriteFile(filepath.Join(bin, "broken"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	server := newServer(t)
	if err := saveConfigAtomic(config{Server: server.URL, Agents: []agent{{"claude", "previous"}, {"codex", "keep"}}}); err != nil {
		t.Fatal(err)
	}
	if err := pair(server.URL, []string{"claude"}); err == nil {
		t.Fatal("expected setup failure")
	}
	settings, saved := load()
	var stored struct {
		Pending []agent `json:"pending_setup"`
	}
	if json.Unmarshal(saved, &stored) != nil || !slices.Equal(settings.Agents, []agent{{"codex", "keep"}}) || !slices.Equal(stored.Pending, []agent{{"claude", "token-claude"}}) {
		t.Fatal("only the other agent should be ready after setup failure")
	}
	if err := activateAgent(server.URL, agent{"claude", "previous"}); err == nil {
		t.Fatal("activated stale credentials")
	}
	settings, _ = load()
	if len(settings.PendingSetup) != 1 || settings.PendingSetup[0].Token != "token-claude" {
		t.Fatal("lost the pending connection")
	}
}

func TestPairDeadline(t *testing.T) {
	old := pairTimeout
	defer func() { pairTimeout = old }()
	pairTimeout = 200 * time.Millisecond
	for _, wait := range []bool{false, true} {
		server := approvalServer(t, func(w http.ResponseWriter, r *http.Request) {
			if wait {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(time.Second):
					w.WriteHeader(400)
					return
				}
			}
			fmt.Fprint(w, `{"status":"pending"}`)
		})
		start := time.Now()
		err := pair(server, []string{"claude"})
		if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) > time.Second {
			t.Errorf("expected bounded pairing, got %v", err)
		}
	}
}

func TestMachineName(t *testing.T) {
	for input, want := range map[string]string{
		"  office.local":        "office",
		"   .local":             "Computer",
		"in\nvalid":             "Computer",
		strings.Repeat("a", 63): strings.Repeat("a", 60),
		strings.Repeat("é", 61): strings.Repeat("é", 60),
		strings.Repeat("💻", 31): strings.Repeat("💻", 30),
	} {
		if machineName(input) != want {
			t.Errorf("unexpected machine name for %q", input)
		}
	}
}

func TestPairStopsOnPermanentError(t *testing.T) {
	var count atomic.Int32
	server := approvalServer(t, func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) > 1 {
			fmt.Fprint(w, `{"status":"expired"}`)
			return
		}
		w.WriteHeader(404)
	})
	if err := pair(server, []string{"claude"}); err == nil || count.Load() != 1 {
		t.Fatal("expected a single poll")
	}
}

func TestPairKeepsChangesMadeDuringApproval(t *testing.T) {
	for _, change := range []string{"replace", "remove"} {
		t.Run(change, func(t *testing.T) {
			fakeAgents(t, "claude")
			server := approvalServer(t, func(w http.ResponseWriter, r *http.Request) {
				var err error
				if change == "remove" {
					err = os.Remove(folder("config.json"))
				} else {
					err = saveConfigAtomic(config{Server: "http://" + r.Host, Agents: []agent{{"codex", "new"}}})
				}
				if err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				fmt.Fprintf(w, `{"status":"connected","agents":[{"provider":"claude","token":"a","mcp_url":"http://%s/mcp/machine/a"}]}`, r.Host)
			})
			if err := saveConfigAtomic(config{Server: server, Agents: []agent{{"codex", "old"}}}); err != nil {
				t.Fatal(err)
			}
			if err := pair(server, []string{"claude"}); err != nil {
				t.Fatal(err)
			}
			want := []agent{{"claude", "a"}}
			if change == "replace" {
				want = append([]agent{{"codex", "new"}}, want...)
			}
			settings, _ := load()
			if !slices.Equal(settings.Agents, want) {
				t.Error("restored a stale connection")
			}
		})
	}
}

func TestPairStopsWhenSignInFails(t *testing.T) {
	for _, name := range []string{"claude", "codex"} {
		t.Run(name, func(t *testing.T) {
			tempHome(t)
			bin := fakeAgents(t, name)
			for _, file := range []string{"signed out", "broken"} {
				if err := os.WriteFile(filepath.Join(bin, file), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := pair(newServer(t).URL, []string{name})
			if err == nil || !strings.Contains(err.Error(), "sign in") || strings.Contains(started(bin), "mcp") {
				t.Errorf("expected setup to stop on sign-in failure, got %v", err)
			}
			settings, _ := load()
			if len(settings.Agents) != 0 {
				t.Fatal("service can start an agent before setup")
			}
			if err := run(); err == nil {
				t.Fatal("pending agent started")
			}
		})
	}
}

func TestPairHonorsDisconnectDuringSetup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX agent stand-in")
	}
	tempHome(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	script := `#!/bin/sh
if [ "$1 $2" = "mcp login" ]; then
  /bin/mv config.json during-setup.json
fi
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	err := pair(newServer(t).URL, []string{"claude"})
	data, readErr := os.ReadFile(folder("during-setup.json"))
	var during config
	if readErr != nil || json.Unmarshal(data, &during) != nil || len(during.Agents) != 0 {
		t.Fatal("agent available to the service during setup")
	}
	if _, statErr := os.Stat(folder("config.json")); err == nil || !os.IsNotExist(statErr) {
		t.Fatal("expected disconnect to cancel activation")
	}
}

func TestActivationWaitsForDisconnect(t *testing.T) {
	tempHome(t)
	fakeAgents(t) // empty PATH, including service managers
	revoking, finish := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(revoking)
		<-finish
		w.WriteHeader(204)
	}))
	defer server.Close()
	ready := agent{"claude", "pending"}
	if err := saveConfigAtomic(config{Server: server.URL, PendingSetup: []agent{ready}}); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- disconnect() }()
	select {
	case <-revoking:
	case <-time.After(5 * time.Second):
		close(finish)
		t.Fatal("disconnect did not revoke the pending connection")
	}
	attempt := make(chan error, 1)
	go func() { attempt <- activateAgent(server.URL, ready) }()
	select {
	case err := <-attempt:
		t.Errorf("activation raced with revocation: %v", err)
		attempt = nil
	case <-time.After(150 * time.Millisecond):
	}
	close(finish)
	<-stopped
	if attempt != nil && <-attempt == nil {
		t.Fatal("activated disconnected credentials")
	}
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) {
		t.Fatal("disconnected credentials remain")
	}
}

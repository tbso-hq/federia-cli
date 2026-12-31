package main

import (
	"encoding/json"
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

type pairStoredConfig struct {
	Server        string   `json:"server"`
	Agents        []agent  `json:"agents"`
	PendingSetup  []agent  `json:"pending_setup,omitempty"`
	PendingRevoke []agent  `json:"pending_revoke,omitempty"`
	PendingMCP    []string `json:"pending_mcp"`
	Disconnecting bool     `json:"disconnecting,omitempty"`
	Unreadable    bool     `json:"unreadable,omitempty"`
}

func savePairStoredConfig(t *testing.T, settings pairStoredConfig) {
	t.Helper()
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(folder("config.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func savePairStoredMarker(t *testing.T, settings pairStoredConfig) {
	t.Helper()
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disconnectMarker(), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func loadPairStoredConfig(t *testing.T) pairStoredConfig {
	t.Helper()
	data, err := os.ReadFile(folder("config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings pairStoredConfig
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestPairPendingRevokeConfigRoundTrip(t *testing.T) {
	tempHome(t)
	want := pairStoredConfig{
		Server:        "https://federia.example",
		PendingRevoke: []agent{{"claude", "old"}, {"codex", "older"}},
		Disconnecting: true,
	}
	savePairStoredConfig(t, want)
	settings, _ := load()
	if err := saveConfigAtomic(settings); err != nil {
		t.Fatal(err)
	}
	got := loadPairStoredConfig(t)
	if !slices.Equal(got.PendingRevoke, want.PendingRevoke) {
		t.Errorf("pending revocation changed during config round trip: %v", got.PendingRevoke)
	}
	if !got.Disconnecting {
		t.Error("disconnect marker was lost during config round trip")
	}
}

func TestPairSavePendingRetainsSupersededConnections(t *testing.T) {
	tempHome(t)
	const server = "https://federia.example"
	savePairStoredConfig(t, pairStoredConfig{
		Server:        server,
		Agents:        []agent{{"claude", "old-active"}, {"codex", "keep"}},
		PendingSetup:  []agent{{"claude", "old-pending"}, {"claude", "old-active"}},
		PendingRevoke: []agent{{"codex", "historic"}, {"claude", "old-active"}},
		PendingMCP:    []string{},
	})
	approval := folder(".approval-test")
	if err := os.WriteFile(approval, nil, 0600); err != nil {
		t.Fatal(err)
	}
	newAgent := pairedAgent{Provider: "claude", Token: "new", Address: server + "/mcp/machine/new"}
	if err := savePending(server, []string{"claude"}, []pairedAgent{newAgent}, approval); err != nil {
		t.Fatal(err)
	}
	settings := loadPairStoredConfig(t)
	if !slices.Equal(settings.Agents, []agent{{"codex", "keep"}}) {
		t.Errorf("active agents: %v", settings.Agents)
	}
	if !slices.Equal(settings.PendingSetup, []agent{{"claude", "new"}}) {
		t.Errorf("current setup: %v", settings.PendingSetup)
	}
	wantRevoke := []agent{{"codex", "historic"}, {"claude", "old-active"}, {"claude", "old-pending"}}
	if !slices.Equal(settings.PendingRevoke, wantRevoke) {
		t.Errorf("superseded connections: %v, want %v", settings.PendingRevoke, wantRevoke)
	}
}

func TestPairDoesNotQueueReplacementToken(t *testing.T) {
	tempHome(t)
	const server = "https://federia.example"
	savePairStoredConfig(t, pairStoredConfig{Server: server, Agents: []agent{{"claude", "same"}}})
	approval := folder(".approval-test")
	if err := os.WriteFile(approval, nil, 0600); err != nil {
		t.Fatal(err)
	}
	newAgent := pairedAgent{Provider: "claude", Token: "same", Address: server + "/mcp/machine/same"}
	if err := savePending(server, []string{"claude"}, []pairedAgent{newAgent}, approval); err != nil {
		t.Fatal(err)
	}
	settings := loadPairStoredConfig(t)
	if len(settings.PendingRevoke) != 0 || !slices.Equal(settings.PendingSetup, []agent{{"claude", "same"}}) {
		t.Errorf("replacement token entered revocation queue: %+v", settings)
	}
}

func TestPairInterruptedRetryKeepsFailedRevocation(t *testing.T) {
	tempHome(t)
	bin := fakeAgents(t, "claude")
	if err := os.WriteFile(filepath.Join(bin, "broken"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var polls, revoked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bridge/mac-requests":
			fmt.Fprint(w, `{"code":"ABC-234","secret":"test"}`)
		case "/v1/bridge/mac-requests/poll":
			token := fmt.Sprintf("token-%d", polls.Add(1))
			fmt.Fprintf(w, `{"status":"connected","agents":[{"provider":"claude","token":%q,"mcp_url":"http://%s/mcp/machine/%s"}]}`, token, r.Host, token)
		case "/v1/bridge/connection":
			if r.Header.Get("Authorization") == "Bearer token-1" {
				revoked.Add(1)
			}
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer server.Close()
	for range 2 {
		if err := pair(server.URL, []string{"claude"}); err == nil {
			t.Fatal("expected interrupted client setup")
		}
	}
	settings := loadPairStoredConfig(t)
	if !slices.Equal(settings.PendingRevoke, []agent{{"claude", "token-1"}}) || !slices.Equal(settings.PendingSetup, []agent{{"claude", "token-2"}}) {
		t.Errorf("retry lost revocation state: %+v", settings)
	}
	if revoked.Load() != 1 {
		t.Errorf("superseded token revocation attempts: %d, want 1", revoked.Load())
	}
}

func TestPairBestEffortRevocationStatuses(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusUnauthorized, http.StatusBadGateway, http.StatusOK} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			tempHome(t)
			fakeAgents(t, "claude")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/bridge/mac-requests":
					fmt.Fprint(w, `{"code":"ABC-234","secret":"test"}`)
				case "/v1/bridge/mac-requests/poll":
					fmt.Fprintf(w, `{"status":"connected","agents":[{"provider":"claude","token":"new","mcp_url":"http://%s/mcp/machine/new"}]}`, r.Host)
				case "/v1/bridge/connection":
					if r.Header.Get("Authorization") != "Bearer old" {
						t.Error("revoked the replacement token")
					}
					w.WriteHeader(status)
				}
			}))
			defer server.Close()
			savePairStoredConfig(t, pairStoredConfig{Server: server.URL, Agents: []agent{{"claude", "old"}}})
			if err := pair(server.URL, []string{"claude"}); err != nil {
				t.Fatalf("best-effort revocation failed the connection: %v", err)
			}
			settings := loadPairStoredConfig(t)
			retained := status == http.StatusBadGateway || status == http.StatusOK
			if retained && !slices.Equal(settings.PendingRevoke, []agent{{"claude", "old"}}) {
				t.Errorf("unconfirmed revocation was not retained: %+v", settings)
			}
			if !retained && len(settings.PendingRevoke) != 0 {
				t.Errorf("confirmed revocation remains queued: %+v", settings)
			}
			if !slices.Equal(settings.Agents, []agent{{"claude", "new"}}) {
				t.Errorf("replacement agent: %v", settings.Agents)
			}
		})
	}
}

func TestPairRevokeConnectionStatus(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusUnauthorized, http.StatusBadGateway, http.StatusOK} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			err := revokeConnection(server.URL, agent{"claude", "token"})
			confirmed := status == http.StatusNoContent || status == http.StatusUnauthorized
			if (err == nil) != confirmed {
				t.Errorf("status %d produced %v", status, err)
			}
		})
	}
}

func TestPairSetupRefusesDisconnectMarker(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude")
	const server = "https://federia.example"
	ready := agent{"claude", "pending"}
	savePairStoredConfig(t, pairStoredConfig{Server: server, PendingSetup: []agent{ready}, PendingMCP: []string{}, Disconnecting: true})
	if err := prepareMCP(server, ready); !errors.Is(err, errChanged) {
		t.Errorf("prepare during disconnect: %v", err)
	}
	if err := rememberMCP(server, ready); !errors.Is(err, errChanged) {
		t.Errorf("remember during disconnect: %v", err)
	}
	if err := activateAgent(server, ready); !errors.Is(err, errChanged) {
		t.Errorf("activation during disconnect: %v", err)
	}
	settings := loadPairStoredConfig(t)
	if !slices.Equal(settings.PendingSetup, []agent{ready}) || len(settings.Agents) != 0 {
		t.Errorf("setup changed during disconnect: %+v", settings)
	}
}

func TestPairConcurrentConnectRevokesLoser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX agent stand-in")
	}
	tempHome(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("PAIR_ONCE", filepath.Join(bin, "once"))
	t.Setenv("PAIR_BUSY", filepath.Join(bin, "busy"))
	t.Setenv("PAIR_FINISH", filepath.Join(bin, "finish"))
	script := `#!/bin/sh
if [ "$1 $2" = "mcp login" ] && [ ! -e "$PAIR_ONCE" ]; then
  : > "$PAIR_ONCE"
  : > "$PAIR_BUSY"
  while [ ! -e "$PAIR_FINISH" ]; do /bin/sleep 0.02; done
fi
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var issued atomic.Int32
	revoked := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bridge/mac-requests":
			fmt.Fprintf(w, `{"code":"ABC-234","secret":"%d"}`, issued.Add(1))
		case "/v1/bridge/mac-requests/poll":
			var request struct{ Secret string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			token := "token-" + request.Secret
			fmt.Fprintf(w, `{"status":"connected","agents":[{"provider":"claude","token":%q,"mcp_url":"http://%s/mcp/machine/%s"}]}`, token, r.Host, token)
		case "/v1/bridge/connection":
			revoked <- r.Header.Get("Authorization")
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	first := make(chan error, 1)
	go func() { first <- pair(server.URL, []string{"claude"}) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(os.Getenv("PAIR_BUSY")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(os.Getenv("PAIR_BUSY")); err != nil {
		t.Fatal("first connection did not reach client login")
	}
	second := make(chan error, 1)
	go func() { second <- pair(server.URL, []string{"claude"}) }()
	select {
	case err := <-second:
		if err != nil {
			t.Errorf("second connection: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second connection remained blocked")
	}
	if err := os.WriteFile(os.Getenv("PAIR_FINISH"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err == nil {
		t.Error("superseded connection completed activation")
	}
	settings := loadPairStoredConfig(t)
	if !slices.Equal(settings.Agents, []agent{{"claude", "token-2"}}) || len(settings.PendingSetup) != 0 || len(settings.PendingRevoke) != 0 {
		t.Errorf("concurrent connection state: %+v", settings)
	}
	counts := map[string]int{}
	for len(revoked) > 0 {
		counts[<-revoked]++
	}
	if counts["Bearer token-1"] != 1 || counts["Bearer token-2"] != 0 {
		t.Errorf("revoked credentials: %v", counts)
	}
}

func TestPairRefusalRevocationReleasesSettingsLock(t *testing.T) {
	for _, refusal := range []string{"missing approval", "disconnect marker", "different server"} {
		t.Run(refusal, func(t *testing.T) {
			tempHome(t)
			started, release := make(chan struct{}), make(chan struct{})
			revoked := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-release
				revoked <- r.Header.Get("Authorization")
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			approval := folder(".approval-test")
			switch refusal {
			case "missing approval":
				if err := saveConfigAtomic(config{Server: server.URL}); err != nil {
					t.Fatal(err)
				}
			case "disconnect marker":
				if err := saveConfigAtomic(config{Server: server.URL}); err != nil {
					t.Fatal(err)
				}
				if _, err := saveDisconnectMarker(config{Server: server.URL, Disconnecting: true}); err != nil {
					t.Fatal(err)
				}
			case "different server":
				if err := saveConfigAtomic(config{Server: "https://other.example", Agents: []agent{{"claude", "old"}}}); err != nil {
					t.Fatal(err)
				}
			}
			if refusal != "missing approval" {
				if err := os.WriteFile(approval, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			newAgent := pairedAgent{Provider: "claude", Token: "new", Address: server.URL + "/mcp/machine/new"}
			result := make(chan error, 1)
			go func() { result <- savePending(server.URL, []string{"claude"}, []pairedAgent{newAgent}, approval) }()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("refusal did not start credential revocation")
			}
			start := time.Now()
			lock, lockErr := lockSettings()
			elapsed := time.Since(start)
			if lock != nil {
				_ = lock.Close()
			}
			close(release)
			err := <-result
			if lockErr != nil || elapsed > 2*time.Second {
				t.Errorf("settings lock during refusal revocation: %v after %v", lockErr, elapsed)
			}
			if token := <-revoked; token != "Bearer new" {
				t.Errorf("revoked credential: %q", token)
			}
			if refusal == "different server" {
				if err == nil || !strings.Contains(err.Error(), "already connected to another server") {
					t.Errorf("original pairing error: %v", err)
				}
			} else if !errors.Is(err, errChanged) {
				t.Errorf("original refusal error: %v", err)
			}
		})
	}
}

func TestPairRefusesExternalMarkerWithoutConfig(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude")
	server := newServer(t)
	if _, err := saveDisconnectMarker(config{Server: server.URL, Disconnecting: true}); err != nil {
		t.Fatal(err)
	}
	if err := pair(server.URL, []string{"claude"}); !errors.Is(err, errChanged) {
		t.Errorf("pairing with only an external marker: %v", err)
	}
	if calls := server.all(); calls != "" {
		t.Errorf("pairing contacted the server before refusing the marker:\n%s", calls)
	}
}

func TestDisconnectRejectsActivationDuringRevocation(t *testing.T) {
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
		if !errors.Is(err, errChanged) {
			t.Errorf("activation during revocation: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(finish)
		<-stopped
		t.Fatal("activation remained blocked on network revocation")
	}
	close(finish)
	<-stopped
	if _, err := os.Stat(folder("config.json")); !os.IsNotExist(err) {
		t.Fatal("disconnected credentials remain")
	}
}

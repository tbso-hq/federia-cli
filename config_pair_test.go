package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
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
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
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

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWakeCapacity(t *testing.T) {
	// Each Codex wake starts four copies of the race-instrumented test binary.
	// Keep race detection, but skip their exit sleeps within the test deadline.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	tempHome(t)
	fakeAgents(t, "claude", "codex")
	fakeApp(t, fmt.Sprintf(prompt, testTask))
	claudeSession(t, "Federia - Studio", "session_123", time.Now().Add(time.Minute))
	for _, name := range []string{"claude", "codex"} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if strings.HasSuffix(r.URL.Path, "/failed") {
					t.Errorf("stand-in failed to start: %s", r.URL.Path)
				}
				if strings.Contains(r.URL.Path, "deliveries/5/") {
					t.Errorf("fifth delivery touched: %s", r.URL.Path)
				}
				if strings.HasSuffix(r.URL.Path, "/deliveries") {
					fmt.Fprint(w, `{"deliveries":[`)
					for i := 1; i <= 5; i++ {
						if i > 1 {
							fmt.Fprint(w, ",")
						}
						fmt.Fprintf(w, `{"delivery_id":"%d","task_id":"%s"}`, i, testTask)
					}
					fmt.Fprint(w, "]}")
				} else {
					fmt.Fprint(w, `{"space_name":"Studio"}`)
				}
			}))
			defer server.Close()
			poll := func() {
				t.Helper()
				if err := (agent{name, "secret"}).poll(server.URL); err != nil && !errors.Is(err, errCapacityFull) {
					t.Fatal(err)
				}
			}
			poll()
			poll()
			if requests.Load() != 13 {
				t.Fatalf("expected one poll and four wakes, got %v", requests.Load())
			}
			entries, err := os.ReadDir(folder(name + "-wakes"))
			if err != nil || len(entries) != 4 {
				t.Fatalf("persisted wakes: %v %v", entries, err)
			}
			first := entries[0].Name()
			if name == "codex" {
				then := time.Now().Add(-time.Minute)
				if err := os.Chtimes(folder("codex-wakes", first), then, then); err != nil {
					t.Fatal(err)
				}
			} else {
				dir := folder("tasks", first)
				path := filepath.Join(filepath.Dir(folder()), ".claude", "sessions", "late.json")
				if err := writeFile(path, fmt.Sprintf(`{"cwd":%q,"pid":%d}`, dir, os.Getpid())); err != nil {
					t.Fatal(err)
				}
				poll()
				if requests.Load() != 13 || sessionPID(dir) != os.Getpid() {
					t.Fatal("late session not tracked")
				}
				if err := os.WriteFile(dir+".pid", []byte("2147483647\n"), 0600); err != nil {
					t.Fatal(err)
				}
				cleanTaskFolders(false)
			}
			poll()
			if requests.Load() != 17 {
				t.Fatalf("expected just one free place: %v", requests.Load())
			}
		})
	}
}

func TestWakeCapacityNoProcess(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude", "codex")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, name := range []string{"claude", "codex"} {
		if err := start(ctx, name, "Studio", "task"); err == nil {
			t.Fatal("unexpected launch")
		}
		if entries, _ := os.ReadDir(folder(name + "-wakes")); len(entries) > 0 {
			t.Errorf("%s counted a launch that never started", name)
		}
	}
}

func TestWakeCapacityRejectsDuplicatePollers(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude")
	server := newServer(t)
	server.deliveries = 0
	if err := saveConfigAtomic(config{Server: server.URL, Path: os.Getenv("PATH"), Agents: []agent{{"claude", "one"}, {"claude", "two"}}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		if err == nil || server.all() != "" {
			t.Fatal("invalid configuration reached server")
		}
	case <-time.After(time.Second):
		_ = forget()
		<-done
		t.Fatal("duplicate pollers started")
	}
}

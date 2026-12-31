package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestListenerRestartsForRetainedAgent(t *testing.T) {
	tempHome(t)
	bin := fakeAgents(t, "claude", "codex")
	server := newServer(t)
	if err := saveConfigAtomic(config{Server: server.URL, Path: bin, Agents: []agent{{"claude", "keep"}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "broken"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := restartListener
	defer func() { restartListener = old }()
	var starts []config
	restartListener = func() error {
		settings, _ := load()
		starts = append(starts, settings)
		return nil
	}
	if err := pair(server.URL, []string{"codex"}); err == nil {
		t.Fatal("expected cancelled setup")
	}
	if len(starts) != 1 || len(starts[0].Agents) != 1 || starts[0].Agents[0].Token != "keep" {
		t.Fatal("retained listener did not restart")
	}
	if err := os.Remove(filepath.Join(bin, "broken")); err != nil {
		t.Fatal(err)
	}
	if err := pair(server.URL, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	if len(starts) < 2 || len(starts[len(starts)-1].Agents) != 2 {
		t.Fatal("new agent was not included after setup")
	}
}

func TestBackgroundListenerWaitsForPreviousInstance(t *testing.T) {
	if os.Getenv("TEST_BACKGROUND_INSTANCE") != "" {
		if err := os.WriteFile(folder("starting"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		// Another pairing completes during cleanup. Its replacement gives up
		// waiting for our lock, so this instance must use the new credentials.
		cleanBeforeRun = func() {
			settings, _ := load()
			if len(settings.Agents) != 1 || settings.Agents[0].Token != "intermediate" {
				t.Fatal("cleanup started too early")
			}
			settings.Agents[0].Token = "current"
			if err := saveConfigAtomic(settings); err != nil {
				t.Fatal(err)
			}
			if err := runBackground(); err != nil {
				t.Fatal(err)
			}
		}
		if err := runBackground(); err != nil {
			t.Fatal(err)
		}
		return
	}
	tempHome(t)
	bin := fakeAgents(t, "claude")
	server := newServer(t)
	server.deliveries = 0
	settings := config{Server: server.URL, Path: bin, Agents: []agent{{"claude", "old"}}}
	if err := saveConfigAtomic(settings); err != nil {
		t.Fatal(err)
	}
	lock, err := lockRun(folder("run.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	t.Setenv("TEST_BACKGROUND_INSTANCE", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBackgroundListenerWaitsForPreviousInstance$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	for {
		if _, err := os.Stat(folder("starting")); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("background listener did not start")
		}
		time.Sleep(pollPause)
	}
	time.Sleep(100 * time.Millisecond)
	settings.Agents[0].Token = "intermediate"
	if err := saveConfigAtomic(settings); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	for !strings.Contains(server.all(), "deliveries Bearer current") {
		if ctx.Err() != nil || strings.Contains(server.all(), "Bearer old") || strings.Contains(server.all(), "Bearer intermediate") {
			t.Fatal("expected a listener with the latest settings")
		}
		time.Sleep(pollPause)
	}
}

func TestLateBackgroundListenerLeavesRunningProcessAlone(t *testing.T) {
	tempHome(t)
	if err := saveConfigAtomic(config{Agents: []agent{{"claude", "current"}}}); err != nil {
		t.Fatal(err)
	}
	lock, err := lockRun(folder("run.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := runBackground(); err != nil {
		t.Fatal(err)
	}
}

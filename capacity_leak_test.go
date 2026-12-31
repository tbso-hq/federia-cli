package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFailedClaudeLaunchesRecoverPolling(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	tempHome(t)
	bin := fakeAgents(t, "claude")
	server := newServer(t)
	server.deliveries = 4
	broken := filepath.Join(bin, "broken")
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a := agent{"claude", "secret"}
	for range 4 {
		if err := a.poll(server.URL); err != nil {
			t.Fatalf("failed launch poll: %v", err)
		}
	}
	if got := strings.Count(started(bin), "claude --bg "); got != 4 {
		t.Fatalf("spawned launches = %d, want 4", got)
	}

	cleanTaskFolders(false)
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	before := capLeakDeliveryCount(server.all())
	for range 2 {
		if err := a.poll(server.URL); err != nil {
			t.Errorf("poll after failure cleared: %v", err)
		}
	}
	if after := capLeakDeliveryCount(server.all()); after != before+2 {
		t.Errorf("delivery polls after recovery = %d, want %d", after, before+2)
	}
	entries, err := os.ReadDir(folder("claude-wakes"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("failed launches left %d capacity markers", len(entries))
	}
}

func TestFailedClaudeProcessReclaimsOnlyItsMarker(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	tempHome(t)
	bin := fakeAgents(t, "claude")
	failedDir, err := newTaskFolder()
	if err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(bin, "broken")
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := output(t.Context(), failedDir, "claude", claudeArguments("Capacity", "message")...); err == nil {
		t.Fatal("failed process returned no error")
	}
	if _, err := os.Lstat(folder("claude-wakes", filepath.Base(failedDir))); !os.IsNotExist(err) {
		t.Errorf("failed process marker remains: %v", err)
	}

	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	liveDir, err := newTaskFolder()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := output(t.Context(), liveDir, "claude", claudeArguments("Capacity", "message")...); err != nil {
		t.Fatal(err)
	}
	trackSession(liveDir, os.Getpid())
	a := agent{"claude", "secret"}
	if ok, err := a.available(); err != nil || !ok {
		t.Fatalf("available with one live session = %v, %v", ok, err)
	}
	if _, err := os.Lstat(folder("claude-wakes", filepath.Base(liveDir))); err != nil {
		t.Errorf("live session marker was removed: %v", err)
	}
}

func TestCapacityLiveSessionsBlockStarts(t *testing.T) {
	tempHome(t)
	bin := fakeAgents(t, "claude")
	server := newServer(t)
	dirs := make([]string, 4)
	for i := range dirs {
		dir, err := newTaskFolder()
		if err != nil {
			t.Fatal(err)
		}
		if err := recordStart("claude", dir); err != nil {
			t.Fatal(err)
		}
		dirs[i] = dir
		if i < 3 {
			trackSession(dir, os.Getpid())
			continue
		}
		session := fmt.Sprintf(`{"cwd":%q,"pid":%d}`, dir, os.Getpid())
		path := filepath.Join(filepath.Dir(folder()), ".claude", "sessions", "capacity-live.json")
		if err := writeFile(path, session); err != nil {
			t.Fatal(err)
		}
	}

	a := agent{"claude", "secret"}
	if ok, err := a.available(); err != nil || ok {
		t.Fatalf("available with four live sessions = %v, %v", ok, err)
	}
	if got := sessionPID(dirs[3]); got != os.Getpid() {
		t.Fatalf("matched session PID = %d, want %d", got, os.Getpid())
	}
	if err := a.poll(server.URL); err == nil {
		t.Error("saturated poll returned nil")
	}
	if got := capLeakDeliveryCount(server.all()); got != 0 {
		t.Errorf("saturated poll made %d delivery requests", got)
	}
	if got := started(bin); got != "" {
		t.Errorf("saturated poll started an agent:\n%s", got)
	}
	for _, dir := range dirs {
		if _, err := os.Lstat(folder("claude-wakes", filepath.Base(dir))); err != nil {
			t.Errorf("live marker removed: %v", err)
		}
	}

	if err := os.WriteFile(dirs[3]+".pid", []byte("2147483647\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.available(); err != nil || !ok {
		t.Fatalf("available after one session finished = %v, %v", ok, err)
	}
	if _, err := os.Lstat(folder("claude-wakes", filepath.Base(dirs[3]))); !os.IsNotExist(err) {
		t.Errorf("finished session marker remains: %v", err)
	}
	for _, dir := range dirs[:3] {
		if _, err := os.Lstat(folder("claude-wakes", filepath.Base(dir))); err != nil {
			t.Errorf("remaining live marker removed: %v", err)
		}
	}
}

func TestCapacityWaitLogsSaturationAndRecovers(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude")
	server := newServer(t)
	server.deliveries = 0
	dirs := make([]string, 4)
	for i := range dirs {
		dir, err := newTaskFolder()
		if err != nil {
			t.Fatal(err)
		}
		if err := recordStart("claude", dir); err != nil {
			t.Fatal(err)
		}
		trackSession(dir, os.Getpid())
		dirs[i] = dir
	}

	var notes capLeakLog
	command := exec.Command(os.Args[0], "-test.run=^TestCapacityWaitHelper$")
	command.Env = append(os.Environ(), "CAP_LEAK_WAIT_HELPER=1", "CAP_LEAK_WAIT_SERVER="+server.URL)
	command.Stdout, command.Stderr = &notes, &notes
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	}()
	capLeakWait(t, "the saturation log", func() bool {
		return strings.Contains(notes.String(), "capacity full")
	})
	if got := capLeakDeliveryCount(server.all()); got != 0 {
		t.Fatalf("saturated waiter made %d delivery requests", got)
	}
	time.Sleep(100 * time.Millisecond)
	if got := strings.Count(notes.String(), "capacity full"); got != 1 {
		t.Errorf("saturation logs = %d, want one per transition", got)
	}

	if err := os.WriteFile(dirs[0]+".pid", []byte("2147483647\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	capLeakWait(t, "delivery polling after recovery", func() bool {
		return capLeakDeliveryCount(server.all()) > 0
	})
	capLeakWait(t, "the recovery log", func() bool {
		return strings.Contains(notes.String(), "capacity available")
	})

	extra, err := newTaskFolder()
	if err != nil {
		t.Fatal(err)
	}
	if err := recordStart("claude", extra); err != nil {
		t.Fatal(err)
	}
	trackSession(extra, os.Getpid())
	capLeakWait(t, "a new saturation transition", func() bool {
		return strings.Count(notes.String(), "capacity full") == 2
	})
}

func TestCapacityWaitHelper(t *testing.T) {
	if os.Getenv("CAP_LEAK_WAIT_HELPER") == "" {
		return
	}
	(agent{"claude", "secret"}).wait(os.Getenv("CAP_LEAK_WAIT_SERVER"))
}

type capLeakLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *capLeakLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *capLeakLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func capLeakDeliveryCount(calls string) int {
	return strings.Count(calls, "GET deliveries ")
}

func capLeakWait(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

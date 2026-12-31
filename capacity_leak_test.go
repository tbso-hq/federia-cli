package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

func TestCapacityWaitDelayKeepsLiveMarker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX launcher")
	}
	tempHome(t)
	bin := t.TempDir()
	launcher := "#!/bin/sh\n/bin/sleep 2 &\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	dir, err := newTaskFolder()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := output(t.Context(), dir, "claude", claudeArguments("Capacity", "message")...); !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("launch error = %v, want exec.ErrWaitDelay", err)
	}
	if _, err := os.Lstat(folder("claude-wakes", filepath.Base(dir))); err != nil {
		t.Fatalf("marker for launcher with live output was removed: %v", err)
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
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	tempHome(t)
	bin := fakeAgents(t, "claude")
	var deliveryRequests, dispatched atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1/bridge/")
		switch path {
		case "ready":
			w.WriteHeader(http.StatusNoContent)
		case "deliveries":
			if deliveryRequests.Add(1) == 1 {
				fmt.Fprintf(w, `{"deliveries":[{"delivery_id":"1","task_id":%q},{"delivery_id":"2","task_id":%q}]}`, testTask, testTask)
			} else {
				fmt.Fprint(w, `{"deliveries":[]}`)
			}
		case "deliveries/1/receipt":
			w.WriteHeader(http.StatusNoContent)
		case "deliveries/1/wake":
			fmt.Fprint(w, `{"space_name":"Studio"}`)
		case "deliveries/1/dispatched":
			dispatched.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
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
	if got := deliveryRequests.Load(); got != 0 {
		t.Fatalf("saturated waiter made %d delivery requests", got)
	}
	time.Sleep(700 * time.Millisecond)
	if got := strings.Count(notes.String(), "capacity full"); got != 1 {
		t.Errorf("saturation logs = %d, want one per transition", got)
	}

	if err := os.WriteFile(dirs[0]+".pid", []byte("2147483647\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	capLeakWait(t, "a delivery started after recovery", func() bool {
		return dispatched.Load() == 1
	})
	capLeakWait(t, "recovery followed by delivery-driven saturation", func() bool {
		text := notes.String()
		return strings.Count(text, "capacity available") == 1 && strings.Count(text, "capacity full") == 2
	})
	text := notes.String()
	if recovered, full := strings.Index(text, "capacity available"), strings.LastIndex(text, "capacity full"); recovered < 0 || full < recovered {
		t.Errorf("recovery and new saturation logged out of order:\n%s", text)
	}
	if got := deliveryRequests.Load(); got != 1 {
		t.Errorf("delivery requests = %d, want 1", got)
	}
	if got := strings.Count(started(bin), "claude --bg "); got != 1 {
		t.Errorf("started deliveries = %d, want 1", got)
	}
	if entries, err := os.ReadDir(folder("claude-wakes")); err != nil || len(entries) != 4 {
		t.Errorf("capacity markers after delivery = %d, %v; want 4", len(entries), err)
	}

	if err := os.WriteFile(dirs[1]+".pid", []byte("2147483647\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	capLeakWaitWithin(t, "recovery with backoff reset to pollPause", 250*time.Millisecond, func() bool {
		return deliveryRequests.Load() == 2 && strings.Count(notes.String(), "capacity available") == 2
	})
	if got := strings.Count(notes.String(), "capacity full"); got != 2 {
		t.Errorf("saturation logs after second recovery = %d, want 2", got)
	}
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
	capLeakWaitWithin(t, what, 5*time.Second, condition)
}

func capLeakWaitWithin(t *testing.T, what string, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

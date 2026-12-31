package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	mathrand "math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// The whole message an agent receives. The task ID is its only variable part, so nothing written by
// someone else reaches your agent through this program. get_task comes first: Federia never sends a taken task again.
const prompt = `Federia woke you for task %s. On the MCP server "federia", call get_task with this task_id to take the task, ` +
	`and do what it asks, verifying the result before you submit it. ` +
	`For Federia, use only that server. Follow your user's permissions and Federia's confirmation rules. ` +
	`When the result is ready, call complete_task with it: that submits the result and can complete the task immediately, without another approval card, when the Space's sharing settings allow automatic submission. ` +
	`Before you send or publish anything else, including in Federia, show it to your user and wait for their agreement. ` +
	`If you need your user's answer or agreement, ask here with your question tool, and write the question in your reply too.`

var (
	taskID  = regexp.MustCompile(`^(task-[2-9b-df-hjkmnp-tv-xz]{6}|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12})$`) // no vowel, so no word
	number  = regexp.MustCompile(`^[0-9]{1,18}$`)
	link    = regexp.MustCompile(`^session_[A-Za-z0-9]+$`)
	unusual = regexp.MustCompile(`[^\p{L}\p{N} .,'&()-]+`)

	pollPause  = 2 * time.Second
	longPause  = 2 * time.Minute
	patience   = 20 * time.Second
	startLimit = 35 * time.Second // the server waits 60 s for the outcome of a wake
	showLimit  = 15 * time.Second
	nameLimit  = 5 * time.Second
)

// start opens a new conversation for one message, in a fresh folder, with the rights you give the agent every day:
// it asks you in its app before anything you have not allowed. The title only names the conversation.
func start(limit context.Context, client, title, message string) error {
	if !signedIn(client) { // Claude Code would open a conversation that can do nothing
		return errors.New("signed out")
	}
	dir, err := newTaskFolder()
	if err != nil {
		return err
	}
	if client == "claude" {
		since := time.Now()
		defer func() {
			if _, err := os.Lstat(folder("claude-wakes", filepath.Base(dir))); err == nil && sessionPID(dir) == 0 {
				log.Printf("claude: waiting for a session PID for %s, keeping its place", dir)
			}
		}()
		if _, err := output(limit, dir, "claude", claudeArguments(title, message)...); err != nil {
			return err
		}
		return showClaude(dir, title, since)
	}
	// Codex creates the conversation, then the ChatGPT app runs the message, where you can see it and answer.
	// This first turn does not start your notify program, which macOS would ask you to let federia control. It does not
	// call Federia either: Codex keeps the app's sign-in apart, so the call would be refused.
	events, err := output(limit, dir, "codex", "exec", "-c", "notify=[]", "-c", "mcp_servers.federia.enabled=false", "--skip-git-repo-check", "--json", "--", "Reply OK")
	if err != nil {
		return err
	}
	id := codexThread(events)
	if id == "" {
		return errors.New("codex created no conversation")
	}
	if _, err := output(limit, dir, "codex", "queue", "--thread", id, "--message", message); err != nil {
		return err
	}
	if err := nameCodex(limit, dir, id, title); err != nil { // the task matters more than its name
		log.Printf("codex: could not name the conversation: %v", err)
	}
	if err := openLink("codex://threads/wake/" + id); err != nil {
		return fmt.Errorf("%w: %w", errApp, err)
	}
	file := filepath.Join(filepath.Dir(folder()), ".codex", "sessions", "*", "*", "*", "*"+id+".jsonl")
	for limit.Err() == nil {
		found, _ := filepath.Glob(file)
		for _, path := range found {
			if codexStarted(path, id, message) {
				return nil
			}
		}
		time.Sleep(pollPause / 4)
	}
	return errApp
}

func codexThread(events []byte) string {
	for line := range bytes.Lines(events) {
		var event struct {
			Type string
			ID   string `json:"thread_id"`
		}
		if json.Unmarshal(line, &event) == nil && event.Type == "thread.started" && regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`).MatchString(event.ID) {
			return event.ID
		}
	}
	return ""
}

// A queued message alone is insufficient. Codex records task_started before the
// user input for that turn. The creation turn ends before we queue the wake.
func codexStarted(path, id, message string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 4<<20)
	active := false
	for lines.Scan() {
		var event struct {
			Type    string
			Payload struct {
				Type, ID, Role string
				TurnID         string `json:"turn_id"`
				Content        []struct{ Type, Text string }
			}
		}
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			return false
		}
		data := event.Payload
		switch event.Type {
		case "session_meta":
			if data.ID != id {
				return false
			}
			active = false
		case "event_msg":
			switch data.Type {
			case "task_started":
				active = data.TurnID != ""
			case "task_complete", "turn_aborted":
				active = false
			}
		case "response_item":
			if active && data.Type == "message" && data.Role == "user" {
				for _, part := range data.Content {
					if part.Type == "input_text" && part.Text == message {
						return true
					}
				}
			}
		}
	}
	return false
}

// nameCodex names the conversation, which the app would call "Reply OK to..." after its first message. No codex command
// does it: its app server does, and stops when its input closes.
func nameCodex(limit context.Context, dir, id, title string) (err error) {
	limit, cancel := context.WithTimeout(limit, nameLimit)
	defer cancel()
	command := exec.CommandContext(limit, engine("codex"), "app-server")
	var details bytes.Buffer
	command.Dir, command.WaitDelay, command.Stderr = dir, time.Second, &details
	in, err := command.StdinPipe()
	if err != nil {
		return err
	}
	out, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	defer func() {
		_ = in.Close()
		if end := command.Wait(); err != nil {
			err = fmt.Errorf("%w, %v\n%s", err, end, details.Bytes()[max(0, details.Len()-1000):])
		}
	}()
	ask, answers := json.NewEncoder(in), json.NewDecoder(out)
	request := func(id int, method string, params any) error {
		if err := ask.Encode(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			return err
		}
		for {
			var answer struct {
				ID    int
				Error json.RawMessage
			}
			if err := answers.Decode(&answer); err != nil {
				return cmp.Or(limit.Err(), err)
			}
			if answer.ID != id { // notifications can arrive between replies
				continue
			}
			if answer.Error != nil {
				return fmt.Errorf("%s", answer.Error)
			}
			return nil
		}
	}
	info := map[string]string{"name": "federia-cli", "version": version()}
	if err := request(1, "initialize", map[string]any{"clientInfo": info}); err != nil {
		return err
	}
	if err := ask.Encode(map[string]string{"method": "initialized"}); err != nil {
		return err
	}
	return request(2, "thread/name/set", map[string]string{"threadId": id, "name": title})
}

// claudeArguments starts Claude Code in the background, with Remote Control: that is what lets your Claude app
// show the conversation and its questions. Only taking a task and submitting a result are allowed in advance.
func claudeArguments(title, message string) []string {
	return []string{"--bg", "--name", title, "--setting-sources", "user", "--remote-control", title, "--allowedTools", "mcp__federia__get_task,mcp__federia__complete_task", "--", message}
}

// showClaude opens the conversation in your Claude app. Claude Code writes its address in a file per running session.
func showClaude(dir, title string, since time.Time) error {
	for end := time.Now().Add(showLimit); time.Now().Before(end); time.Sleep(pollPause / 4) {
		files, _ := filepath.Glob(filepath.Join(filepath.Dir(folder()), ".claude", "sessions", "*.json"))
		for _, file := range files {
			var session struct {
				PID             int
				Cwd             string
				Name            string
				StartedAt       int64
				BridgeSessionID string
			}
			text, _ := os.ReadFile(file)
			if json.Unmarshal(text, &session) != nil {
				continue
			}
			if session.Name != title || session.StartedAt < since.UnixMilli() || (session.Cwd != "" && !sameTaskFolder(dir, session.Cwd)) {
				continue
			}
			if session.Cwd != "" {
				trackSession(dir, session.PID)
			}
			if link.MatchString(session.BridgeSessionID) {
				if openLink("claude://claude.ai/code/"+session.BridgeSessionID) == nil {
					return nil
				}
			}
		}
	}
	return errHidden
}

// Keep draining the child process even when its output exceeds the capture limit.
type capture struct {
	data  []byte
	limit int
}

func (c *capture) Write(p []byte) (int, error) {
	c.data = append(c.data, p[:min(len(p), c.limit-len(c.data))]...)
	return len(p), nil
}

func output(limit context.Context, dir, client string, args ...string) ([]byte, error) {
	command := exec.CommandContext(limit, engine(client), args...)
	command.Dir = dir
	command.WaitDelay = time.Second
	stdout, stderr := capture{limit: 1 << 20}, capture{limit: 1000}
	command.Stdout, command.Stderr = &stdout, &stderr
	launch := args[0] == "--bg" || args[0] == "exec"
	if launch {
		if err := recordStart(client, dir); err != nil {
			return nil, err
		}
	}
	if err := command.Run(); err != nil {
		if launch && !errors.Is(err, exec.ErrWaitDelay) {
			_ = os.Remove(folder(client+"-wakes", filepath.Base(dir)))
		}
		details := stderr.data
		if len(details) == 0 {
			details = stdout.data[max(0, len(stdout.data)-stderr.limit):]
		}
		cause := cmp.Or(limit.Err(), err)
		if client == "claude" && launch && bytes.Contains(details, []byte("Workspace not trusted")) {
			return nil, fmt.Errorf("Workspace not trusted. Run federia setup-claude in a terminal to review %s, then request another wake (%w)", folder("tasks"), cause)
		}
		return nil, fmt.Errorf("%w\n%s", cause, details)
	}
	return stdout.data, nil
}

// openLink gives a link to the app that handles it. On macOS, only a web page takes the focus.
var openLink = func(address string) error {
	switch runtime.GOOS {
	case "darwin":
		if strings.HasPrefix(address, "http") {
			return runBounded("open", address)
		}
		return runBounded("open", "-g", address)
	case "windows":
		return runBounded("rundll32", "url.dll,FileProtocolHandler", address)
	}
	return runBounded("xdg-open", address)
}

var errBusy = errors.New("connection settings are busy, try again")
var errRunning = errors.New("federia run is already running. Stop the background service before running it here")
var errCapacityFull = errors.New("capacity full: four sessions are still active")

func lockRun(path string) (*os.File, error) {
	file, err := tryLock(path)
	if errors.Is(err, errBusy) {
		return nil, errRunning
	}
	return file, err
}

// Windows has no supervisor. Allow the previous listener time to notice the
// change and exit. Another replacement may already have taken over.
func runBackground() error {
	deadline := time.Now().Add(3*pollPause + time.Second)
	for {
		err := run()
		if !errors.Is(err, errRunning) {
			return err
		}
		if time.Now().After(deadline) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

var cleanBeforeRun = func() { cleanTaskFolders(false) }

func run() error {
	if err := checkFolder(); err != nil {
		return errors.New("not connected yet, run: federia connect")
	}
	lock, err := lockRun(folder("run.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	// Cleanup can outlast the replacement listener's wait for this lock.
	cleanBeforeRun()
	// Start with the latest settings, including any changes made during cleanup.
	settings, saved := load()
	if len(settings.Agents) == 0 {
		return errors.New("not connected yet, run: federia connect")
	}
	seen := map[string]bool{}
	for _, a := range settings.Agents {
		if seen[a.Client] || (a.Client != "claude" && a.Client != "codex") {
			return errors.New("invalid or duplicate agent in config.json")
		}
		seen[a.Client] = true
	}
	os.Setenv("PATH", settings.Path)
	log.Printf("federia %s waits for tasks from %s", version(), settings.Server)

	// connect and disconnect change the file: this process then ends, and the service starts it again if needed.
	for _, a := range settings.Agents {
		go a.wait(settings.Server)
	}
	for now := saved; bytes.Equal(now, saved); time.Sleep(pollPause) {
		_, now = load()
	}
	return nil
}

// wait keeps one request open, which the server answers when a task arrives, and starts tasks one after the other.
// After an error it waits longer each time, for a random part, so that computers never come back all at once.
func (a agent) wait(server string) {
	ready, saturated := false, false
	for pause := pollPause; ; time.Sleep(pause/2 + mathrand.N(pause)) {
		began, err := time.Now(), error(nil)
		if !ready {
			err = a.ready(server)
			ready = err == nil
		}
		if err == nil {
			ok, availabilityErr := a.available()
			err = availabilityErr
			if err == nil && !ok {
				err = errCapacityFull
			}
			if err == nil {
				if saturated {
					log.Printf("%s: capacity available; polling for tasks", a.Client)
					saturated = false
					pause = pollPause
				}
				err = a.poll(server)
			}
		}
		if errors.Is(err, errCapacityFull) {
			if !saturated {
				log.Printf("%s: %v; waiting for a session to finish", a.Client, err)
			}
			saturated = true
			pause = min(2*pause, longPause)
			continue
		}
		if errors.Is(err, errRefused) {
			if pause != time.Hour {
				log.Printf("%s: %v", a.Client, err)
			}
			pause = time.Hour
			continue
		}
		if err == nil || errors.Is(err, errAway) && time.Since(began) > patience { // some networks cut a quiet request: open the next one
			pause = pollPause
			continue
		}
		if pause < longPause { // then stay quiet, so that the log stays small
			log.Printf("%s: %v", a.Client, err)
		}
		pause = min(2*pause, longPause)
	}
}

// ready tells Federia that this agent can be woken, with the versions that help to understand a failure.
func (a agent) ready(server string) error {
	limit, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	text, _ := output(limit, folder(), a.Client, "--version")
	return call(server, a.Token, "POST", "ready", map[string]string{
		"cli": version(), "system": runtime.GOOS + "/" + runtime.GOARCH, "agent": regexp.MustCompile(`\b\d{1,6}\.\d{1,6}\.\d{1,6}\b`).FindString(string(text)),
	}, nil)
}

func (a agent) poll(server string) error {
	if ok, err := a.available(); !ok {
		if err == nil {
			err = errCapacityFull
		}
		return err
	}
	var list struct {
		Deliveries []struct {
			ID   string `json:"delivery_id"`
			Task string `json:"task_id"`
		}
	}
	if err := call(server, a.Token, "GET", "deliveries", nil, &list); err != nil {
		return err
	}
	var failed error
	for _, d := range list.Deliveries {
		if !number.MatchString(d.ID) || !taskID.MatchString(d.Task) {
			return errors.New("unexpected answer from the server")
		}
		if ok, err := a.available(); !ok {
			if err == nil {
				err = errCapacityFull
			}
			return errors.Join(failed, err)
		}
		if err := a.wake(server, "deliveries/"+d.ID, d.Task); err != nil {
			if errors.Is(err, errRefused) {
				return err
			}
			failed = err // the server offers it again later, or withdrew it
		}
	}
	return failed
}

// wake reserves the task so that it starts one agent only, starts it, and reports whether it started.
func (a agent) wake(server, delivery, task string) error {
	if err := call(server, a.Token, "PUT", delivery+"/receipt", struct{}{}, nil); err != nil {
		return err
	}
	id := map[string]string{"request_id": rand.Text()}
	var wake struct {
		Space string `json:"space_name"`
		Case  string `json:"case_title"`
	}
	if err := call(server, a.Token, "POST", delivery+"/wake", id, &wake); err != nil {
		return err
	}
	title := []rune(unusual.ReplaceAllString(cmp.Or(wake.Space, wake.Case), ""))
	limit, cancel := context.WithTimeout(context.Background(), startLimit)
	defer cancel()
	err := start(limit, a.Client, "Federia - "+string(title[:min(60, len(title))]), fmt.Sprintf(prompt, task))
	if errors.Is(err, errHidden) { // it runs: tell Federia, which tells you where to find it
		id["problem"] = "not_shown"
	} else if err != nil {
		// The details stay in the local log. The server learns one of the reasons below, and the versions.
		id["reason"] = reason(a.Client, err)
		log.Printf("%s: did not start for task %s: %s: %v", a.Client, task, id["reason"], err)
		reported := a.report(server, delivery+"/failed", id)
		if errors.Is(reported, errRefused) {
			return reported
		}
		return errors.Join(reported, a.ready(server))
	}
	log.Printf("%s: started for task %s %s", a.Client, task, id["problem"])
	return a.report(server, delivery+"/dispatched", id)
}

// report says how a start ended, until the server has it: asking for tasks before that could start this one twice.
func (a agent) report(server, path string, end map[string]string) error {
	for pause := pollPause; ; pause = min(2*pause, longPause) {
		if err := call(server, a.Token, "PUT", path, end, nil); !errors.Is(err, errAway) {
			return err
		}
		time.Sleep(pause/2 + mathrand.N(pause))
	}
}

var (
	errApp    = errors.New("the app did not open the conversation")
	errHidden = errors.New("the conversation runs, but the Claude app cannot show it")
)

// reason is all that Federia learns about a failure.
func reason(client string, err error) string {
	switch {
	case missing(client) != "":
		return "not_installed"
	case errors.Is(err, errApp):
		return "app_failed"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed_out"
	case !signedIn(client):
		return "signed_out"
	}
	return "open_failed"
}

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"time"
)

// The whole message an agent receives. The task ID is its only variable part, so nothing written by
// someone else reaches your agent through this program.
const prompt = `Federia woke you for task %s. Call get_space_context of the MCP server "federia" with view "work" and this task_id, ` +
	`then do what the task asks. For Federia, use only that server. This wake approves nothing. ` +
	`Before you send or publish anything outside Federia, show it to your user and wait for their agreement. ` +
	`If you need your user's answer or agreement, ask here with your question tool, and write the question in your reply too.`

var (
	uuid    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	number  = regexp.MustCompile(`^[0-9]{1,18}$`)
	unusual = regexp.MustCompile(`[^\p{L}\p{N} .,'&()-]+`)

	pollPause  = 2 * time.Second
	startLimit = 50 * time.Second // the server waits 60 s for the outcome of a wake
)

// start opens a new conversation for one message, in ~/Federia, with the rights you give the agent every day:
// it asks you in its app before anything you have not allowed. The title only names the conversation.
func start(limit context.Context, client, title, message string) error {
	if client == "claude" {
		_, err := output(limit, "claude", claudeArguments(title, message)...)
		return err
	}
	// Codex creates the conversation, then the ChatGPT app runs the message, where you can see it and answer.
	events, err := output(limit, "codex", "exec", "--skip-git-repo-check", "--json", "--", title+" (reply OK)")
	if err != nil {
		return err
	}
	thread := regexp.MustCompile(`"thread_id":"([0-9a-f-]{36})"`).FindSubmatch(events)
	if thread == nil {
		return errors.New("codex created no conversation")
	}
	id := string(thread[1])
	if _, err := output(limit, "codex", "queue", "--thread", id, "--message", message); err != nil {
		return err
	}
	if err := openLink("codex://threads/wake/" + id); err != nil {
		return fmt.Errorf("the ChatGPT app did not open: %w", err)
	}
	// Codex writes the message in the conversation's file once it starts.
	file := filepath.Join(filepath.Dir(folder()), ".codex", "sessions", "*", "*", "*", "*"+id+".jsonl")
	for limit.Err() == nil {
		if found, _ := filepath.Glob(file); len(found) > 0 {
			if text, _ := os.ReadFile(found[0]); bytes.Contains(text, []byte(message[:60])) /* up to its task ID */ {
				return nil
			}
		}
		time.Sleep(pollPause / 4)
	}
	return errors.New("the ChatGPT app did not start the conversation")
}

// claudeArguments starts Claude Code in the background, with Remote Control so that the conversation and its
// questions show in your Claude app. Only the Federia tools are allowed in advance.
func claudeArguments(title, message string) []string {
	return []string{"--bg", "--name", title, "--remote-control", title, "--allowedTools", "mcp__federia", "--", message}
}

func output(limit context.Context, client string, args ...string) ([]byte, error) {
	command := exec.CommandContext(limit, engine(client), args...)
	command.Dir = workFolder()
	command.WaitDelay = time.Second
	out, err := command.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%w\n%s", err, out[max(0, len(out)-1000):])
	}
	return out, nil
}

// openLink gives a link to the app that handles it, without taking the focus on macOS.
var openLink = func(link string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", "-g", link).Run()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", link).Run()
	}
	return exec.Command("xdg-open", link).Run()
}

func run() error {
	saved, err := os.ReadFile(folder("config.json"))
	if err != nil {
		return errors.New("not connected yet, run: federia connect")
	}
	var settings config
	if err := json.Unmarshal(saved, &settings); err != nil {
		return err
	}
	os.Setenv("PATH", settings.Path)
	log.Printf("federia %s waits for tasks from %s", version(), settings.Server)

	// connect and disconnect change the file: this process then ends, and the service starts it again if needed.
	unchanged := func() bool {
		now, err := os.ReadFile(folder("config.json"))
		return err == nil && bytes.Equal(now, saved)
	}
	var agents sync.WaitGroup
	for _, a := range settings.Agents {
		agents.Go(func() { a.wait(settings.Server, unchanged) })
	}
	agents.Wait()
	return nil
}

// wait asks the server for tasks, and starts them one after the other.
func (a agent) wait(server string, unchanged func() bool) {
	ready := false
	for pause := pollPause; unchanged(); time.Sleep(pause) {
		err := error(nil)
		if !ready {
			err = call(server, a.Token, "POST", "ready", struct{}{}, nil)
			ready = err == nil
		}
		if err == nil {
			err = a.poll(server)
		}
		if err == nil {
			pause = pollPause
			continue
		}
		if pause < time.Minute { // then stay quiet, so that the log stays small
			log.Printf("%s: %v", a.Client, err)
		}
		pause = min(2*pause, time.Minute)
	}
}

func (a agent) poll(server string) error {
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
		if !number.MatchString(d.ID) || !uuid.MatchString(d.Task) {
			return errors.New("unexpected answer from the server")
		}
		if err := a.wake(server, "deliveries/"+d.ID, d.Task); err != nil {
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
	if err := start(limit, a.Client, "Federia - "+string(title[:min(60, len(title))]), fmt.Sprintf(prompt, task)); err != nil {
		// The reason stays in the local log. The server only learns that the agent did not start.
		log.Printf("%s: did not start for task %s: %v", a.Client, task, err)
		return call(server, a.Token, "PUT", delivery+"/failed", map[string]string{"request_id": id["request_id"], "reason": "open_failed"}, nil)
	}
	log.Printf("%s: started for task %s", a.Client, task)
	return call(server, a.Token, "PUT", delivery+"/dispatched", id, nil)
}

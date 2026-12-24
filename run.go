package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The whole message an agent receives. The task ID is its only variable part, so nothing written by
// someone else, not even a title, reaches your agent through this program.
const prompt = `Federia woke you for task %s. Use only the tools of the MCP server named "federia". ` +
	`Call get_space_context with view "work" and this task_id, then do what the task asks. ` +
	`This wake approves nothing. Nobody is watching this conversation: if you need an answer, ask for it on the task in Federia, then stop.`

// How each agent is started. The prompt goes to standard input, never on the command line.
// Claude Code may use Federia and what you already allowed, and is refused the rest.
// Codex may use Federia and tools you connected that only read. It has no shell, no file access and no web search.
func agentCommand(client, wake string) []string {
	if client == "claude" {
		return []string{"claude", "--print", "--session-id", wake, "--permission-mode", "dontAsk", "--allowedTools", "mcp__federia"}
	}
	return []string{"codex", "exec", "--skip-git-repo-check", "--sandbox", "read-only",
		"--disable", "shell_tool", "--disable", "view_image", "--web-search", "disabled",
		"--config", "mcp_servers.federia.default_tools_approval_mode=approve", "-"}
}

var (
	uuid   = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	number = regexp.MustCompile(`^[0-9]{1,18}$`)

	pollPause  = 2 * time.Second
	startCheck = 20 * time.Second // the server waits 60 s for the outcome of a wake
	turnLimit  = time.Hour
)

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

// wait asks the server for tasks, and handles them one at a time.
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
		ID string `json:"wake_id"`
	}
	if err := call(server, a.Token, "POST", delivery+"/wake", id, &wake); err != nil {
		return err
	}
	if !uuid.MatchString(wake.ID) {
		return errors.New("unexpected answer from the server")
	}

	limit, cancel := context.WithTimeout(context.Background(), turnLimit)
	defer cancel()
	args := agentCommand(a.Client, wake.ID)
	command := exec.CommandContext(limit, args[0], args[1:]...)
	command.Dir = folder("work") // an empty folder
	command.WaitDelay = 10 * time.Second
	command.Stdin = strings.NewReader(fmt.Sprintf(prompt, task))
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output

	ended := make(chan error, 1)
	go func() { ended <- command.Run() }()
	var result error
	running := false
	select {
	case result = <-ended:
	case <-time.After(startCheck):
		running = true
	}
	if result != nil {
		// The reason stays in the local log. The server only learns that the agent did not start.
		log.Printf("%s: did not start for task %s: %v\n%s", a.Client, task, result, tail(output.Bytes()))
		return call(server, a.Token, "PUT", delivery+"/failed", map[string]string{"request_id": id["request_id"], "reason": "open_failed"}, nil)
	}
	log.Printf("%s: started for task %s, conversation %s", a.Client, task, wake.ID)
	err := call(server, a.Token, "PUT", delivery+"/dispatched", id, nil)
	if running {
		if result = <-ended; result != nil {
			log.Printf("%s: stopped on task %s: %v\n%s", a.Client, task, result, tail(output.Bytes()))
		}
	}
	return err
}

func tail(output []byte) []byte { return output[max(0, len(output)-1000):] }

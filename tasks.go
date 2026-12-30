package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// Never reuse a task folder, even when the same delivery is retried.
func newTaskFolder() (string, error) {
	root := folder("tasks")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	if err := checkTaskRoot(); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, "task-")
}

func checkTaskRoot() error {
	for _, path := range []string{folder(), folder("tasks")} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("expected a directory at %s", path)
		}
	}
	return nil
}

// Resolve only our own folder. The client may report /private/var for /var
// on macOS, or use different case on Windows.
func sameTaskFolder(dir, cwd string) bool {
	if rel, err := filepath.Rel(dir, cwd); err == nil && rel == "." {
		return true
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(resolved, cwd)
	return err == nil && rel == "."
}

// The launcher exits before the background session. Only associate a session
// with its own folder, never by title or by the launcher's PID.
func trackSession(dir string, pid int) {
	if pid <= 0 {
		return
	}
	f, err := os.OpenFile(dir+".pid", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		_, _ = fmt.Fprintln(f, pid)
		_ = f.Close()
	}
}

// A missing PID (including Codex app threads) or an uncertain process state
// leaves the folder in place until the user disconnects.
func cleanTaskFolders() {
	if checkTaskRoot() != nil {
		return
	}
	entries, _ := os.ReadDir(folder("tasks"))
	task := regexp.MustCompile(`^task-[0-9]+$`)
	for _, entry := range entries {
		if !entry.IsDir() || !task.MatchString(entry.Name()) {
			continue
		}
		dir := folder("tasks", entry.Name())
		info, err := os.Lstat(dir + ".pid")
		if err != nil || !info.Mode().IsRegular() || info.Size() > 11 {
			continue
		}
		data, err := os.ReadFile(dir + ".pid")
		if err != nil || len(data) == 0 || data[len(data)-1] != '\n' {
			continue
		}
		pid, err := strconv.ParseInt(string(data[:len(data)-1]), 10, 32)
		if err == nil && pid > 0 && processGone(int(pid)) && os.RemoveAll(dir) == nil {
			_ = os.Remove(dir + ".pid")
		}
	}
}

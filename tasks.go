package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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

// A client can report the same folder through another path, for example
// under /private/var on macOS. Only the original folder is used for cleanup.
func sameTaskFolder(dir, cwd string) bool {
	if !filepath.IsAbs(cwd) || !strings.EqualFold(filepath.VolumeName(dir), filepath.VolumeName(cwd)) {
		return false
	}
	original, err := os.Stat(dir)
	if err != nil {
		return false
	}
	reported, err := os.Stat(cwd)
	return err == nil && os.SameFile(original, reported)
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

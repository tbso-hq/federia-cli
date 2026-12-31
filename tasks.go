package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func ensureTaskRoot() error {
	if err := os.MkdirAll(folder("tasks"), 0700); err != nil {
		return err
	}
	return checkTaskRoot()
}

// Never reuse a task folder, even when the same delivery is retried.
func newTaskFolder() (string, error) {
	if err := ensureTaskRoot(); err != nil {
		return "", err
	}
	return os.MkdirTemp(folder("tasks"), "task-")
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

// A missing or unreadable PID leaves the folder in place until disconnect.
func sessionPID(dir string) int {
	info, err := os.Lstat(dir + ".pid")
	if err != nil || !info.Mode().IsRegular() || info.Size() > 11 {
		return 0
	}
	data, err := os.ReadFile(dir + ".pid")
	if err != nil || len(data) == 0 || data[len(data)-1] != '\n' {
		return 0
	}
	pid, err := strconv.ParseInt(string(data[:len(data)-1]), 10, 32)
	if err != nil || pid <= 0 {
		return 0
	}
	return int(pid)
}

var taskName = regexp.MustCompile(`^task-[0-9]+$`)

// A running Claude process or an open Windows working directory can outlive
// disconnect. Leave those folders in place and retry on the next run.
func cleanTaskFolders(disconnect bool) (deferred bool) {
	if checkTaskRoot() != nil {
		return false
	}
	entries, _ := os.ReadDir(folder("tasks"))
	for _, entry := range entries {
		if !entry.IsDir() || !taskName.MatchString(entry.Name()) {
			continue
		}
		dir := folder("tasks", entry.Name())
		pid := sessionPID(dir)
		if pid > 0 && !processGone(pid) {
			deferred = true
			continue
		}
		if !disconnect && pid == 0 {
			if _, err := os.Lstat(dir + ".pending"); err != nil {
				continue
			}
		}
		if folderInUse(dir) {
			if marker, err := os.OpenFile(dir+".pending", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600); err == nil {
				_ = marker.Close()
			}
			deferred = true
			continue
		}
		if os.RemoveAll(dir) == nil {
			if info, err := os.Lstat(folder("claude-wakes")); err == nil && info.IsDir() {
				_ = os.Remove(folder("claude-wakes", entry.Name()))
			}
			_ = os.Remove(dir + ".pid")
			_ = os.Remove(dir + ".pending")
		}
	}
	return deferred
}

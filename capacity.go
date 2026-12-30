package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Each client's single polling loop records a start before launching it. The
// empty files survive a service restart and are forgotten on disconnect.
func (a agent) available() (bool, error) {
	root := folder(a.Client + "-wakes")
	if err := checkFolder(); err != nil && !os.IsNotExist(err) {
		return false, err
	}
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, os.ErrInvalid
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	if len(entries) > 0 && a.Client == "claude" {
		if err := checkTaskRoot(); err != nil {
			return false, err
		}
	}
	active := 0
	for _, entry := range entries {
		if !taskName.MatchString(entry.Name()) || !entry.Type().IsRegular() {
			return false, os.ErrInvalid
		}
		info, err := entry.Info()
		if err != nil {
			return false, err
		}
		finished := time.Since(info.ModTime()) >= time.Minute
		if a.Client == "claude" {
			finished = claudeFinished(folder("tasks", entry.Name()))
		}
		if finished {
			if err := os.Remove(filepath.Join(root, entry.Name())); err != nil {
				return false, err
			}
		} else {
			active++
		}
	}
	return active < 4, nil
}

// A session may appear after showClaude times out or the service restarts.
// Without a matching working directory and a known dead PID, keep the place.
func claudeFinished(dir string) bool {
	if pid := sessionPID(dir); pid > 0 {
		return processGone(pid)
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(folder()), ".claude", "sessions", "*.json"))
	for _, file := range files {
		var session struct {
			PID int32
			Cwd string
		}
		text, _ := os.ReadFile(file)
		if json.Unmarshal(text, &session) == nil && session.PID > 0 && sameTaskFolder(dir, session.Cwd) {
			trackSession(dir, int(session.PID))
			return processGone(int(session.PID))
		}
	}
	return false
}

func recordStart(client, dir string) error {
	root := folder(client + "-wakes")
	if err := os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.ErrInvalid
	}
	f, err := os.OpenFile(filepath.Join(root, filepath.Base(dir)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

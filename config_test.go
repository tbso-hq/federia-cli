package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPairReplacesOldConfigPrivately(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude")
	path := folder("config.json")
	if err := writeFile(path, "{}"); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(folder(), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		// An open reader must still see the complete previous file after replacement.
		reader, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		defer func() {
			old, err := io.ReadAll(reader)
			if err != nil || string(old) != "{}" {
				t.Errorf("old config changed under a reader: %v", err)
			}
		}()
	}
	if err := pair(newServer(t).URL, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{folder(): 0700, path: 0600} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != mode {
			t.Errorf("%s has mode %o", name, info.Mode().Perm())
		}
	}
	settings, saved := load()
	if !json.Valid(saved) || len(settings.Agents) != 1 || settings.Agents[0].Token != "token-claude" {
		t.Error("new connection is missing")
	}
}

func TestPairReplacesLinkedConfigWithoutUsingItsContents(t *testing.T) {
	tempHome(t)
	fakeAgents(t, "claude")
	server := newServer(t)
	other := filepath.Join(t.TempDir(), "other")
	data := `{"server":"` + server.URL + `","agents":[{"client":"codex","token":"other"}]}`
	if err := writeFile(other, data); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(folder(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, folder("config.json")); err != nil {
		if runtime.GOOS == "windows" && !os.IsExist(err) {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	if err := pair(server.URL, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(other); err != nil || string(after) != data {
		t.Error("modified linked file")
	}
	if info, err := os.Lstat(folder("config.json")); err != nil || !info.Mode().IsRegular() {
		t.Error("expected regular config")
	}
	settings, _ := load()
	if len(settings.Agents) != 1 || settings.Agents[0].Client != "claude" {
		t.Error("imported another file's connection")
	}
}

func TestPairRejectsLinkedFolderAndCorruptConfigBeforeRequest(t *testing.T) {
	for _, name := range []string{"folder", "corrupt"} {
		t.Run(name, func(t *testing.T) {
			tempHome(t)
			fakeAgents(t, "claude")
			server := newServer(t)
			if name == "folder" {
				if err := os.Remove(folder()); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), folder()); err != nil {
					if runtime.GOOS == "windows" && !os.IsExist(err) {
						t.Skip(err)
					}
					t.Fatal(err)
				}
			} else if err := writeFile(folder("config.json"), `{"agents":"private"`); err != nil {
				t.Fatal(err)
			}
			if err := pair(server.URL, []string{"claude"}); err == nil || strings.Contains(err.Error(), "private") || server.all() != "" {
				t.Error("expected local failure before requesting credentials")
			}
		})
	}
}

func TestConfigChangedBeforeOpen(t *testing.T) {
	tempHome(t)
	path, other := folder("config.json"), folder("other.json")
	if err := writeFile(path, "{}"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFile(other, `{"server":"https://other.invalid"}`); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, folder("previous.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	if data, err := readCheckedConfig(path, info); err == nil || len(data) != 0 {
		t.Fatal("read an unchecked replacement")
	}
}

func TestWindowsReplacementRetriesSharingViolations(t *testing.T) {
	attempts := 0
	err := replaceOnWindows(func() error {
		attempts++
		switch attempts {
		case 1:
			return &os.LinkError{Op: "rename", Err: syscall.Errno(32)}
		case 2:
			return &os.LinkError{Op: "rename", Err: syscall.Errno(5)}
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Errorf("replacement after %d attempts: %v", attempts, err)
	}
	attempts = 0
	err = replaceOnWindows(func() error { attempts++; return os.ErrNotExist })
	if attempts != 1 || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("retrying a permanent error")
	}
}

func TestWindowsConfigReaderOverlap(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows sharing rules")
	}
	tempHome(t)
	if err := saveConfigAtomic(config{Server: "previous"}); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(folder("config.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	timer := time.AfterFunc(150*time.Millisecond, func() { _ = reader.Close() })
	defer timer.Stop()
	if err := saveConfigAtomic(config{Server: "next"}); err != nil {
		t.Fatal(err)
	}
	if current, _ := load(); current.Server != "next" {
		t.Fatal("missing replacement")
	}
}

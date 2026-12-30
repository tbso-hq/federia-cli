package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"syscall"
	"time"
)

var errLinkedConfig = errors.New("config.json is a symbolic link")

func checkFolder() error {
	info, err := os.Lstat(folder())
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("expected a directory at ~/.federia")
	}
	return nil
}

func privateFolder() error {
	if err := os.MkdirAll(folder(), 0700); err != nil {
		return err
	}
	if err := checkFolder(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Chmod(folder(), 0700)
	}
	return nil
}

// Never import credentials from a link. A new connection can replace the link itself.
func loadStrict() (config, []byte, error) {
	if err := checkFolder(); err != nil {
		return config{}, nil, err
	}
	name := folder("config.json")
	info, err := os.Lstat(name)
	if err != nil {
		return config{}, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return config{}, nil, errLinkedConfig
	}
	if !info.Mode().IsRegular() {
		return config{}, nil, errors.New("expected a regular config.json file")
	}
	saved, err := readCheckedConfig(name, info)
	if err != nil {
		return config{}, nil, err
	}
	var settings config
	if err := json.Unmarshal(saved, &settings); err != nil {
		return config{}, nil, errors.New("invalid config.json, check your connections in Federia before reconnecting")
	}
	return settings, saved, nil
}

func readCheckedConfig(name string, checked os.FileInfo) ([]byte, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	current, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !current.Mode().IsRegular() || !os.SameFile(checked, info) || !os.SameFile(current, info) {
		return nil, errors.New("config.json changed while opening it")
	}
	return io.ReadAll(file)
}

// Windows can briefly deny a rename while the listener reads the old credentials.
func replaceOnWindows(rename func() error) error {
	const sharingViolation, accessDenied = syscall.Errno(32), syscall.Errno(5)
	for attempt := 0; ; attempt++ {
		err := rename()
		if attempt == 20 || (!errors.Is(err, sharingViolation) && !errors.Is(err, accessDenied)) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The running service watches this file. It must see either the old or the complete new configuration.
func saveConfigAtomic(settings config) error {
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := privateFolder(); err != nil {
		return err
	}
	f, err := os.CreateTemp(folder(), ".config-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	replace := func() error { return os.Rename(f.Name(), folder("config.json")) }
	if runtime.GOOS == "windows" {
		return replaceOnWindows(replace)
	}
	return replace()
}

// Keep the empty lock beside the settings so disconnect cannot unlink it.
// Browser approval and client sign-in happen outside the critical sections.
func lockSettings() (*os.File, error) {
	for attempt := 0; ; attempt++ {
		file, err := tryLock(folder() + ".lock")
		if !errors.Is(err, errBusy) || attempt == 100 {
			return file, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

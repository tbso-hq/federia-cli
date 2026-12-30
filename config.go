package main

import (
	"encoding/json"
	"errors"
	"os"
	"runtime"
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
	saved, err := os.ReadFile(name)
	if err != nil {
		return config{}, nil, err
	}
	var settings config
	if err := json.Unmarshal(saved, &settings); err != nil {
		return config{}, nil, errors.New("invalid config.json, check your connections in Federia before reconnecting")
	}
	return settings, saved, nil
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
	return os.Rename(f.Name(), folder("config.json"))
}

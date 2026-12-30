//go:build !windows

package main

import "errors"

func startHidden() error { return errors.New("only needed on Windows, use: federia run") }

func windowsEntryMissing() bool { return false }

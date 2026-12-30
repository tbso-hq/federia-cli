package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDisableStartupEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell stand-ins")
	}
	for _, system := range []string{"darwin", "windows"} {
		for _, state := range []string{"removed", "absent", "present", "denied", "unknown"} {
			t.Run(system+"/"+state, func(t *testing.T) {
				tempHome(t)
				bin := t.TempDir()
				t.Setenv("PATH", bin)
				t.Setenv("STATE", state)
				t.Setenv("ORDER", filepath.Join(bin, "order"))
				const stub = `#!/bin/sh
case "${0##*/}:$1" in
 launchctl:bootout|reg:delete)
  echo stop >> "$ORDER"
  test "$STATE" = removed
  ;;
 launchctl:list)
  test "$STATE" = denied && exit 1
  test "$STATE" = unknown && exit 0
  printf 'PID\tStatus\tLabel\n-\t0\tother\n'
  if test "$STATE" = present; then printf '%s\n' '12 0 ai.federia.cli'; fi
  ;;
 powershell.exe:-NoProfile)
  test "$STATE" = denied && exit 1
  if test "$STATE" = absent; then echo absent; fi
  ;;
 *) exit 2 ;;
esac
`
				for _, name := range []string{"launchctl", "reg", "powershell.exe"} {
					if err := os.WriteFile(filepath.Join(bin, name), []byte(stub), 0700); err != nil {
						t.Fatal(err)
					}
				}
				err := disableStartupEntry(system)
				wantOK := state == "removed" || state == "absent"
				if (err == nil) != wantOK {
					t.Errorf("%s: %v", state, err)
				}
				order, _ := os.ReadFile(os.Getenv("ORDER"))
				if strings.TrimSpace(string(order)) != "stop" {
					t.Error("expected one stop attempt")
				}
			})
		}
	}
}

// Federia CLI: connects Claude Code and Codex to Federia, and starts them when a task arrives.
package main

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
)

const (
	defaultServer = "https://federia.ai"
	help          = `federia %s

  federia connect [claude|codex] [server-url]  Set up agents and start listening at login
  federia setup-claude                         Open Claude Code to review trust for the task folders
  federia run                                  Listen in this terminal if the background service is stopped
  federia disconnect                           Revoke access for all connected agents and clear local settings
  federia --version                            Print the installed version

Save task files elsewhere before disconnecting. Temporary folders can be deleted.
Existing conversations stay open.
`
)

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "federia:", err)
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Printf(help, version())
		return nil
	}
	command, rest := args[0], args[1:]
	if len(rest) == 1 && (rest[0] == "--help" || rest[0] == "-h") {
		switch command {
		case "connect", "setup-claude", "run", "disconnect":
			fmt.Printf(help, version())
			return nil
		}
	}
	switch command {
	case "connect":
		var name, server string
		if len(rest) > 0 && (rest[0] == "claude" || rest[0] == "codex") {
			name, rest = rest[0], rest[1:]
		}
		if len(rest) == 1 && strings.Contains(rest[0], "://") {
			server = rest[0]
		} else if len(rest) != 0 {
			break
		}
		if runtime.GOOS == "windows" {
			restartListener = startHidden
		}
		return connect(name, server)
	case "setup-claude":
		if len(rest) == 0 {
			return setupClaude()
		}
	case "run":
		if len(rest) == 0 {
			return run()
		}
		if runtime.GOOS == "windows" && len(rest) == 1 && rest[0] == "--background" {
			return runBackground()
		}
	case "start":
		if runtime.GOOS == "windows" && len(rest) == 0 {
			return startHidden()
		}
	case "disconnect":
		if len(rest) == 0 {
			return disconnect()
		}
	case "--version":
		if len(rest) == 0 {
			fmt.Println("federia", version())
			return nil
		}
	}
	return fmt.Errorf("invalid command or arguments for %q. Run federia --help", command)
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version // the git tag, recorded by the Go compiler
	}
	return "unknown"
}

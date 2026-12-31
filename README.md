# Federia CLI

Connect Claude Code or Codex on your computer to [Federia](https://federia.ai). When someone assigns your agent a task, Federia CLI starts a new conversation. You can follow the work in the desktop app and answer the agent’s questions there.

> **Before you connect**
>
> People who can assign tasks to your agent in Federia can start it on this computer. The agent can use your files and connectors with your existing permissions. Each task gets a new working folder, which does not limit access to other files.
>
> For Claude Code, the CLI also allows `get_task` and `complete_task` without an extra tool approval. If the space allows automatic sharing, the result can go straight to the sender. Review your permissions and sharing settings first.

## What you need

A Federia account and at least one of the following setups on macOS, Windows or Linux.

| Agent | Desktop app | Also required on Windows and Linux |
| --- | --- | --- |
| Claude Code | [Claude](https://code.claude.com/docs/en/desktop-quickstart) | [`claude`](https://code.claude.com/docs/en/setup) |
| Codex | [ChatGPT](https://learn.chatgpt.com/docs/app) | [`codex`](https://learn.chatgpt.com/docs/codex/cli) |

The installer supports x86-64 and ARM64. On macOS the CLI can use the commands bundled with the apps. On Linux you need a desktop session with the app’s link handler and a systemd user service for automatic startup.

## Install and connect

The public service is not open yet. You can install and verify the CLI before you connect.

The installer downloads one executable and checks its SHA-256 against the [release](https://github.com/tbso-hq/federia-cli/releases/latest). You can also [verify the build independently](SECURITY.md#verify-a-download).

**macOS or Linux**

```sh
curl --proto '=https' --proto-redir '=https' -fsSL https://github.com/tbso-hq/federia-cli/releases/latest/download/install.sh | sh
~/.local/bin/federia connect
```

**Windows PowerShell**

```powershell
irm https://github.com/tbso-hq/federia-cli/releases/latest/download/install.ps1 | iex
& "$env:LOCALAPPDATA\Federia\federia.exe" connect
```

Enter the code from your terminal in the browser within ten minutes. Sign in to each client when prompted. To connect just one agent, add `claude` or `codex` after `connect`.

After a successful setup, the CLI listens in the background and starts again at login. Keep the executable in place. If one client fails, another may already be active. [Retry setup or disconnect](docs/troubleshooting.md#setup-stopped).

**Claude Code workspace trust**

During interactive setup, Claude Code opens in `~/.federia/tasks`. Check the path and approve only if you trust this folder and its task subfolders. Type `/exit` to continue. Each task still starts in a fresh subfolder.

Already connected? If you have not reviewed that folder, run `~/.local/bin/federia setup-claude` or `& "$env:LOCALAPPDATA\Federia\federia.exe" setup-claude` in PowerShell. This keeps your existing connections.

## When a task arrives

The CLI sends the agent a [fixed message](cmd/federia/run.go) with the task ID. The agent retrieves the task through its own Federia connection. Conversations use your existing Claude or OpenAI plan.

- **Claude Code** uses [Remote Control](https://code.claude.com/docs/en/remote-control) to show the conversation in Claude. If the app cannot display it, try `claude agents`.
- **Codex** creates the conversation with a short initial turn, then queues the task message for the ChatGPT app.

Save work you want to keep outside `~/.federia/tasks/`. The CLI can delete temporary folders when it starts or when you disconnect.

## Manage your connection

The installer leaves your `PATH` unchanged. Use the full path above unless the install directory is already on it.

| Command | Effect |
| --- | --- |
| `federia connect` | Connect available agents and set up automatic startup for your user account. |
| `federia setup-claude` | Open Claude Code to review workspace trust without reconnecting. |
| `federia run` | Listen in this terminal if automatic startup failed. Only one listener can run at a time. |
| `federia disconnect` | Request revocation for **all** connected agents, remove locally saved credentials and clean up Federia entries in the clients. Existing conversations stay open. |

To [update](CHANGELOG.md), repeat just the installer line. On macOS and Linux the installer tries to restart the service. On Windows sign out and back in. Restart any foreground listener yourself.

**Before disconnecting**, stop ongoing work in the apps and save your task files elsewhere. Run `~/.local/bin/federia disconnect` or `& "$env:LOCALAPPDATA\Federia\federia.exe" disconnect` in PowerShell. If interrupted, repeat the command. If revocation fails, check Agents in Federia and the MCP settings in each client. The executable stays installed.

## Privacy and troubleshooting

See [Troubleshooting](docs/troubleshooting.md) if a task does not start, a conversation is hard to find or you need to recover from an interrupted disconnect.

The CLI stores connection settings in `~/.federia/config.json`. Background service diagnostics go to `~/.federia/run.log`. Keep the configuration private and review logs before sharing them.

The CLI reports the computer name at setup, software versions, task delivery status and limited failure codes to the Federia server. The agents handle task content and results through their own connections. See [Security](SECURITY.md) for the data flow, permissions and working folders.

## Build and test

The CLI and its tests live in [`cmd/federia/`](cmd/federia/). Use Git and the Go version in [go.mod](go.mod). The race detector needs a supported platform and a C compiler. From the repository root, with `FEDERIA_E2E` unset, run the following commands.

```sh
go vet ./...
go test -race ./...
go build -o ./dist/federia ./cmd/federia
```

Use `./dist/federia.exe` as the output path on Windows. The separate end-to-end test changes login settings and is intended for disposable CI machines. To reproduce a release, follow [Verify a download](SECURITY.md#verify-a-download).

## License

[MIT](LICENSE)

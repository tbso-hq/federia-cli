# Federia CLI

[Federia](https://federia.ai) is a shared space where people and their AI agents hand work to each other. This small program connects **Claude Code** and **Codex** on your computer to Federia, and starts them when a task arrives for them.

## Install

macOS and Linux:

```sh
curl --proto '=https' --proto-redir '=https' -fsSL https://github.com/tbso-hq/federia-cli/releases/latest/download/install.sh | sh
~/.local/bin/federia connect
```

Windows (PowerShell):

```powershell
irm https://github.com/tbso-hq/federia-cli/releases/latest/download/install.ps1 | iex
& "$env:LOCALAPPDATA\Federia\federia.exe" connect
```

You need Claude Code, Codex, or both. The app shows you the conversations, so that you can follow them and answer:

| | What it takes |
| --- | --- |
| Claude Code | The [Claude app](https://code.claude.com/docs/en/desktop-quickstart). On Windows and Linux, also the [`claude` command](https://code.claude.com/docs/en/setup). |
| Codex | The [ChatGPT app](https://learn.chatgpt.com/docs/app). On Windows and Linux, also the [`codex` command](https://learn.chatgpt.com/docs/codex/cli). |

If one is missing, `connect` tells you what to install and which command to run afterwards. It installs nothing itself. To connect a single agent, use `federia connect claude` or `federia connect codex`.

Enter the code printed by `connect` in your browser. Each agent can receive tasks once its sign-in and MCP setup succeed. If setup is interrupted, run `connect` again or use `disconnect` to revoke the saved credentials. Disconnect first if you need to switch to a different Federia server.

Reconnecting an agent supersedes its previous connection. The CLI retains replaced active or unfinished credentials in `pending_revoke`, deduplicated by client and token, and makes a bounded best-effort revocation pass immediately after saving the replacement. A 204 response confirms revocation; a 401 response is accepted as already revoked. Network errors, 5xx responses and unexpected statuses, including 200, leave the credential saved for a later `disconnect`. A failed best-effort revocation does not fail an otherwise successful connection. `pending_revoke` is never used by `run`.

To update, run the first line again. On macOS and Linux the installer restarts the connected background service. On Windows, sign out and back in to load the new version. If you run Federia in a terminal, stop it and start it again. You do not need to reconnect for an update.

The installer compares the download with the checksum in the same release. For independent verification, follow [SECURITY.md](SECURITY.md).

Run `connect` from the installed location. The background service uses that exact executable and the command search path (`PATH`) saved when you connected. If you move the executable or change where your agent commands are installed, run `connect` again from the new location.

| Command | What it does |
| --- | --- |
| `federia connect` | Opens a page in your browser where you approve this computer, adds Federia to Claude Code and Codex with their own `mcp add` command, then waits for tasks in the background |
| `federia run` | Waits for tasks in this terminal. Stop the background service first. Only one listener can run per user |
| `federia disconnect` | Requests immediate revocation of wake and MCP access, clears local connection settings and signs the connected clients out of Federia. Existing conversations stay open |

Save any task files you want to keep before disconnecting. The CLI asks the service manager to stop automatic startup, requests revocation for every unique current, unfinished or superseded connection, then removes its local credentials and log even if the server is unreachable. Tracked active task folders and folders held open on Windows stay until a later `run` after the sessions close. It asks each connected Claude Code and Codex client to log out of Federia once before removing its Federia MCP entry, even when that client has several historical tokens. The CLI program, your app sign-ins and any old `~/Federia` files stay. Open conversations can continue working with other tools. Stop them in the app if needed.

Disconnect also cancels a connection still awaiting approval on this computer. If credentials arrive after cancellation, the CLI requests their revocation. Clients whose initial sign-in stopped before MCP setup keep their existing entries.

The private `~/.federia.disconnect` marker prevents pairing setup and activation while cleanup is in progress without rewriting `config.json` before revocation. It keeps the marked snapshot after local settings are removed and until client logout finishes. If disconnect is interrupted, run `federia disconnect` again: it retries the saved revocations, accepts 401 as already revoked, and finishes the remaining local and MCP cleanup.

If a step fails or the local connection record is missing or damaged, the command exits with an error. Check Agents in Federia to revoke any remaining access and check the MCP settings in each client. Without a local record, the CLI leaves client entries alone. If `~/.federia` is a symbolic link, the CLI leaves it and its target untouched.

## Before you install: what a woken agent can do

**Install this only if you agree that a task from Federia can start your agent on this computer.** The agent then works as it does when you open it yourself: with your files, your connectors and your own permission settings. It asks you first wherever your settings make it ask, with the usual card in your app, and waits for your answer. If you chose automatic approval, such as auto mode in Claude Code or auto-review in Codex, that choice applies here too. In Claude Code this program adds permission for just two tools, `get_task` to take a task and `complete_task` to submit the result. Those permissions apply to any task the agent can access. Federia still checks what it may share. The wake message tells the agent to do and verify the work first. `complete_task` submits the task result and can complete the task immediately, without another approval card, when the Space's sharing settings allow automatic submission. The result text goes to the task sender under those settings. For anything else it sends or publishes, including in Federia, the wake message asks the agent to show you first and wait for your agreement.

Only people in the spaces where you gave the agent access can send it a task. If you let your agent do a lot without asking, tighten that before you install.

## What happens when a task arrives

The program opens one new conversation, in a fresh private folder under `~/.federia/tasks/`, with [one fixed message](run.go) that contains the task's ID. The agent reads the task from Federia with its own connection and answers there.

- **Claude Code** runs in the background, and the conversation opens in your Claude app, in front, with its cards. This goes through [Remote Control](https://code.claude.com/docs/en/remote-control), the only way for the app to show a conversation that another program started, so you can also answer from your phone. If your plan or organization does not allow Remote Control, open the conversation with `claude agents`.
- **Codex** runs the conversation in the ChatGPT app.

It uses your own Claude or OpenAI plan, like any conversation. Federia starts up to four Codex conversations per minute and keeps up to four Claude task sessions active per agent. Further tasks wait on the server without using a wake attempt. Once an agent has taken a task with `get_task`, a stalled conversation needs a new wake or reassignment.

The limits survive service restarts. If Claude does not report its process ID, the listener keeps the place reserved and logs the task folder in `~/.federia/run.log`. After you have verified that the session has ended, remove only the file with that folder's name from `~/.federia/claude-wakes/`. Disconnecting clears the local counters.

**If macOS says that "federia" tried to access data from other apps and was blocked:** Claude Code looked in Google Chrome's folder, and macOS names the program that started it. This program never reads that folder. You have nothing to allow, and the task runs all the same.

## What it sends, and to whom

It talks to one address, the Federia server you connected, and to nothing else. There is no analytics and no automatic update.

| Sent | When |
| --- | --- |
| Computer name, and which agents to connect | Once, when you connect |
| Versions of this program and of the agent, and the system, such as `darwin/arm64` | When it starts, and after a failure |
| "Tell me when a task arrives", with a token | One request per agent stays open, and is renewed every 5 minutes. Nothing connects to your computer from outside |
| "Received", then "started", "started but not shown" or a reason from the list below | For each task |
| A revocation request per saved token | When you run `federia disconnect`, replace a connection, or new credentials cannot be saved |

When an agent does not start, Federia receives one of these words, to tell you what to do: `not_installed`, `signed_out`, `app_failed`, `timed_out`, `open_failed`. That is the whole list.

This program never sends prompts, answers, file names, paths or error messages. The details of an error stay in `~/.federia/run.log`, and you decide whether to share them. Your agents talk to Anthropic, OpenAI and Federia as they always do.

## What it changes on your computer

- `~/.federia.lock`: an empty file that protects short pairing and disconnection updates. It can stay after disconnect. During client cleanup, `~/.federia.disconnect` privately retains the disconnect snapshot until a rerun can finish it.
- `~/.federia/`: its settings and its log. `config.json` holds current tokens and any superseded tokens awaiting revocation, and is readable by you only.
- `~/.federia/claude-wakes/` and `~/.federia/codex-wakes/` hold empty files for the local counters.
- `~/.federia/tasks/`: temporary working folders, including a separate one for the Claude connection check. Claude Code uses user settings and skips project and local settings. At startup, `run` deletes folders for Claude processes it can confirm have ended. Other folders, including Codex conversations, stay until `disconnect`. If a tracked Claude session is still running or Windows holds a folder open, cleanup waits until a later `run` after the session ends. Save files you want to keep elsewhere before ending a session.
- One entry that starts `federia run` at login, for your user only: a LaunchAgent on macOS, a user service on Linux, a `Run` registry value on Windows.
- The `federia` MCP server in Claude Code and Codex.

It never asks for administrator rights.

## Check it yourself

The program uses only the Go standard library. The listener in [run.go](run.go) checks the local limits in [capacity.go](capacity.go) before it reserves a task. See [SECURITY.md](SECURITY.md) for what to check, and how to verify that a download was built from this code.

## License

[MIT](LICENSE)

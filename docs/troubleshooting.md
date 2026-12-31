# Troubleshooting Federia CLI

Use the full path to the executable if it is outside your command search path. On macOS or Linux use `~/.local/bin/federia`. In PowerShell use `& "$env:LOCALAPPDATA\Federia\federia.exe"`.

## Setup stopped

- **Missing client.** Install the [desktop app and required command](../README.md#what-you-need) and run `connect claude` or `connect codex`. The CLI can connect one client while the other is unavailable.
- **Approval expired.** Run the same connection command again and enter the new code in your browser within ten minutes.
- **Sign-in or MCP setup failed.** A client that finished setup can already have access. On a first installation the background service may still need registration. Retry the original command and check for the startup confirmation. To cancel, save task files and run `disconnect`. This affects **all** connected agents.
- **Claude’s welcome conversation failed.** The CLI still tries to start the listener. Check that Claude Code can start a conversation before assigning tasks.
- **The executable or a client moved.** Run `connect` again from the installed location. The listener uses the executable location and command search path saved during setup. Disconnect before switching to a different Federia server.

## Claude Code reports Workspace not trusted

A background launch cannot ask for trust. Approving just one `task-…` folder leaves the next task blocked. Open Claude Code in the shared parent with `~/.local/bin/federia setup-claude` on macOS or Linux, or `& "$env:LOCALAPPDATA\Federia\federia.exe" setup-claude` in PowerShell.

Check that Claude opened in `.federia/tasks` under your home directory. Approve only if you trust this folder and its task subfolders. If Claude already trusts the folder, it may open without a prompt. Type `/exit`, then request another wake in Federia. You can keep your existing connection.

Keep the tasks folder outside Git repositories. Claude can apply trust to an entire checkout, and a nested repository requires separate approval. See [Claude Code workspace trust](https://code.claude.com/docs/en/permissions#project-allow-rules-and-workspace-trust).

## Tasks are waiting

Check that the computer is awake, the agent is signed in and the app can open its links. Check Agents in Federia and the last lines of `~/.federia/run.log`. Review any log excerpt before sharing it.

If automatic startup failed, run `~/.local/bin/federia run` or `& "$env:LOCALAPPDATA\Federia\federia.exe" run` in PowerShell and keep that terminal open. Stop a foreground listener with Ctrl+C. If a listener is already running, use its log. To restore automatic startup, retry `connect` from the installed location.

The CLI starts up to four Codex conversations per minute and tracks up to four active Claude task sessions. Further deliveries wait on the server. If a conversation stalls after taking a task, request a new wake or reassign the task.

If the log says Claude has not reported a process ID, the CLI reserves the slot until it can confirm the session ended. Check the conversation in Claude or with `claude agents`. Only after confirming the session ended, remove the single empty file under `~/.federia/claude-wakes/` whose name matches the logged task folder. Leave the working folder and other counters alone.

## A conversation is missing

Claude Code uses [Remote Control](https://code.claude.com/docs/en/remote-control). If your plan or organization disables it, check `claude agents`. On macOS the desktop app can open in the background. Codex needs the ChatGPT app to pick up the queued message. Check the app on the connected computer.

## Disconnect was interrupted

Stop work in the apps and copy any files you need out of `~/.federia/tasks/` before disconnecting. Repeat `disconnect` after an interruption. If it reports an error, check Agents in Federia and the Federia MCP entry in each client. With no usable connection record, the CLI cannot identify which server credentials to revoke. It refuses to follow a symbolic link at `~/.federia`.

A replacement connection can leave older credentials awaiting revocation. They cannot start tasks through the listener. The CLI retries their revocation on disconnect. See [Security](../SECURITY.md#revocation-and-recovery) for what stays on the computer.

# Security

## Audit in five minutes

Read [`main.go`](main.go), [`run.go`](run.go) and [`autostart.go`](autostart.go), and one of the install scripts. Each claim below has one place to look.

| Claim | Where to look |
| --- | --- |
| No third-party code | `go.mod` has no `require` line |
| One network function, one server, no redirect | `call` in `main.go`. `grep -n "http\." *.go` finds no other request |
| Only fixed programs are started: `claude`, `codex`, `launchctl`, `systemctl`, `reg`, `xdg-mime`, itself, and the system command that opens a `claude://` or `codex://` link, or the page where you approve this computer | `grep -n "exec.Command" *.go`. No shell is used |
| The server cannot choose what your agent is told | `prompt` in `run.go`: the task ID is its only variable part, and `taskID` accepts only `task-` and six characters without a vowel, or a UUID |
| Nothing from the server reaches a command line unchecked | The MCP address must be on the server you chose. The name of the space, used as the conversation's title, keeps only letters, digits and simple punctuation: `unusual` in `run.go` |
| Claude Code gets two additional tool permissions, `get_task` and `complete_task`; `complete_task` submits the result and can complete immediately under automatic sharing settings | `start` and `claudeArguments` in `run.go`, and `prompt`: all other tools follow your settings |
| No content leaves the computer | `grep -n "call(" *.go`: every request, with everything it sends. A failure is one word from the list in `reason`, in `run.go` |
| No administrator rights | `autostart.go` writes for the current user only |

## What the token can do

`~/.federia/config.json` holds one token per agent. A token lists pending task IDs, receives the Space name or Case title and identifiers for a wake, reports whether the agent started and disconnects it. It cannot read task briefs or retrieve MCP sign-in tokens. The program replaces the file in one rename and sets owner-only permissions on Unix. Claude Code and Codex keep their own Federia sign-in, which this program never sees. For each saved connection, `federia disconnect` asks the server to revoke wake and MCP access immediately. It attempts to remove the local tokens even if the server cannot confirm revocation. Then it asks clients where it installed an MCP entry to log out of Federia and remove the MCP entry. A missing or unreadable record prevents those requests. The CLI refuses to read or delete a linked `~/.federia` directory. Check Agents in Federia and your clients' MCP settings if the command reports an error. Existing conversations stay open and can still use other tools.

## Working folders

Each task and the Claude connection check get a fresh working folder under `~/.federia/tasks/`. Claude uses `--setting-sources user` to skip project and local settings. Separate folders prevent reuse of previous task files as project instructions. They do not restrict access to other files your agent can read. At startup, `run` removes folders for confirmed dead Claude processes. `disconnect` removes connection settings and logs without waiting for conversations to close. It removes temporary task folders except those of tracked live Claude sessions and folders held open on Windows. A subsequent `run` retries cleanup after they close. The old `~/Federia` folder stays untouched.

## The remaining risk

A woken agent works with your files, your connectors and your own permission settings. Someone who can give it a task in Federia can make it read that task without you, and the text can try to mislead it, as any web page or email can. Your permission settings are the protection: the agent asks you wherever they make it ask, and waits. In Claude Code, `get_task` and `complete_task` are pre-allowed: `complete_task` submits the result and can complete the task immediately, without another approval card, when the Space's sharing settings allow automatic submission, and its result text goes to the task sender under those settings. Every other tool follows your settings. If they allow a lot without asking, tighten them before you connect. Only people in the spaces where you gave the agent access can do this.

## Verify a download

Each release is built by [a public workflow](.github/workflows/release.yml), and GitHub signs where and from which commit:

```sh
gh attestation verify ~/.local/bin/federia --repo tbso-hq/federia-cli
```

You can also build the same bytes yourself, with Go 1.21 or later, which fetches the exact version named in `go.mod`:

```sh
git clone --branch v0.1.0 https://github.com/tbso-hq/federia-cli && cd federia-cli
./build.sh v0.1.0 && cat dist/SHA256SUMS
```

## Report a problem

Use [private vulnerability reporting](https://github.com/tbso-hq/federia-cli/security/advisories/new). Please do not open a public issue.

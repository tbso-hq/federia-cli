# Security

Report suspected vulnerabilities through [GitHub private reporting](https://github.com/tbso-hq/federia-cli/security/advisories/new). Keep credentials, logs and task content out of public issues.

## What a task can do

A person who can assign a task to your agent can start a conversation on this computer. The agent can use files, tools and connectors available under your permissions. A separate working folder does not restrict access to the rest of the computer. Treat task text as untrusted input and review automatic approval settings before connecting.

[The launch code](cmd/federia/run.go) puts a validated task ID in a fixed message. It uses a filtered space name or case title to name the conversation. The agent fetches the actual instructions through its own Federia MCP connection.

For Claude Code, the CLI enables `get_task` and `complete_task` without an additional tool approval. These permissions apply to any task the agent can access. If the space permits automatic sharing, `complete_task` can send the result to the task sender immediately. The message asks the agent to get your agreement before sending or publishing anything else. That instruction depends on the agent following it. Other tools follow your client settings. Claude Code uses user settings and skips project and local settings.

When you connect Claude Code in a terminal or run `federia setup-claude`, Claude opens in `~/.federia/tasks` with user settings. Only approve if you trust the folder and its subfolders, including files left by earlier tasks. Claude manages [workspace trust](https://code.claude.com/docs/en/permissions#project-allow-rules-and-workspace-trust). Federia CLI never writes Claude’s trust preferences. Disconnecting does not revoke that trust.

## Data flow

The installers download a binary and checksums from GitHub. The installed CLI sends its own API requests to the configured Federia server. It refuses HTTP redirects and uses HTTPS, with an HTTP exception for local tests on `127.0.0.1`. Connect only to a server you trust.

| Operation | Information sent by the CLI |
| --- | --- |
| Connect and approve | Short computer name, requested clients and a temporary polling secret. The browser opens the approval page with the displayed code in the URL fragment. |
| Start listening or report a failed launch | CLI version, operating system, CPU architecture and agent version when available. |
| Wait for work | One outbound request per available agent, authenticated with its connection token. The server normally answers within five minutes. |
| Reserve and report | Delivery ID, receipt, request ID and outcome. A report can include `not_shown` or a failure code such as `signed_out`. |
| Disconnect or replace a connection | A revocation request authenticated with the relevant token. |

The CLI includes its version in the user agent. Its bridge requests carry no task briefs, prompts, results, file paths or raw error text. Claude Code and Codex communicate separately with their providers and Federia. Codex starts a short initial turn before the task message. Claude can use Remote Control to display the session.

To trace the requests, inspect [server.go](cmd/federia/server.go) and the calls in [connect.go](cmd/federia/connect.go), [run.go](cmd/federia/run.go) and [disconnect.go](cmd/federia/disconnect.go). From a Git checkout, list the calls with the following command.

```sh
git grep -nE '(call(Context)?|client\.Do)\(' -- '*.go' ':!*_test.go'
```

## Local access and credentials

- [Configuration](cmd/federia/config.go) lives in `~/.federia/config.json`. It includes the saved command search path and tokens for active, unfinished and superseded connections. On Unix the CLI sets directory mode `0700` and file mode `0600` when saving. On Windows access depends on the permissions inherited from your profile. Keep this directory private.
- A connection token can list waiting task IDs, receive delivery identifiers and the space name or case title, report launches and revoke that connection. It cannot retrieve task briefs or client MCP credentials. [Client commands](cmd/federia/clients.go) handle sign-in and the Federia MCP entry.
- To confirm launches, [run.go](cmd/federia/run.go) reads Claude session metadata from `~/.claude/sessions/` and scans the matching Codex transcript under `~/.codex/sessions/` for the queued turn. [capacity.go](cmd/federia/capacity.go) also checks Claude session metadata. The CLI keeps counters in `claude-wakes/` and `codex-wakes/` under `~/.federia/`. Background logs in `run.log` may contain task IDs, local paths and client diagnostics.
- [Task folders](cmd/federia/tasks.go) under `~/.federia/tasks/` are temporary. A listener restart can remove folders for Claude processes known to have ended. Disconnect can delete untracked folders, including Codex work, even if a conversation is still open. Tracked live Claude sessions and folders held open on Windows can delay cleanup until a later run. Save files elsewhere.
- [Startup](cmd/federia/autostart.go) uses a per-user LaunchAgent on macOS, a systemd user unit on Linux or a Run value on Windows. The CLI needs no administrator privileges. [Windows startup](cmd/federia/hidden_windows.go) launches a hidden listener. [Unix](cmd/federia/process_unix.go) and [Windows](cmd/federia/process_windows.go) use different file locks to prevent duplicate listeners.

## Revocation and recovery

[Disconnect](cmd/federia/disconnect.go) tries to disable startup, revoke wake and MCP access for every saved connection, clear local credentials and logs, and remove installed Federia entries from the clients. Existing conversations stay open and can still use other tools. The executable and any legacy `~/Federia` files remain.

A temporary `~/.federia.disconnect` file holds credentials during cleanup so an interrupted disconnect can resume. Protect it like the configuration. Empty `~/.federia.lock` and `~/.federia.disconnect.lock` files can remain. If the server is unreachable, local cleanup can finish without confirming revocation. Check Agents in Federia and the clients’ MCP settings. See [recovery instructions](docs/troubleshooting.md).

## Verify a download

The installer checks SHA-256 against the same release. For independent provenance verification, use GitHub CLI to check the attestation from the [release workflow](.github/workflows/release.yml). Inspect the reported repository, workflow and commit. To check a file before running it, download the appropriate [release asset](https://github.com/tbso-hq/federia-cli/releases/latest) and substitute its path below.

**macOS or Linux**

```sh
gh attestation verify ~/.local/bin/federia --repo tbso-hq/federia-cli
```

**Windows PowerShell**

```powershell
gh attestation verify "$env:LOCALAPPDATA\Federia\federia.exe" --repo tbso-hq/federia-cli
```

### Reproduce a release

Use Git, GitHub CLI, the Go toolchain specified by the release’s `go.mod` and a POSIX shell with `sha256sum` or `shasum`. On Windows use Git Bash. Start in an empty directory. Replace the first command with `tag=vX.Y.Z` using the exact published tag if you want an older version.

```sh
tag=$(gh release view --repo tbso-hq/federia-cli --json tagName --jq .tagName)
(
  set -eu
  test -n "$tag"
  git clone https://github.com/tbso-hq/federia-cli
  cd federia-cli
  git switch --detach "refs/tags/$tag"
  ./build.sh "$tag"
  remote=$(mktemp -d)
  gh release download "$tag" --repo tbso-hq/federia-cli --dir "$remote"
  diff -rq dist "$remote"
)
```

The build recreates `dist/`. A silent `diff` with exit code zero confirms that the six binaries, both installers and `SHA256SUMS` match. Keep the checkout clean and use default Go build settings. A source archive lacks the Git metadata used for the embedded version. For local development use the [README build commands](README.md#build-and-test). CI uses `./build.sh --snapshot` on untagged changes. Its installers are for local testing only.

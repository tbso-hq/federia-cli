# Federia CLI changes

[Update by running the installer again](README.md#install-and-connect). Run only the first line for your platform. On Windows, sign out and back in. Restart any foreground listener. You do not need to reconnect for an ordinary update.

## [v0.1.9](https://github.com/tbso-hq/federia-cli/releases/tag/v0.1.9)

- Claude Code now opens the parent folder for a [workspace trust review](docs/troubleshooting.md#claude-code-reports-workspace-not-trusted) during interactive setup. If you already use Claude Code, run `federia setup-claude` after updating to review that folder without reconnecting.
- Each task still starts in its own folder. If Claude blocks a launch, the local log explains how to review trust and request another wake.
- For source builds, use `go build -o ./dist/federia ./cmd/federia` from the repository root. See [Build and test](README.md#build-and-test).

## [v0.1.8](https://github.com/tbso-hq/federia-cli/releases/tag/v0.1.8)

- Help and invalid arguments leave your connections and task files untouched. On older versions, use only the top-level `federia --help` for help. Extra arguments after `disconnect` can trigger a real disconnect.
- A failed Claude welcome conversation no longer prevents background startup. If sign-in stops partway through setup, the CLI explains how to retry or revoke access.
- Release builds verify that the tag, executable version and installers agree.

## [v0.1.7](https://github.com/tbso-hq/federia-cli/releases/tag/v0.1.7)

- Each task gets its own temporary working folder. Save any files you want to keep elsewhere.
- Claude Code gets two pre-approved Federia tools for taking a task and submitting its result. Review your space’s sharing settings before connecting.
- Codex now checks that the queued turn started. The listener also limits simultaneous Claude sessions and the rate of new Codex conversations.

# Federia CLI changes

[Update by running the installer again](README.md#install-and-connect). Run only the first line for your platform. On Windows, sign out and back in. Restart any foreground listener. You do not need to reconnect for an ordinary update.

## Unreleased

- Claude Code users can review workspace trust during setup or run `federia setup-claude` after updating. Existing connections stay in place.
- Help and invalid arguments leave your connections and task files untouched. On older versions, use only the top-level `federia --help` for help. Extra arguments after `disconnect` can trigger a real disconnect.
- A failed Claude welcome conversation no longer prevents background startup. If sign-in stops partway through setup, the CLI explains how to retry or revoke access.
- Release builds verify that the tag, executable version and installers agree.

## [v0.1.7](https://github.com/tbso-hq/federia-cli/releases/tag/v0.1.7)

- Each task gets its own temporary working folder. Save any files you want to keep elsewhere.
- Claude Code gets two pre-approved Federia tools for taking a task and submitting its result. Review your space’s sharing settings before connecting.
- Codex now checks that the queued turn started. The listener also limits simultaneous Claude sessions and the rate of new Codex conversations.

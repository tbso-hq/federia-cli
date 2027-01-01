#!/bin/sh
# Installs the Federia CLI for your user: downloads one program from this GitHub release,
# checks its SHA-256 and copies it to ~/.local/bin. An update refreshes the connected background service.
set -eu

version=unreleased # set by the release
release="https://github.com/tbso-hq/federia-cli/releases/download/$version"

case "$(uname -s)" in
  Darwin) system=darwin ;;
  Linux) system=linux ;;
  *) echo 'On Windows, use install.ps1. Other systems are not supported.' >&2; exit 1 ;;
esac
case "$(uname -m)" in
  arm64 | aarch64) arch=arm64 ;;
  x86_64 | amd64) arch=amd64 ;;
  *) echo 'This processor is not supported.' >&2; exit 1 ;;
esac
file="federia-$system-$arch"

mkdir -p "$HOME/.local/bin"
folder=$(mktemp -d "$HOME/.local/bin/.federia-install.XXXXXX")
trap 'rm -rf "$folder"' EXIT
cd "$folder"
curl --proto '=https' --proto-redir '=https' -fsSLO "$release/$file"
curl --proto '=https' --proto-redir '=https' -fsSLO "$release/SHA256SUMS"
verify() {
  if command -v sha256sum > /dev/null; then sha256sum -c "$1"; else shasum -a 256 -c "$1"; fi
}
printf '%s  SHA256SUMS\n' 'SUMS_SHA256' > manifest
verify manifest
grep " $file\$" SHA256SUMS > expected
verify expected

chmod 755 "$file"
mv -f "$file" "$HOME/.local/bin/federia"
echo "Installed $HOME/.local/bin/federia ($version)."
if [ ! -f "$HOME/.federia/config.json" ]; then
  echo 'Next, run ~/.local/bin/federia connect'
  exit 0
fi
echo 'If you use Claude Code, review task folder trust once with ~/.local/bin/federia setup-claude'
if [ "$system" = linux ]; then
  systemctl --user try-restart federia || echo 'To use the update, restart Federia or sign out and back in.' >&2
else
  service="gui/$(id -u)/ai.federia.cli"
  if launchctl print "$service" >/dev/null 2>&1; then
    launchctl kickstart -k "$service" || echo 'To use the update, sign out and back in.' >&2
  fi
fi

#!/bin/sh
# Installs the Federia CLI for your user: downloads one program from this GitHub release,
# checks its SHA-256 and copies it to ~/.local/bin. It starts nothing and changes no other file.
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

folder=$(mktemp -d)
trap 'rm -rf "$folder"' EXIT
cd "$folder"
curl -fsSLO "$release/$file"
curl -fsSLO "$release/SHA256SUMS"
grep " $file\$" SHA256SUMS > expected
if command -v sha256sum > /dev/null; then sha256sum -c expected; else shasum -a 256 -c expected; fi

chmod 755 "$file"
mkdir -p "$HOME/.local/bin"
mv "$file" "$HOME/.local/bin/federia"
echo "Installed $HOME/.local/bin/federia ($version). Next, run:"
echo
echo '  ~/.local/bin/federia connect'

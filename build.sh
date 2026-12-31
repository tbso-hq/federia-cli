#!/bin/sh
# Builds every published file of a version into dist/. The same tag gives the same bytes on any computer.
set -eu
version=${1-}
export LC_ALL=C
# grep matches individual lines. Reject line breaks before checking the whole argument.
if [ "$#" -ne 1 ] || [ "$version" != "${version%%[!v0-9.]*}" ] ||
   ! printf '%s\n' "$version" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'; then
  echo "invalid version: expected vMAJOR.MINOR.PATCH" >&2
  exit 1
fi
changes=$(git status --porcelain --untracked-files=normal)
if [ -n "$changes" ]; then
  echo "release builds require a clean working tree" >&2
  exit 1
fi
rm -rf dist
mkdir dist
export GOTOOLCHAIN="go$(sed -n 's/^go //p' go.mod)" # exactly this version, downloaded by Go if needed
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64 windows/arm64 windows/amd64; do
  system=${target%/*} arch=${target#*/} extension=
  [ "$system" = windows ] && extension=.exe
  CGO_ENABLED=0 GOOS=$system GOARCH=$arch go build -trimpath -buildvcs=true -o "dist/federia-$system-$arch$extension" .
done
sed "s/^version=unreleased.*/version=$version/" install.sh > dist/install.sh
sed "s/^\$version = 'unreleased'.*/\$version = '$version'/" install.ps1 > dist/install.ps1
cd dist
{ sha256sum federia-* 2> /dev/null || shasum -a 256 federia-*; } | sed 's/ \*/  /' > SHA256SUMS # Windows adds a star

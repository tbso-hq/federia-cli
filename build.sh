#!/bin/sh
# Builds every published file of a version into dist/. The same tag gives the same bytes on any computer.
set -eu
version=${1-}
export LC_ALL=C
# grep matches individual lines. Reject line breaks before checking the whole argument.
if [ "$#" -eq 1 ] && [ "$version" = --snapshot ]; then
  version=unreleased
elif [ "$#" -ne 1 ] || [ "$version" != "${version%%[!v0-9.]*}" ] ||
   ! printf '%s\n' "$version" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'; then
  echo "invalid version: expected vMAJOR.MINOR.PATCH or --snapshot" >&2
  exit 1
fi
changes=$(git status --porcelain --untracked-files=normal)
if [ -n "$changes" ]; then
  echo "release builds require a clean working tree" >&2
  exit 1
fi
if [ "$version" != unreleased ]; then
  tagged=$(git rev-parse --verify --quiet "refs/tags/$version^{commit}") || tagged=
  if [ "$tagged" != "$(git rev-parse HEAD)" ]; then
    echo "expected tag $version at HEAD" >&2
    exit 1
  fi
fi
rm -rf dist
mkdir dist
export GOTOOLCHAIN="go$(sed -n 's/^go //p' go.mod)" # exactly this version, downloaded by Go if needed
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64 windows/arm64 windows/amd64; do
  system=${target%/*} arch=${target#*/} extension=
  [ "$system" = windows ] && extension=.exe
  file="dist/federia-$system-$arch$extension"
  CGO_ENABLED=0 GOOS=$system GOARCH=$arch go build -trimpath -buildvcs=true -o "$file" ./cmd/federia
  # Multiple tags can point to one commit. Check the version the CLI will print.
  if [ "$version" != unreleased ] && [ "$(go version -m "$file" | awk '$1 == "mod" { print $3 }')" != "$version" ]; then
    echo "$file does not report $version" >&2
    exit 1
  fi
done
(
  cd dist
  { sha256sum federia-* 2> /dev/null || shasum -a 256 federia-*; } | sed 's/ \*/  /' > SHA256SUMS # Windows adds a star
)
digest=$(sha256sum dist/SHA256SUMS 2>/dev/null || shasum -a 256 dist/SHA256SUMS)
pin=$(printf '%s\n' "$digest" | cut -d ' ' -f 1)
printf '%s\n' "$pin" | grep -Eq '^[0-9a-f]{64}$'
sed "s/^version=unreleased.*/version=$version/; s/SUMS_SHA256/$pin/" install.sh > dist/install.sh
sed "s/^\$version = 'unreleased'.*/\$version = '$version'/; s/SUMS_SHA256/$pin/" install.ps1 > dist/install.ps1

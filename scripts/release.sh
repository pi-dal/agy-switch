#!/bin/sh
# Build the universal (arm64 + x86_64) macOS binary for a tag, package it, and
# optionally attach it to the tag's GitHub release.
#   usage: scripts/release.sh vX.Y.Z [--upload]
# Output: dist/agy-switch-X.Y.Z-darwin-universal.tar.gz (+ .sha256)
set -eu
tag=${1:?usage: scripts/release.sh vX.Y.Z [--upload]}
ver=${tag#v}
root=$(git rev-parse --show-toplevel)
out="$root/dist"
work=$(mktemp -d)
trap 'git -C "$root" worktree remove --force "$work/src" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

git -C "$root" worktree add --detach -q "$work/src" "$tag"
cd "$work/src"
for arch in arm64 amd64; do
  CGO_ENABLED=0 GOOS=darwin GOARCH=$arch \
    go build -trimpath -ldflags "-s -w -X main.version=$ver" -o "$work/agy-switch-$arch" .
done
mkdir -p "$work/pkg" "$out"
lipo -create -output "$work/pkg/agy-switch" "$work/agy-switch-arm64" "$work/agy-switch-amd64"
codesign --force --sign - "$work/pkg/agy-switch" # ad-hoc; required to run on Apple Silicon
cp LICENSE README.md "$work/pkg/"

asset="agy-switch-$ver-darwin-universal.tar.gz"
COPYFILE_DISABLE=1 tar -C "$work/pkg" -czf "$out/$asset" agy-switch LICENSE README.md
(cd "$out" && shasum -a 256 "$asset" | tee "$asset.sha256")

if [ "${2:-}" = "--upload" ]; then
  gh release upload "$tag" "$out/$asset" "$out/$asset.sha256" --clobber
fi

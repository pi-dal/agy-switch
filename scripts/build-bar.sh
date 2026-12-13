#!/bin/bash
# Build the universal menu bar frontend. Homebrew supplies the CLI at runtime.
set -euo pipefail
version=${1:-0.0.0}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo 'usage: scripts/build-bar.sh [X.Y.Z]' >&2; exit 2; }
cd "$(dirname "$0")/../menubar"
out="$PWD/../dist/menubar"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
app="$work/Agy Switch Bar.app"
bin="$app/Contents/MacOS/agy-switch-bar"
icons="$work/AppIcon.iconset"
mkdir -p "$out" "$icons" "$app/Contents/Resources" "$(dirname "$bin")"
cp Info.plist "$app/Contents/Info.plist"
for key in CFBundleShortVersionString CFBundleVersion; do
  plutil -replace "$key" -string "$version" "$app/Contents/Info.plist"
done
for size in 16 32 128 256 512; do
  sips -z "$size" "$size" assets/AppIcon.png --out "$icons/icon_${size}x$size.png" >/dev/null
  sips -z "$((size*2))" "$((size*2))" assets/AppIcon.png --out "$icons/icon_${size}x$size@2x.png" >/dev/null
done
iconutil -c icns "$icons" -o "$app/Contents/Resources/AppIcon.icns"
cp ../LICENSE "$app/Contents/Resources/"
for arch in arm64 amd64; do
  CGO_ENABLED=1 GOOS=darwin GOARCH=$arch MACOSX_DEPLOYMENT_TARGET=13.0 \
    go build -mod=readonly -trimpath -ldflags "-s -w -X main.version=$version" -o "$work/$arch" .
done
lipo -create "$work/arm64" "$work/amd64" -output "$bin"
lipo "$bin" -verify_arch arm64 x86_64
codesign --force --sign - "$app"
codesign --verify --deep --strict "$app"
test "$("$bin" --version)" = "Agy Switch Bar $version"
asset="agy-switch-bar-$version-darwin-universal.zip"
ditto -c -k --keepParent "$app" "$out/$asset"
(cd "$out" && shasum -a 256 "$asset" | tee "$asset.sha256")
rm -rf "$out/Agy Switch Bar.app"
mv "$app" "$out/"

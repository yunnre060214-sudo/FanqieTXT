#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
if [[ $(uname -s) != Darwin || $(uname -m) != arm64 ]]; then
  printf '%s\n' '请在 Apple 芯片 Mac 上运行此打包脚本。' >&2
  exit 1
fi

version=$(<VERSION)
if [[ ! $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  printf '%s\n' 'VERSION 必须是三段数字版本号。' >&2
  exit 1
fi
mkdir -p dist
build=$(mktemp -d dist/.package.XXXXXXXX)
trap 'rm -rf -- "$build"' EXIT
app="$build/FanqieTXT.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources/Licenses"
cp scripts/Info.plist "$app/Contents/Info.plist"
cp licenses/*.txt "$app/Contents/Resources/Licenses/"
cp scripts/FanqieTXT.icns "$app/Contents/Resources/"
/usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $version" "$app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Set :CFBundleVersion $version" "$app/Contents/Info.plist"

CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -mod=vendor -trimpath -buildvcs=true -ldflags='-s -w' -o "$app/Contents/MacOS/FanqieTXT" .
[[ $("$app/Contents/MacOS/FanqieTXT" --version) == "$version" ]]
codesign --force --sign - --timestamp=none "$app"
codesign --verify --strict "$app"

asset="FanqieTXT-macOS-Apple-Silicon-v$version.zip"
ditto -c -k --sequesterRsrc --keepParent "$app" "$build/$asset"
mv "$build/$asset" "dist/$asset"
(cd dist && shasum -a 256 "$asset" > SHA256SUMS.txt)

#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
version=$(<VERSION)
[[ $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
mkdir -p dist
build=$(mktemp -d dist/.cross-package.XXXXXXXX)
trap 'rm -rf -- "$build"' EXIT
app="$build/FanqieTXT.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources/Licenses"
cp licenses/*.txt "$app/Contents/Resources/Licenses/"
cp scripts/FanqieTXT.icns "$app/Contents/Resources/"
python3 - "$app" "$version" <<'PY'
import pathlib
import plistlib
import sys

info = plistlib.loads(pathlib.Path("scripts/Info.plist").read_bytes())
info["CFBundleVersion"] = info["CFBundleShortVersionString"] = sys.argv[2]
pathlib.Path(sys.argv[1], "Contents", "Info.plist").write_bytes(plistlib.dumps(info))
PY

CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -mod=vendor -trimpath -buildvcs=true -ldflags='-s -w' -o "$app/Contents/MacOS/FanqieTXT" .

signer="apple-codesign-0.29.0-x86_64-unknown-linux-musl"
archive="$signer.tar.gz"
curl --fail --silent --show-error --location --max-time 90 \
  "https://github.com/indygreg/apple-platform-rs/releases/download/apple-codesign/0.29.0/$archive" -o "$build/$archive"
printf '%s  %s\n' 'dbe85cedd8ee4217b64e9a0e4c2aef92ab8bcaaa41f20bde99781ff02e600002' "$build/$archive" | sha256sum --check
tar -xzf "$build/$archive" -C "$build"
"$build/$signer/rcodesign" sign "$app"
python3 scripts/verify-adhoc.py "$app"

asset="FanqieTXT-macOS-Apple-Silicon-v$version.zip"
(cd "$build" && zip -qr "$asset" FanqieTXT.app)
mv "$build/$asset" "dist/$asset"
(cd dist && sha256sum "$asset" > SHA256SUMS.txt && sha256sum --check SHA256SUMS.txt && unzip -tq "$asset")

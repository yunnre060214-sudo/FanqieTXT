#!/bin/bash
set -euo pipefail

zip_file=$1
image=$2
icon="$(cd "$(dirname "$0")" && pwd)/volume-icon.png"
work=$(mktemp -d)
mounted=false
cleanup() {
  if [[ $mounted == true ]]; then
    if ! hdiutil detach "$work/mounted" >/dev/null; then
      printf 'Please detach the temporary volume at %s\n' "$work/mounted" >&2
      return 1
    fi
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT

stage="$work/volume"
unzip -q "$zip_file" -d "$stage"
app="$stage/FanqieTXT.app"
test -x "$app/Contents/MacOS/FanqieTXT"

if [[ ! -f $image ]]; then
  case "$(uname -s)/$(uname -m)" in
    Darwin/arm64)
      platform=Darwin_arm64
      digest=b3d3e450b0fd40d809d5570cc0fed88f2c25b6438bf92685370e1efc0305dc36
      ;;
    Linux/x86_64)
      platform=Linux_x86_64
      digest=7ddd2945ed0ad6ac7822796a516daa3df8b4b76fdfa3dc1ad17d7f610796d7ef
      ;;
    *)
      printf 'Unsupported DMG build platform\n' >&2
      exit 1
      ;;
  esac
  archive="$work/zapp_$platform.tar.gz"
  curl --fail --silent --show-error --location --max-time 90 \
    "https://github.com/Ironpark/zapp/releases/download/v1.7.1/zapp_$platform.tar.gz" -o "$archive"
  printf '%s  %s\n' "$digest" "$archive" | shasum -a 256 -c
  tar -xzf "$archive" -C "$work" zapp
  "$work/zapp" dmg --no-config --no-sign --no-notarize --app "$app" \
    --icon "$icon" --use-original-icon --title FanqieTXT --fs hfsplus --format udzo --out "$image"
fi

if [[ $(uname -s) == Darwin ]]; then
  hdiutil verify "$image"
  mkdir "$work/mounted"
  hdiutil attach -readonly -nobrowse -mountpoint "$work/mounted" "$image"
  mounted=true
  [[ $(readlink "$work/mounted/Applications") == /Applications ]]
  test -x "$work/mounted/FanqieTXT.app/Contents/MacOS/FanqieTXT"
  diff -r "$app" "$work/mounted/FanqieTXT.app"
else
  seven_zip=$(command -v 7zz || command -v 7z)
  "$seven_zip" t -bso0 -bsp0 "$image"
  listing=$("$seven_zip" l -slt "$image")
  awk '
    /^Path = / { application_link = ($0 == "Path = FanqieTXT/Applications") }
    /^Mode = l/ && application_link { found = 1 }
    END { exit !found }
  ' <<< "$listing"
  [[ $("$seven_zip" x -so "$image" 'FanqieTXT/Applications') == /Applications ]]
  "$seven_zip" x -y -bso0 -bsp0 "-o$work/extracted" "$image" 'FanqieTXT/FanqieTXT.app'
  extracted="$work/extracted/FanqieTXT/FanqieTXT.app"
  test -x "$extracted/Contents/MacOS/FanqieTXT"
  diff -r "$app" "$extracted"
fi

(
  cd "$(dirname "$image")"
  file=$(basename "$image")
  shasum -a 256 "$file" > "$file.sha256"
  shasum -a 256 -c "$file.sha256"
)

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

if [[ $(uname -s) == Darwin ]]; then
  if [[ ! -f $image ]]; then
    ln -s /Applications "$stage/Applications"
    hdiutil create -volname FanqieTXT -srcfolder "$stage" -fs HFS+ -format UDZO "$image"
  fi
  hdiutil verify "$image"
  mkdir "$work/mounted"
  hdiutil attach -readonly -nobrowse -mountpoint "$work/mounted" "$image"
  mounted=true
  [[ $(readlink "$work/mounted/Applications") == /Applications ]]
  test -x "$work/mounted/FanqieTXT.app/Contents/MacOS/FanqieTXT"
  diff -r "$app" "$work/mounted/FanqieTXT.app"
else
  if [[ ! -f $image ]]; then
    archive="$work/zapp_Linux_x86_64.tar.gz"
    curl --fail --silent --show-error --location --max-time 90 \
      https://github.com/Ironpark/zapp/releases/download/v1.7.1/zapp_Linux_x86_64.tar.gz -o "$archive"
    printf '%s  %s\n' '7ddd2945ed0ad6ac7822796a516daa3df8b4b76fdfa3dc1ad17d7f610796d7ef' "$archive" | sha256sum --check
    tar -xzf "$archive" -C "$work" zapp
    "$work/zapp" dmg --no-config --no-sign --no-notarize --app "$app" \
      --icon "$icon" --title FanqieTXT --fs hfsplus --format udzo --out "$image"
  fi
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

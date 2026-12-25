#!/usr/bin/env bash
# Native macOS notifications under the skill's own name and icon (the reply arrow with the amber check).
#   notifier.sh send <title> <subtitle> <body> <group> [<on-click command>]
#   notifier.sh window <json file>   an alert window that stays until its messages are handled; prints
#                                    their ids, a line at a time (see window.swift)
#   notifier.sh status | request     the app's notification permission as JSON; request asks the user for it first
#   notifier.sh settings             opens the app's page in System Settings > Notifications
#   notifier.sh build
# Exit 0 means the notification was handed to the app; 1 means it is unavailable here (not macOS, no swiftc, or the
# build failed), so the caller falls back to its terminal or osascript notification.
# The app is built from scripts/notifier/*.swift with the system swiftc on first use, and rebuilt when it was made from
# other sources (another copy of the skill builds the same app) or the console language renames it. It lives in ~/Applications because macOS only grants notification
# permission to an app bundle that Launch Services registers (a temporary directory was refused). It shows no Dock
# icon and does not stay running: it posts one notification and quits, and a click relaunches it to run the command.
set -u
scripts_dir="$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
src="$scripts_dir/notifier"
app="${SLACK_AUTOPILOT_NOTIFIER_APP:-$HOME/Applications/SlackReview.app}"
# Notification Center caches an app's icon by bundle id, and early prototypes used local.slack-autopilot.notifier with
# a different icon; a new id makes macOS read the current one. Changing it again asks the user for permission again.
bundle_id="local.slack-autopilot.reminders"
lsregister=/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister

display_name() {
  local name
  name="$(bash "$scripts_dir/autopilot.sh" notify message title 2>/dev/null)"
  printf '%s' "${name:-Slack draft console}"
}

available() {
  [ "$(uname -s)" = Darwin ] && command -v swiftc >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1 \
    && command -v codesign >/dev/null 2>&1 && command -v plutil >/dev/null 2>&1
}

source_hash() { cat "$src"/*.swift | cksum | tr ' ' '-'; }

# build_key identifies what a build is made from (the sources, the bundle id and the display name), so a failed build is
# not retried on every send: it is retried only once the sources or the name change.
build_key() { printf '%s %s %s' "$(source_hash)" "$bundle_id" "$1"; }

needs_build() {
  [ -x "$app/Contents/MacOS/notifier" ] || return 0
  [ "$(plutil -extract SourceHash raw -o - "$app/Contents/Info.plist" 2>/dev/null)" != "$(source_hash)" ] && return 0
  [ "$(plutil -extract CFBundleIdentifier raw -o - "$app/Contents/Info.plist" 2>/dev/null)" != "$bundle_id" ] && return 0
  [ "$(plutil -extract CFBundleDisplayName raw -o - "$app/Contents/Info.plist" 2>/dev/null)" != "$1" ]
}

build() {
  local name="$1" tmp out s d
  tmp="$(mktemp -d)" || return 1
  out="$tmp/SlackReview.app/Contents"
  mkdir -p "$out/MacOS" "$out/Resources" "$tmp/icon.iconset" || { rm -rf "$tmp"; return 1; }
  if ! { swiftc -O "$src/icon.swift" -o "$tmp/icon" && "$tmp/icon" "$tmp/icon.png" \
    && swiftc -O "$src/notifier.swift" "$src/window.swift" "$src/designs.swift" "$src/main.swift" -o "$out/MacOS/notifier"; } >"$tmp/build.log" 2>&1; then
    echo "notifier build failed:" >&2; tail -5 "$tmp/build.log" >&2; rm -rf "$tmp"; return 1
  fi
  for s in 16 32 128 256 512; do
    d=$((s * 2))
    sips -z "$s" "$s" "$tmp/icon.png" --out "$tmp/icon.iconset/icon_${s}x${s}.png" >/dev/null &&
      sips -z "$d" "$d" "$tmp/icon.png" --out "$tmp/icon.iconset/icon_${s}x${s}@2x.png" >/dev/null || { rm -rf "$tmp"; return 1; }
  done
  iconutil -c icns "$tmp/icon.iconset" -o "$out/Resources/AppIcon.icns" || { rm -rf "$tmp"; return 1; }
  cat >"$out/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>$bundle_id</string>
<key>SourceHash</key><string>$(source_hash)</string>
<key>CFBundleName</key><string>SlackReview</string>
<key>CFBundleDisplayName</key><string></string>
<key>CFBundleExecutable</key><string>notifier</string>
<key>CFBundleIconFile</key><string>AppIcon</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>1.0</string>
<key>CFBundleVersion</key><string>1</string>
<key>LSUIElement</key><true/>
<key>LSMinimumSystemVersion</key><string>11.0</string>
</dict></plist>
EOF
  # The name goes in through plutil, not the heredoc, so any character in a translation is stored as is.
  plutil -replace CFBundleDisplayName -string "$name" "$out/Info.plist" &&
    codesign --force --sign - "$tmp/SlackReview.app" >/dev/null 2>&1 || { rm -rf "$tmp"; return 1; }
  mkdir -p "$(dirname "$app")" && rm -rf "$app.old" && { [ ! -e "$app" ] || mv "$app" "$app.old"; } &&
    mv "$tmp/SlackReview.app" "$app" || { rm -rf "$tmp"; return 1; }
  rm -rf "$app.old" "$tmp"
  [ -x "$lsregister" ] && "$lsregister" -f "$app" >/dev/null 2>&1
  return 0
}

ensure_built() {
  available || return 1
  local name key failed="${app%.app}.build-failed"
  name="$(display_name)"
  needs_build "$name" || return 0
  key="$(build_key "$name")"
  [ -f "$failed" ] && [ "$(cat "$failed" 2>/dev/null)" = "$key" ] && return 1
  if build "$name"; then
    rm -f "$failed"
  else
    printf '%s' "$key" >"$failed" 2>/dev/null
    return 1
  fi
}

case "${1:-}" in
  build)
    ensure_built
    ;;
  send)
    [ $# -ge 5 ] || { echo "usage: notifier.sh send <title> <subtitle> <body> <group> [<on-click command>]" >&2; exit 2; }
    ensure_built || exit 1
    set -- "$2" "$3" "$4" "$5" "${6:-}"
    args=(--title "$1" --subtitle "$2" --body "$3" --group "$4")
    [ -n "$5" ] && args+=(--on-click "$5")
    open -g -n "$app" --args "${args[@]}"
    ;;
  window)
    [ $# -eq 2 ] || { echo "usage: notifier.sh window <json file>" >&2; exit 2; }
    ensure_built || exit 1
    # Run directly, not through open, so the answer comes back on stdout; exec, so the window sees its server die.
    exec "$app/Contents/MacOS/notifier" --window "$2"
    ;;
  status | request)
    ensure_built || exit 1
    "$app/Contents/MacOS/notifier" --permission "$1" || exit 3
    ;;
  settings)
    open "x-apple.systempreferences:com.apple.Notifications-Settings.extension?id=$bundle_id"
    ;;
  *)
    echo "usage: notifier.sh send <title> <subtitle> <body> <group> [<on-click command>] | window <json file> | status | request | settings | build" >&2
    exit 2
    ;;
esac

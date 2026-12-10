#!/usr/bin/env bash
# Sends a terminal notification (OSC 9, shown by iTerm2 and similar) as soon as a draft appears in the pending queue
# (or changes), then repeats at the reminder interval while it stays pending. The switch and the interval live in the
# database (`autopilot.sh notify`, or N / i in the console) and are re-read every loop.
# The notification is written straight to a tmux client's tty (no allow-passthrough needed): the client of
# $NAG_SESSION if set, otherwise the most recently active client; without tmux it falls back to a macOS notification.
# Every loop it also sends drafts whose auto-send countdown has ended (`autopilot.sh autosend due`) and notifies each one.
# Drafts being sent get no review reminder; once stuck in sending (5 min or more) it asks the user to check Slack instead.
# Notification text comes from `autopilot.sh notify message` in the console language (`autopilot.sh lang`).
set -u
scripts_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
declare -A last_sent

# nag_text prints a notification's text: nag_text <kind> [<id> [<to>]]. It fails on an unknown kind.
nag_text() {
  bash "$scripts_dir/autopilot.sh" notify message "$@"
}

# notify_kind looks up the text for a kind and sends it. If the lookup fails (an older binary, a failed rebuild),
# it still sends a plain English line, so failed / uncertain auto-send alerts are never lost.
notify_kind() {
  local msg
  if ! msg="$(nag_text "$@")" || [ -z "$msg" ]; then
    echo "$(date +%T) no notification text for: $*; sending a plain one"
    msg="Slack draft console: ${1:-} · ${2:-} (${3:-})"
  fi
  notify "$msg"
}

notify() {
  local msg="$1" tty title
  tty=""
  if [ -n "${NAG_SESSION:-}" ]; then
    tty=$(tmux list-clients -F '#{session_name} #{client_tty}' 2>/dev/null | awk -v s="$NAG_SESSION" '$1==s{print $2; exit}')
  fi
  [ -z "$tty" ] && tty=$(tmux list-clients -F '#{client_activity} #{client_tty}' 2>/dev/null | sort -rn | awk 'NR==1{print $2}')
  if [ -n "$tty" ] && [ -w "$tty" ]; then
    printf '\033]9;%s\a' "$msg" >"$tty"
    echo "$(date +%T) notified via $tty: $msg"
  else
    # The message and title are arguments, never part of the script, so quotes in names cannot inject AppleScript.
    title="$(nag_text title 2>/dev/null)" && [ -n "$title" ] || title="Slack draft console"
    osascript -e 'on run argv' -e 'display notification (item 1 of argv) with title (item 2 of argv)' -e 'end run' "$msg" "$title" 2>/dev/null
    echo "$(date +%T) notified via osascript: $msg"
  fi
}

enabled=""
NAG_EVERY=""
while true; do
  # Auto-send runs every loop whatever the reminder switch says, and so do its result notifications. The possibly-empty
  # field (to) goes last in every TSV read below: read collapses consecutive tabs.
  due_json="$(bash "$scripts_dir/autopilot.sh" autosend due --json)" || true
  if [ -n "$due_json" ] && [ "$due_json" != "[]" ]; then
    echo "$(date +%T) autosend due: $due_json"
    while IFS=$'\t' read -r status id to; do
      [ -z "$id" ] && continue
      case "$status" in
        sent | failed | posted-unrecorded | uncertain | skipped-stale) notify_kind "$status" "$id" "$to" ;;
      esac
    done < <(printf '%s' "$due_json" | jq -r '.[] | [.status, .id, .to] | @tsv' 2>/dev/null)
  fi
  now=$(date +%s)
  # If the settings cannot be read (database busy, bad value), keep the last values; never read yet means no reminder this round.
  if cfg="$(bash "$scripts_dir/autopilot.sh" notify status --json 2>/dev/null)" &&
    e="$(printf '%s' "$cfg" | jq -r '.enabled | if type == "boolean" then . else error("enabled missing") end')" &&
    n="$(printf '%s' "$cfg" | jq -r '.interval_seconds | if type == "number" then . else error("interval missing") end')"; then
    enabled="$e"
    NAG_EVERY="$n"
  else
    echo "$(date +%T) could not read reminder settings, keeping the last ones (enabled=${enabled:-unknown})"
  fi
  # Stuck-sending alerts fire even with reminders off (auto-send may have posted); only review reminders honor the switch.
  stuck_every="${NAG_EVERY:-180}"
  json="$(bash "$scripts_dir/autopilot.sh" draft list --status pending --json 2>/dev/null || echo '[]')"
  while IFS=$'\t' read -r status stuck id updated_at to; do
    [ -z "$id" ] && continue
    if [[ "$status" == "sending" ]]; then
      # In flight: nothing to review. Stuck (sending_stuck, 5 min or more): ask the user to check Slack.
      [[ "$stuck" == "true" ]] || continue
      key="stuck:${id}"
      prev="${last_sent[$key]:-0}"
      if (( prev == 0 || now - prev >= stuck_every )); then
        notify_kind stuck "$id" "$to"
        last_sent[$key]=$now
      fi
      continue
    fi
    [[ "$enabled" == "true" ]] || continue
    key="${id}:${updated_at}"
    prev="${last_sent[$key]:-0}"
    if (( prev == 0 || now - prev >= NAG_EVERY )); then
      if (( prev == 0 )); then
        notify_kind new "$id" "$to"
      else
        notify_kind waiting "$id" "$to"
      fi
      last_sent[$key]=$now
    fi
  done < <(printf '%s' "$json" | jq -r '.[] | [.status, (.sending_stuck // false | tostring), .id, .updated_at, .meta.to] | @tsv' 2>/dev/null)
  sleep 5
done

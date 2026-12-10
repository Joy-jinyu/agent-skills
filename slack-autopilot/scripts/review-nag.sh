#!/usr/bin/env bash
# Sends a terminal notification (OSC 9, shown by iTerm2 and similar) as soon as a draft appears in the pending queue
# (or changes), then repeats at the reminder interval while it stays pending. The switch and the interval live in the
# database (`autopilot.sh notify`, or N / i in the console) and are re-read every loop.
# The notification is written straight to a tmux client's tty (no allow-passthrough needed): the client of
# $NAG_SESSION if set, otherwise the most recently active client; without tmux it falls back to a macOS notification.
set -u
scripts_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
declare -A last_sent

notify() {
  local msg="$1" tty
  tty=""
  if [ -n "${NAG_SESSION:-}" ]; then
    tty=$(tmux list-clients -F '#{session_name} #{client_tty}' 2>/dev/null | awk -v s="$NAG_SESSION" '$1==s{print $2; exit}')
  fi
  [ -z "$tty" ] && tty=$(tmux list-clients -F '#{client_activity} #{client_tty}' 2>/dev/null | sort -rn | awk 'NR==1{print $2}')
  if [ -n "$tty" ] && [ -w "$tty" ]; then
    printf '\033]9;%s\a' "$msg" >"$tty"
    echo "$(date +%T) notified via $tty: $msg"
  else
    osascript -e "display notification \"$msg\" with title \"Slack draft console\"" 2>/dev/null
    echo "$(date +%T) notified via osascript: $msg"
  fi
}

enabled=""
NAG_EVERY=""
while true; do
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
  if [[ "$enabled" != "true" ]]; then
    sleep 5
    continue
  fi
  json="$(bash "$scripts_dir/autopilot.sh" draft list --status pending --json 2>/dev/null || echo '[]')"
  while IFS=$'\t' read -r id to updated_at; do
    [ -z "$id" ] && continue
    key="${id}:${updated_at}"
    prev="${last_sent[$key]:-0}"
    if (( prev == 0 || now - prev >= NAG_EVERY )); then
      if (( prev == 0 )); then
        notify "New Slack draft to review: ${id} (${to})"
      else
        notify "Slack draft still waiting: ${id} (${to})"
      fi
      last_sent[$key]=$now
    fi
  done < <(printf '%s' "$json" | jq -r '.[] | [.id, .meta.to, .updated_at] | @tsv' 2>/dev/null)
  sleep 5
done

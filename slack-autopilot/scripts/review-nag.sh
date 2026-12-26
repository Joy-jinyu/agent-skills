#!/usr/bin/env bash
# Sends a notification when drafts appear in the pending queue (or change), then reminds at the reminder interval
# while they stay pending. Drafts that arrive within NEW_DRAFT_WINDOW seconds of the first unannounced one are announced
# together: one draft gets its own card, several get one "N new drafts" notification naming the recipients. Each
# reminder round is a single "N drafts waiting for review" notification for every announced draft still pending (one
# draft gets its own card); a summary replaces the previous one of its kind. Drafts that left Pending meanwhile (sent,
# skipped, or superseded by a newer draft for the same conversation) are not announced. The switch and the interval
# live in the database (`autopilot.sh notify`, or N / i in the console) and are re-read every loop.
# On macOS with swiftc it is a native notification under the skill's own name and icon (scripts/notifier.sh), split into
# who and where, what happened, and the draft; a click opens the web console, or else brings the terminal draft console
# forward. Otherwise it is a terminal
# notification (OSC 9, shown by iTerm2 and similar) written straight to a tmux client's tty: the client of
# $NAG_SESSION if set, otherwise the most recently active client; without tmux it falls back to a macOS notification
# (elsewhere there is none, and the log says so).
# Every loop it also sends drafts whose auto-send countdown has ended (`autopilot.sh autosend due`) and notifies each one.
# Drafts being sent get no review reminder; once stuck in sending (5 min or more) it asks the user to check Slack instead.
# A draft whose task is with the agent (`autopilot.sh task`, queued or running for less than 4 hours: a task the agent
# forgot reads as stale and reminders resume) gets no review reminder either; when the task is done or failed it
# notifies once (`autopilot.sh task notify-due` records what was notified), whatever the reminder switch says.
# Notification text comes from `autopilot.sh notify message` in the console language (`autopilot.sh lang`).
# Auto-send results, stuck sends and task outcomes are always notified one by one.
# Test and tuning knobs (positive whole seconds; unset means the default, a bad value is logged and ignored):
# SLACK_AUTOPILOT_NAG_POLL_S (loop interval, 5), SLACK_AUTOPILOT_NAG_NEW_WINDOW_S (NEW_DRAFT_WINDOW, 10),
# SLACK_AUTOPILOT_NAG_EVERY_S (replaces the stored reminder interval).
set -u
scripts_dir="$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
declare -A last_sent
# knob_s prints the knob named $1 when it is a positive whole number, else the default $2 (logging a bad value).
knob_s() {
  local v="${!1:-}"
  if [ -n "$v" ] && ! [[ "$v" =~ ^[1-9][0-9]*$ ]]; then
    echo "$(date +%T) ignoring $1=$v (not a positive whole number of seconds); using ${2:-the stored value}" >&2
    v=""
  fi
  printf '%s' "${v:-$2}"
}
poll_every="$(knob_s SLACK_AUTOPILOT_NAG_POLL_S 5)"
NEW_DRAFT_WINDOW="$(knob_s SLACK_AUTOPILOT_NAG_NEW_WINDOW_S 10)"
every_override="$(knob_s SLACK_AUTOPILOT_NAG_EVERY_S "")"
# When the first draft not announced yet was seen; 0 while there is none.
new_since=0

# Exactly one review-nag runs per data directory. A new copy records itself in the pid file first (and gives up if it
# cannot), then stops the copy the file named before. Every loop exits once the file names another copy, which also
# settles two starts racing each other. A missing or empty file is not a takeover.
state_dir="${SLACK_AUTOPILOT_HOME:-$HOME/.slack-autopilot}"
pid_file="$state_dir/review-nag.pid"
old_pid="$(cat "$pid_file" 2>/dev/null || true)"
if ! { mkdir -p "$state_dir" && echo "$$" >"$pid_file.$$" && mv -f "$pid_file.$$" "$pid_file"; } 2>/dev/null; then
  rm -f "$pid_file.$$" 2>/dev/null
  echo "$(date +%T) cannot write $pid_file; not starting (the previous review-nag keeps running)" >&2
  exit 1
fi
# Only a bash process running a review-nag.sh script counts as a previous copy (not an editor or a pager on the file).
is_review_nag() {
  [[ "$(ps -o command= -p "$1" 2>/dev/null)" =~ ^[^[:space:]]*bash[[:space:]]+([^[:space:]]*/)?review-nag\.sh$ ]]
}
if [[ "$old_pid" =~ ^[0-9]+$ ]] && [ "$old_pid" != "$$" ] && is_review_nag "$old_pid"; then
  kill "$old_pid" 2>/dev/null || true
  echo "$(date +%T) asked the previous review-nag (pid $old_pid) to stop"
fi
# A stop request is honored between loops, so a send already under way still reports its result.
stop_requested=0
trap 'stop_requested=1' TERM INT

# nag_text prints a notification's text: nag_text <kind> [<id> [<to>]]. It fails on an unknown kind.
nag_text() {
  bash "$scripts_dir/autopilot.sh" notify message "$@"
}

# notify_kind looks up the text for a kind and sends it: notify_kind <kind> <id> [<to>], or a batch kind (new-batch,
# waiting-batch) with one or more ids. If the lookup fails (an older binary, a failed rebuild), it still sends a plain
# English line, so failed / uncertain auto-send alerts are never lost.
notify_kind() {
  native_notify "$@" && return 0
  local msg
  if ! msg="$(nag_text "$@")" || [ -z "$msg" ]; then
    echo "$(date +%T) no notification text for: $*; sending a plain one"
    case "${1:-}" in
      *-batch) msg="Slack draft console: ${1%-batch} · $(($# - 1)) drafts" ;;
      *) msg="Slack draft console: ${1:-} · ${2:-} (${3:-})" ;;
    esac
  fi
  notify "$msg"
}

# console_target is the tmux pane running the draft console (session:window.pane), empty when none is open.
console_target() {
  # Match by the pane's start command too: while the console runs an editor (e) or a viewer (V), the pane's current
  # command is that program, and a click would otherwise do nothing.
  tmux list-panes -a -F $'#{session_name}:#{window_index}.#{pane_index}\t#{pane_current_command}\t#{pane_start_command}' 2>/dev/null |
    awk -F'\t' '$2 == "autopilot" { print $1; found = 1; exit }
      !alt && $3 ~ /(^|["; ])bash [^ ;"]*\/scripts\/preview\.sh/ { alt = $1 }
      END { if (!found && alt != "") print alt }'
}

# terminal_open_cmd brings the user's terminal forward: the app that started this session when it is known, else iTerm,
# else Terminal.
terminal_open_cmd() {
  local id="${__CFBundleIdentifier:-}"
  if [ -n "$id" ] && [ "$id" != com.apple.ScriptEditor2 ]; then
    printf 'open -b %q' "$id"
  else
    printf 'open -b com.googlecode.iterm2 2>/dev/null || open -a Terminal'
  fi
}

# native_notify sends a card (who and where, what happened, the draft) through scripts/notifier.sh under the skill's
# own icon; a click brings the draft console forward. It fails when the app is unavailable, so the caller falls back.
native_notify() {
  [ "$(uname -s)" = Darwin ] && command -v swiftc >/dev/null 2>&1 || return 1
  local card title subtitle body group target tmux_bin web_click click=""
  card="$(bash "$scripts_dir/autopilot.sh" notify card "$@" 2>/dev/null)" && [ -n "$card" ] || return 1
  title="$(printf '%s' "$card" | jq -r '.title' 2>/dev/null)" || return 1
  subtitle="$(printf '%s' "$card" | jq -r '.subtitle' 2>/dev/null)" || return 1
  body="$(printf '%s' "$card" | jq -r '.body' 2>/dev/null)" || return 1
  # A newer card in the same group replaces the banner: one draft's cards, or one kind of summary.
  group="$(printf '%s' "$card" | jq -r '.group // empty' 2>/dev/null)" && [ -n "$group" ] || group="draft-${2:-}"
  target="$(console_target)"
  tmux_bin="$(command -v tmux 2>/dev/null)"
  # A click relaunches the app from Notification Center with launchd's PATH, which has no Homebrew: use tmux's
  # absolute path. The terminal that runs this script is brought forward, else iTerm, else Terminal; without a
  # console the terminal still comes forward. Each click appends what it did to click.log in the data directory.
  local log="$state_dir/click.log"
  printf -v click '{ exec >>%q; } 2>/dev/null; exec 2>&1; printf "%%s %%s\\n" "$(date "+%%F %%T")" %q' "$log" "click $1 ${2:-} target=${target:-none}"
  # With the web console running (and its open-at-start setting on), the page is the console: a click opens it instead.
  if web_click="$(bash "$scripts_dir/autopilot.sh" web click-command 2>/dev/null)" && [ -n "$web_click" ]; then
    printf -v click '%s; %s; echo "  web=$?"' "$click" "$web_click"
    bash "$scripts_dir/notifier.sh" send "$title" "$subtitle" "$body" "$group" "$click" || return 1
    echo "$(date +%T) notified via the notifier app: $*"
    return 0
  fi
  if [ -n "$target" ] && [ -n "$tmux_bin" ]; then
    printf -v click '%s; %q switch-client -t %q; a=$?; %q select-window -t %q; b=$?; %q select-pane -t %q; echo "  tmux switch=$a window=$b pane=$?"' \
      "$click" "$tmux_bin" "$target" "$tmux_bin" "$target" "$tmux_bin" "$target"
  fi
  printf -v click '%s; %s; echo "  open=$?"' "$click" "$(terminal_open_cmd)"
  bash "$scripts_dir/notifier.sh" send "$title" "$subtitle" "$body" "$group" "$click" || return 1
  echo "$(date +%T) notified via the notifier app: $*"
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
    osascript -e 'on run argv' -e 'display notification (item 1 of argv) with title (item 2 of argv)' -e 'end run' -- "$msg" "$title" 2>/dev/null &&
      echo "$(date +%T) notified via osascript: $msg" ||
      echo "$(date +%T) could not notify (needs a tmux client or macOS): $msg"
  fi
}

enabled=""
NAG_EVERY=""
while true; do
  if (( stop_requested )); then
    echo "$(date +%T) stopping"
    exit 0
  fi
  owner="$(cat "$pid_file" 2>/dev/null || true)"
  if [[ "$owner" =~ ^[0-9]+$ ]] && [ "$owner" != "$$" ]; then
    echo "$(date +%T) another review-nag (pid $owner) took over; exiting"
    exit 0
  fi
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
  # A finished task is notified once. Its draft's current version counts as notified, so the review reminder below
  # does not announce the reply the agent just rewrote as a new draft.
  task_json="$(bash "$scripts_dir/autopilot.sh" task notify-due --json 2>/dev/null)" || true
  if [ -n "$task_json" ] && [ "$task_json" != "[]" ]; then
    echo "$(date +%T) tasks finished: $task_json"
    while IFS=$'\t' read -r status id updated_at to; do
      [ -z "$id" ] && continue
      notify_kind "task-$status" "$id" "$to"
      last_sent["${id}:${updated_at}"]=$now
    done < <(printf '%s' "$task_json" | jq -r '.[] | [.status, .draft_id, .draft_updated_at, .to] | @tsv' 2>/dev/null)
  fi
  # If the settings cannot be read (database busy, bad value), keep the last values; never read yet means no reminder this round.
  if cfg="$(bash "$scripts_dir/autopilot.sh" notify status --json 2>/dev/null)" &&
    e="$(printf '%s' "$cfg" | jq -r '.enabled | if type == "boolean" then . else error("enabled missing") end')" &&
    n="$(printf '%s' "$cfg" | jq -r '.interval_seconds | if type == "number" then . else error("interval missing") end')"; then
    enabled="$e"
    NAG_EVERY="${every_override:-$n}"
  else
    echo "$(date +%T) could not read reminder settings, keeping the last ones (enabled=${enabled:-unknown})"
  fi
  # Stuck-sending alerts fire even with reminders off (auto-send may have posted); only review reminders honor the switch.
  stuck_every="${NAG_EVERY:-180}"
  json="$(bash "$scripts_dir/autopilot.sh" draft list --status pending --json 2>/dev/null || echo '[]')"
  # Drafts not announced yet (fresh) and announced ones still waiting, as ids and last_sent keys.
  fresh_ids=() fresh_keys=() waiting_ids=() waiting_keys=()
  reminder_due=0
  while IFS=$'\t' read -r status stuck task id updated_at to; do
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
    # The agent is working on this draft's task: nothing to review until it is done.
    [[ "$task" == "busy" ]] && continue
    key="${id}:${updated_at}"
    prev="${last_sent[$key]:-0}"
    if (( prev == 0 )); then
      fresh_ids+=("$id") fresh_keys+=("$key")
    else
      waiting_ids+=("$id") waiting_keys+=("$key")
      (( now - prev >= NAG_EVERY )) && reminder_due=1
    fi
  done < <(printf '%s' "$json" | jq -r '.[] | [.status, (.sending_stuck // false | tostring), (if (.task.status == "queued" or .task.status == "running") and (.task.stale | not) then "busy" else "none" end), .id, .updated_at, .meta.to] | @tsv' 2>/dev/null)
  # New drafts wait out the window from the first one, so a burst becomes one notification; the ones that left Pending
  # meanwhile are no longer listed.
  if (( ${#fresh_ids[@]} == 0 )); then
    new_since=0
  else
    (( new_since == 0 )) && new_since=$now
    if (( now - new_since >= NEW_DRAFT_WINDOW )); then
      notify_kind new-batch "${fresh_ids[@]}"
      for key in "${fresh_keys[@]}"; do last_sent[$key]=$now; done
      new_since=0
    fi
  fi
  # One reminder per round for every announced draft still waiting; they then share the next round.
  if (( reminder_due )); then
    notify_kind waiting-batch "${waiting_ids[@]}"
    for key in "${waiting_keys[@]}"; do last_sent[$key]=$now; done
  fi
  sleep "$poll_every"
done

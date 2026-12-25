#!/usr/bin/env bash
# Event source for the Slack autopilot: one JSON event per line, for the runtime's background monitor
# (for example Claude Code's Monitor or a Codex command session).
# kind=REPLY_OK         an @mention of the user or a direct message (may be answered by the rules)
# kind=ALL_REPORT_ONLY  @channel / @here / @everyone (report only, never reply)
# kind=WAKE             the user's own message (not an edit, nor a draft the autopilot posted) holding a wake word (`autopilot.sh wake list`): draft a
#                       reply for that conversation. The message loop hands every own message to the relay, which
#                       checks the current wake words per message and drops the rest, so changes need no restart.
# type=autopilot_task   the user handed a draft's task to the agent from the console (polled every 3 s, from the
#                       start, also while Slack auth is retried); queued tasks are printed again when the listener
#                       starts. Task requests reach the agent only while a listener runs.
# One process writes stdout, `autopilot.sh listen relay`: the message loop hands it lines through a FIFO and it adds
# the task lines, so lines never mix (pipe writes from two processes are atomic only up to 512 bytes on macOS).
# Nothing else is printed. Connection state (disconnected while starting or after a drop, connected, failed on an
# auth or setup error, stopped on exit) goes to the autopilot store instead; read it with
# `autopilot.sh listen status --json`. Other slackctl diagnostics are dropped. A network error during
# `slackctl auth test` is retried with backoff; an auth, credential or setup error ends the script (failed, exit 1),
# and so does `_auth_error` / `_connect_error` from `slackctl listen`. If stdout goes away the script ends at once.
# A watchdog ends everything when this script is killed outright (SIGKILL) or when the process that started it is
# gone (nobody reads the events any more), also while auth test is retried; and it ends the script with the state
# failed when the stdout relay is gone (it did not start, or crashed).
# Run it from a long-lived parent that reads its stdout: the runtime monitor's wrapper or a command session. Started
# with `&` or nohup from a short-lived shell, it stops as soon as that shell exits; if its parent is already gone at
# start (PPID 1), the parent check is not armed and only the other exits apply.
# Works with macOS /bin/bash 3.2: every stage is a background job on a FIFO (no process substitution or coproc),
# so on exit, SIGTERM or SIGHUP the script stops exactly the processes it started. Ctrl-C works in the foreground or
# as a signal to the process group; as a background job of a non-interactive shell it ignores SIGINT, like any job.
# Test and tuning knobs (whole milliseconds; unset means the default): SLACK_AUTOPILOT_LISTEN_RETRY_BASE_MS (first
# auth test retry delay, 5000, doubled per retry) and SLACK_AUTOPILOT_LISTEN_RETRY_CAP_MS (its ceiling, 60000),
# SLACK_AUTOPILOT_LISTEN_WATCHDOG_MS (watchdog interval, 5000), SLACK_AUTOPILOT_LISTEN_TASK_POLL_MS (the relay's task
# poll interval; its own default, 3000, when unset).

scripts_dir="$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pid=$$
parent=$PPID
work_dir="$(mktemp -d)"
child_pids=()
auth_sleep=""
writer_pid=""
relay_pid=""
watchdog_pid=""
stop_detail=""
# The relay's failure detail, written by on_exit when the watchdog found the relay gone (marker relay_dead).
relay_failed="the event relay (autopilot.sh listen relay) exited; nothing reaches stdout any more, restart the listener"

# track records a child for on_exit and, in the pids file, for the watchdog (which starts before most children).
track() {
  child_pids+=("$1")
  echo "$1" >>"$work_dir/pids"
}

# write_state records the state synchronously; a store failure must never stop the listener.
write_state() {
  bash "$scripts_dir/autopilot.sh" listen state "$1" --detail "${2:-}" --pid "$pid" >/dev/null 2>&1 || true
}

# Background jobs ignore SIGINT in a non-interactive shell, so the children are stopped here by their PIDs. The
# state writer is then let drain (it ends when fd 3 closes), and stopped is written last; it never replaces failed.
on_exit() {
  local p
  # A second signal (the relay sends one when stdout is gone) must not cut this short.
  trap '' INT TERM HUP
  # The watchdog first, so stopping the relay here is not reported as the relay failing.
  : >"$work_dir/exiting"
  [[ -n "$watchdog_pid" ]] && kill "$watchdog_pid" 2>/dev/null
  for p in "${child_pids[@]}" $auth_sleep; do
    kill "$p" 2>/dev/null
  done
  # The relay stores the messages it still holds before it ends (at most relayDrain + recorderDrain, see relay.go).
  [[ -n "$relay_pid" ]] && wait "$relay_pid" 2>/dev/null
  if [[ -n "$writer_pid" ]]; then
    exec 3>&-
    wait "$writer_pid" 2>/dev/null
  fi
  if [[ -e "$work_dir/relay_dead" ]]; then
    write_state failed "$relay_failed"
  fi
  rm -rf "$work_dir"
  write_state stopped "$stop_detail"
}
trap on_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

for tool in slackctl jq; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    write_state failed "$tool is not installed or not on PATH"
    exit 1
  fi
done

# knob_ms prints a knob's value (default $2 when unset); anything but a positive whole number fails the listener.
knob_ms() {
  local v="${!1:-$2}"
  if [[ -n "$v" && ! "$v" =~ ^[1-9][0-9]*$ ]]; then
    write_state failed "$1 must be a whole number of milliseconds, got $v"
    exit 1
  fi
  printf '%s' "$v"
}

# seconds prints milliseconds as seconds for sleep (1500 → 1.500).
seconds() { printf '%d.%03d' $(($1 / 1000)) $(($1 % 1000)); }

retry_base_ms="$(knob_ms SLACK_AUTOPILOT_LISTEN_RETRY_BASE_MS 5000)" || exit 1
retry_cap_ms="$(knob_ms SLACK_AUTOPILOT_LISTEN_RETRY_CAP_MS 60000)" || exit 1
watchdog_ms="$(knob_ms SLACK_AUTOPILOT_LISTEN_WATCHDOG_MS 5000)" || exit 1
watchdog_every="$(seconds "$watchdog_ms")"
task_poll_ms="$(knob_ms SLACK_AUTOPILOT_LISTEN_TASK_POLL_MS "")" || exit 1

# Replaces whatever the previous run left (stopped, failed) and builds the autopilot binary before messages flow.
write_state disconnected starting

# A binary without wake words (exit 2: unknown subcommand) has an old relay too, which would print the user's own
# messages; refuse it. Other failures (a store error) are left to the relay's log.
wake_status=0
bash "$scripts_dir/autopilot.sh" wake list --json >/dev/null 2>&1 || wake_status=$?
if [[ $wake_status -eq 2 ]]; then
  write_state failed "the autopilot binary is older than these scripts (no wake words); run: bash $scripts_dir/autopilot.sh --rebuild"
  exit 1
fi

# The relay owns stdout from here on (see the top). It stops this script when stdout goes away, and ends by itself
# when the message loop closes its FIFO or this script is gone; its poll errors go to listen.log in the data
# directory, never to stdout or stderr.
mkfifo "$work_dir/out"
bash "$scripts_dir/autopilot.sh" listen relay --from "$work_dir/out" --listener "$pid" \
  ${task_poll_ms:+--poll "${task_poll_ms}ms"} 2>/dev/null &
relay_pid=$!
track "$relay_pid"

# Watchdog, every 5 s, from before the Slack auth retries on. This script killed outright (no trap ran): stop the
# children listed in the pids file, since they would otherwise run forever. The starting process gone (nobody reads
# stdout): end this script normally, so its trap writes stopped; not armed when the parent was already gone at start
# (PPID 1). The relay gone before the message loop finished (it failed to start, crashed, or was killed): nothing
# would reach stdout any more, not even the loop's own start (its FIFO open waits for the relay), so end this script
# with the state failed. A message arriving at that moment is lost; the agent's renewal catches it up.
(
  trap 'kill "$sleep_pid" 2>/dev/null; exit 0' TERM
  while :; do
    sleep "$watchdog_every" &
    sleep_pid=$!
    wait "$sleep_pid"
    if ! ps -p "$pid" >/dev/null 2>&1; then
      kill $(cat "$work_dir/pids" 2>/dev/null) 2>/dev/null
      exit 0
    fi
    if [[ $parent -ne 1 ]] && ! ps -p "$parent" >/dev/null 2>&1; then
      kill -TERM "$pid" 2>/dev/null
      exit 0
    fi
    if ! ps -p "$relay_pid" >/dev/null 2>&1 && [[ ! -e "$work_dir/loop_done" && ! -e "$work_dir/exiting" ]]; then
      : >"$work_dir/relay_dead"
      kill -TERM "$pid" 2>/dev/null
      exit 0
    fi
  done
) &
watchdog_pid=$!
child_pids+=("$watchdog_pid")

# auth test prints pretty JSON on stdout and errors on stderr. Final, never retried: the codes slackctl itself
# treats as final (internal/listen/runner.go, plus enterprise_is_restricted) and its credential and setup errors
# (internal/auth/resolver.go, store.go; internal/slack/client.go). Every other error is retried with backoff.
auth_fatal='Slack API error: (invalid_auth|not_authed|token_revoked|token_expired|account_inactive|enterprise_is_restricted)|no Slack credentials|no workspace matches|ambiguous selector|credentials\.json|failed to parse credentials|browser auth requires workspace URL'
delay=$retry_base_ms
while :; do
  auth_out="$(slackctl auth test 2>"$work_dir/auth.err")"
  auth_err="$(cat "$work_dir/auth.err")"
  me="$(jq -r '.user_id // empty' <<<"$auth_out" 2>/dev/null)"
  [[ -n "$me" ]] && break
  auth_text="$(printf '%s %s' "$auth_err" "$auth_out" | tr '\n' ' ')"
  if grep -qE "$auth_fatal" <<<"$auth_text"; then
    write_state failed "slackctl auth test: $auth_text"
    exit 1
  fi
  write_state disconnected "slackctl auth test: ${auth_text:-no output}"
  sleep "$(seconds "$delay")" &
  auth_sleep=$!
  wait "$auth_sleep"
  auth_sleep=""
  delay=$((delay * 2 > retry_cap_ms ? retry_cap_ms : delay * 2))
done

mkfifo "$work_dir/states" "$work_dir/raw" "$work_dir/events"
while IFS=$'\t' read -r state detail; do
  write_state "$state" "$detail"
done <"$work_dir/states" &
writer_pid=$!
echo "$writer_pid" >>"$work_dir/pids"
exec 3>"$work_dir/states"

# stdout and stderr share one FIFO so a disconnect line and the following _reconnected keep their order.
slackctl listen --include-bots=false >"$work_dir/raw" 2>&1 3>&- &
slack_pid=$!
track "$slack_pid"

jq -c --unbuffered -R --arg me "$me" '
  def log_prefix: "^\\[slackctl listen\\] [^ ]+ ";
  (fromjson? // {type:"_raw", line:.})
  | if .type == "_raw" then
      if (.line | test(log_prefix + "(connection closed:|rtm\\.connect failed:|reconnecting in )"))
        then {type:"_disconnected", error:(.line | sub(log_prefix; "") | gsub("\t"; " "))}
      else {type:"_log", error:(.line | sub(log_prefix; "") | gsub("\t"; " "))} end
    elif (.type // "" | startswith("_")) then {type, error:((.error // "") | gsub("[\t\n]"; " "))}
    elif .type != "message" then empty
    elif .user == $me then
      # Edits arrive as subtype message_changed and never qualify.
      if ((.subtype // "") as $s | ["", "thread_broadcast", "file_share", "me_message"] | index([$s]))
          and .bot_id == null and (.text // "") != ""
        then {kind:"_self", channel, user, ts, thread_ts, text} else empty end
    elif ((.text // "") | contains("<@" + $me + ">")) or ((.channel // "") | startswith("D"))
      then {kind:"REPLY_OK", channel, user, ts, thread_ts, text}
    elif ((.text // "") | test("<!channel>|<!here>|<!everyone>"))
      then {kind:"ALL_REPORT_ONLY", channel, user, ts, thread_ts, text}
    else empty end' <"$work_dir/raw" >"$work_dir/events" 3>&- &
track "$!"

# The loop delivers messages to the relay; state writes go to the writer on fd 3. A dead writer must not stop
# delivery, so SIGPIPE is ignored and a failed state write is dropped; a failed write to the relay ends it.
# A drop logged only as "reconnecting in …" still starts an outage; it keeps the cause of an earlier line.
(
  trap '' PIPE
  down=0
  fatal=0
  while IFS= read -r line; do
    case "$line" in
      '{"type":"_connected"'* | '{"type":"_reconnected"'*)
        down=0
        printf 'connected\t\n' >&3 2>/dev/null || true
        ;;
      '{"type":"_disconnected"'*)
        detail="$(jq -r '.error' <<<"$line")"
        if [[ $down -eq 1 && "$detail" == "reconnecting in "* ]]; then
          detail=""
        fi
        down=1
        printf 'disconnected\t%s\n' "$detail" >&3 2>/dev/null || true
        ;;
      '{"type":"_auth_error"'* | '{"type":"_connect_error"'*)
        fatal=1
        printf 'failed\t%s\n' "$(jq -r '.error' <<<"$line")" >&3 2>/dev/null || true
        ;;
      '{"type":"_log"'*)
        jq -r '.error' <<<"$line" >"$work_dir/last_log" 2>/dev/null || true
        ;;
      '{"type":'*) ;;
      *)
        printf '%s\n' "$line" || exit 1
        ;;
    esac
  done <"$work_dir/events"
  # Before the FIFO closes: the relay's coming exit is then the normal end, not a failure (see the watchdog).
  : >"$work_dir/loop_done"
  exit "$fatal"
) >"$work_dir/out" &
loop_pid=$!
track "$loop_pid"

wait "$loop_pid"
status=$?
# Without loop_done the loop stopped on a failed write: the relay is gone.
[[ -e "$work_dir/loop_done" ]] || : >"$work_dir/relay_dead"
# The loop closed the relay's FIFO: let the relay put the lines still in it on stdout before anything is stopped.
wait "$relay_pid"
# The loop failed (stdout is gone, or slackctl reported a final error): stop the rest now, by PID, in on_exit.
if [[ $status -ne 0 ]]; then
  exit "$status"
fi
wait "$slack_pid"
slack_status=$?
# slackctl ended on its own with an error: its last log line explains why the listener stopped.
if [[ $slack_status -ne 0 && -s "$work_dir/last_log" ]]; then
  stop_detail="$(cat "$work_dir/last_log")"
fi
exit "$slack_status"

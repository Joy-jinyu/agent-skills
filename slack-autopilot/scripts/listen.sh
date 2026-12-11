#!/usr/bin/env bash
# Event source for the Slack autopilot: one JSON event per line, for the runtime's background monitor
# (for example Claude Code's Monitor or a Codex command session).
# kind=REPLY_OK         an @mention of the user or a direct message (may be answered by the rules)
# kind=ALL_REPORT_ONLY  @channel / @here / @everyone (report only, never reply)
# Nothing else is printed. Connection state (disconnected while starting or after a drop, connected, failed on an
# auth or setup error, stopped on exit) goes to the autopilot store instead; read it with
# `autopilot.sh listen status --json`. Other slackctl diagnostics are dropped. A network error during
# `slackctl auth test` is retried with backoff; an auth, credential or setup error ends the script (failed, exit 1),
# and so does `_auth_error` / `_connect_error` from `slackctl listen`. If stdout goes away the script ends at once.
# A watchdog ends everything when this script is killed outright (SIGKILL) or when the process that started it is
# gone (nobody reads the events any more).
# Run it from a long-lived parent that reads its stdout: the runtime monitor's wrapper or a command session. Started
# with `&` or nohup from a short-lived shell, it stops as soon as that shell exits; if its parent is already gone at
# start (PPID 1), the parent check is not armed and only the other exits apply.
# Works with macOS /bin/bash 3.2: every stage is a background job on a FIFO (no process substitution or coproc),
# so on exit, SIGTERM or SIGHUP the script stops exactly the processes it started. Ctrl-C works in the foreground or
# as a signal to the process group; as a background job of a non-interactive shell it ignores SIGINT, like any job.

scripts_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pid=$$
parent=$PPID
work_dir="$(mktemp -d)"
child_pids=()
writer_pid=""
stop_detail=""

# write_state records the state synchronously; a store failure must never stop the listener.
write_state() {
  bash "$scripts_dir/autopilot.sh" listen state "$1" --detail "${2:-}" --pid "$pid" >/dev/null 2>&1 || true
}

# Background jobs ignore SIGINT in a non-interactive shell, so the children are stopped here by their PIDs. The
# state writer is then let drain (it ends when fd 3 closes), and stopped is written last; it never replaces failed.
on_exit() {
  local p
  for p in "${child_pids[@]}"; do
    kill "$p" 2>/dev/null
  done
  if [[ -n "$writer_pid" ]]; then
    exec 3>&-
    wait "$writer_pid" 2>/dev/null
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

# Replaces whatever the previous run left (stopped, failed) and builds the autopilot binary before messages flow.
write_state disconnected starting

# auth test prints pretty JSON on stdout and errors on stderr. Final, never retried: the codes slackctl itself
# treats as final (internal/listen/runner.go, plus enterprise_is_restricted) and its credential and setup errors
# (internal/auth/resolver.go, store.go; internal/slack/client.go). Every other error is retried with backoff.
auth_fatal='Slack API error: (invalid_auth|not_authed|token_revoked|token_expired|account_inactive|enterprise_is_restricted)|no Slack credentials|no workspace matches|ambiguous selector|credentials\.json|failed to parse credentials|browser auth requires workspace URL'
delay=5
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
  sleep "$delay" &
  child_pids=("$!")
  wait "$!"
  child_pids=()
  delay=$((delay * 2 > 60 ? 60 : delay * 2))
done

mkfifo "$work_dir/states" "$work_dir/raw" "$work_dir/events"
while IFS=$'\t' read -r state detail; do
  write_state "$state" "$detail"
done <"$work_dir/states" &
writer_pid=$!
exec 3>"$work_dir/states"

# stdout and stderr share one FIFO so a disconnect line and the following _reconnected keep their order.
slackctl listen --include-bots=false >"$work_dir/raw" 2>&1 3>&- &
slack_pid=$!
child_pids+=("$slack_pid")

jq -c --unbuffered -R --arg me "$me" '
  def log_prefix: "^\\[slackctl listen\\] [^ ]+ ";
  (fromjson? // {type:"_raw", line:.})
  | if .type == "_raw" then
      if (.line | test(log_prefix + "(connection closed:|rtm\\.connect failed:|reconnecting in )"))
        then {type:"_disconnected", error:(.line | sub(log_prefix; "") | gsub("\t"; " "))}
      else {type:"_log", error:(.line | sub(log_prefix; "") | gsub("\t"; " "))} end
    elif (.type // "" | startswith("_")) then {type, error:((.error // "") | gsub("[\t\n]"; " "))}
    elif .type != "message" then empty
    elif .user == $me then empty
    elif ((.text // "") | contains("<@" + $me + ">")) or ((.channel // "") | startswith("D"))
      then {kind:"REPLY_OK", channel, user, ts, thread_ts, text}
    elif ((.text // "") | test("<!channel>|<!here>|<!everyone>"))
      then {kind:"ALL_REPORT_ONLY", channel, user, ts, thread_ts, text}
    else empty end' <"$work_dir/raw" >"$work_dir/events" 3>&- &
child_pids+=("$!")

# The loop delivers messages; state writes go to the writer on fd 3. A dead writer must not stop delivery, so
# SIGPIPE is ignored and a failed state write is dropped; a failed write to stdout (the monitor is gone) ends it.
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
  exit "$fatal"
) &
loop_pid=$!
child_pids+=("$loop_pid")

# Watchdog, every 5 s. This script killed outright (no trap ran): stop the other children by PID, since they would
# otherwise run and deliver forever. The starting process gone (nobody reads stdout): end this script normally, so
# its trap writes stopped; not armed when the parent was already gone at start (PPID 1).
(
  trap 'kill "$sleep_pid" 2>/dev/null; exit 0' TERM
  while :; do
    sleep 5 &
    sleep_pid=$!
    wait "$sleep_pid"
    if ! ps -p "$pid" >/dev/null 2>&1; then
      kill "${child_pids[@]}" "$writer_pid" 2>/dev/null
      exit 0
    fi
    if [[ $parent -ne 1 ]] && ! ps -p "$parent" >/dev/null 2>&1; then
      kill -TERM "$pid" 2>/dev/null
      exit 0
    fi
  done
) &
child_pids+=("$!")

wait "$loop_pid"
status=$?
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

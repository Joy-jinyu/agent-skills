#!/usr/bin/env bash
# Waits until a tmux pane is idle, whatever agent CLI runs in it.
# Idle = the screen is unchanged for IDLE_STABLE_CHECKS polls in a row (IDLE_INTERVAL seconds apart) and its tail
# shows no busy marker (IDLE_BUSY_RE). If a prompt line is visible (IDLE_PROMPT_RE, default ❯ or ›), nothing may follow
# the prompt, so a message is never pasted into half-typed input; CLIs whose prompt is not recognized are judged by
# a still screen alone.
# Usage: pane-wait-idle.sh <tmux target, e.g. work:3> [max seconds to wait, default 900]
# Exit codes: 0 idle; 1 pane not found; 2 timed out.
set -u
target="${1:?usage: pane-wait-idle.sh <tmux target> [max seconds]}"
max_wait="${2:-900}"
INTERVAL="${IDLE_INTERVAL:-5}"
STABLE_CHECKS="${IDLE_STABLE_CHECKS:-3}"
BUSY_RE="${IDLE_BUSY_RE:-esc to interrupt}"
PROMPT_RE="${IDLE_PROMPT_RE:-❯|›}"

input_empty() {
  local prompt
  prompt=$(printf '%s\n' "$1" | grep -E "$PROMPT_RE" | tail -1)
  [ -z "$prompt" ] && return 0
  printf '%s\n' "$prompt" | grep -qE "(${PROMPT_RE})[[:space:]]*$"
}

prev=""
seen=0
stable=0
waited=0
while :; do
  screen=$(tmux capture-pane -p -t "$target" 2>/dev/null) || { echo "pane not found: $target"; exit 1; }
  if printf '%s\n' "$screen" | tail -15 | grep -qiE "$BUSY_RE"; then
    stable=0
  elif (( seen )) && [[ "$screen" == "$prev" ]]; then
    stable=$((stable + 1))
  else
    stable=0
  fi
  prev="$screen"
  seen=1
  if (( stable >= STABLE_CHECKS )) && input_empty "$screen"; then
    echo "idle: $target after ${waited}s"
    exit 0
  fi
  if (( waited >= max_wait )); then
    echo "timeout: $target not idle after ${waited}s"
    exit 2
  fi
  sleep "$INTERVAL"
  waited=$((waited + INTERVAL))
done

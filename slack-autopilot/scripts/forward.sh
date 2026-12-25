#!/usr/bin/env bash
# Forwards a message to the agent session in a tmux window (any CLI).
# Usage: forward.sh <tmux target, e.g. work:2> <message file>
# Waits until the target pane is idle (see pane-wait-idle.sh), then pastes with bracketed paste and presses Enter,
# so it never clobbers text being typed. Waits at most MAX_WAIT seconds (default 900); on timeout exits 2 and the
# message stays in the file.
set -u
target="$1"; file="$2"
MAX_WAIT="${MAX_WAIT:-900}"
[ -s "$file" ] || { echo "empty message file: $file"; exit 1; }
scripts_dir="$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

bash "$scripts_dir/pane-wait-idle.sh" "$target" "$MAX_WAIT" || exit $?

buf="fwd-$$"
tmux load-buffer -b "$buf" "$file"
tmux paste-buffer -p -d -b "$buf" -t "$target"
sleep 0.5
tmux send-keys -t "$target" Enter
echo "forwarded to $target"

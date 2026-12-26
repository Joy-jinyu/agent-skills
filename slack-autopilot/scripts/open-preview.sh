#!/usr/bin/env bash
# Finds an existing Slack draft console preview panel for this data directory, or opens one in the user's current multiplexer or terminal.
# Does not require tmux: checks tmux, Zellij, GNU screen, WezTerm, Kitty, and macOS iTerm2 / Terminal.app in turn,
# falls back to a tmux session only when tmux is installed, and otherwise prints the command to run manually (exit 1).
# Exit codes: 0 already open or opened; 1 no supported multiplexer/terminal available (manual command printed).
set -u

scripts_dir="$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
preview_sh="$scripts_dir/preview.sh"
# Data directory this run uses, resolved the way the console does (main.go).
data_dir="${SLACK_AUTOPILOT_HOME:-${HOME:-}/.slack-autopilot}"
check_only=0
if [[ "${1:-}" == "--check" ]]; then
  check_only=1
fi

# Build both argv (for multiplexers/terminals that exec directly) and a shell command string (for shell-evaluated launchers).
# The data directory is always passed: a new window otherwise inherits the multiplexer server's SLACK_AUTOPILOT_HOME.
preview_argv=(env "SLACK_AUTOPILOT_HOME=$data_dir" bash "$preview_sh")
printf -v preview_cmd 'env SLACK_AUTOPILOT_HOME=%q bash %q' "$data_dir" "$preview_sh"

# ps escapes non-ASCII paths unless the locale is UTF-8, and agents often run without one.
case "${OSTYPE:-}" in
  darwin*) utf8_locale=en_US.UTF-8 ;;
  *) utf8_locale=C.UTF-8 ;;
esac

# Shared awk helpers to recognize a running preview.sh, autopilot.sh preview, or autopilot preview command accurately.
read -r -d '' preview_awk_lib <<'AWK' || true
# Extracts the first token from s (handling quotes and backslash-escaped spaces) into global tok and returns the rest.
function next_token(s,   q, i, c, len) {
  sub(/^[[:space:]]+/, "", s)
  tok = ""
  len = length(s)
  if (len == 0) return ""
  q = substr(s, 1, 1)
  if (q == "'" || q == "\"") {
    for (i = 2; i <= len; i++) {
      c = substr(s, i, 1)
      if (q == "\"" && c == "\\" && i < len) {
        i++
        tok = tok substr(s, i, 1)
      } else if (c == q) {
        s = substr(s, i + 1)
        sub(/^[[:space:]]+/, "", s)
        return s
      } else {
        tok = tok c
      }
    }
    tok = substr(s, 2)
    return ""
  }
  for (i = 1; i <= len; i++) {
    c = substr(s, i, 1)
    if (c == "\\" && i < len) {
      i++
      tok = tok substr(s, i, 1)
    } else if (c ~ /[[:space:]]/) {
      s = substr(s, i + 1)
      sub(/^[[:space:]]+/, "", s)
      return s
    } else {
      tok = tok c
    }
  }
  return ""
}

function is_shell(s) {
  return (s ~ /(^|\/)(ba|z)?sh$/)
}

function is_preview_cmd(cmd,   rest, prog, script_tok, arg_tok, prefix) {
  sub(/^[[:space:]]+/, "", cmd)
  if (cmd == "") return 0

  # Strip optional leading env + VAR=value assignments (values may contain spaces, so advance to the command token).
  rest = next_token(cmd)
  prog = tok
  if (prog ~ /(^|\/)env$/) {
    if (rest !~ /^[A-Za-z_][A-Za-z0-9_]*=/) return 0
    if (match(rest, /[[:space:]]([^[:space:]]*\/)?((ba|z)?sh|autopilot)([[:space:]]|$)/)) {
      cmd = substr(rest, RSTART + 1)
      rest = next_token(cmd)
      prog = tok
    } else {
      return 0
    }
  }

  # Compiled autopilot binary, anchored at prog (never match arguments of vim/ls/rm/echo/etc.):
  # - /path/to/autopilot (or bare autopilot) with explicit "preview" subcommand
  # - /path/to/slack-autopilot/.../autopilot invoked with no subcommand or --home (defaults to preview)
  if (prog ~ /(^|\/)autopilot$/) {
    next_token(rest)
    arg_tok = tok
    if (arg_tok == "preview") return 1
    if (prog ~ /slack-autopilot\/.*\/autopilot$/ && (arg_tok == "" || arg_tok ~ /^--home(=|$)/)) return 1
    return 0
  }

  # Unquoted absolute path with spaces to the compiled slack-autopilot binary (ps output often strips quotes),
  # e.g. "/tmp/Jane Doe/.cache/slack-autopilot/abcd/autopilot preview". Reject "[[:space:]]/" to avoid matching
  # commands like "/usr/bin/ls /tmp/cache/slack-autopilot/abcd/autopilot".
  if (substr(cmd, 1, 1) == "/" && match(cmd, /\/slack-autopilot\/[^\/]+\/autopilot([[:space:]]+(preview|--home([=[:space:]].*)?))?([[:space:]]|$)/)) {
    prefix = substr(cmd, 1, RSTART - 1)
    if (prefix !~ /[[:space:]]\//) {
      rest = substr(cmd, RSTART + RLENGTH)
      if (substr(cmd, RSTART, RLENGTH) ~ /\/autopilot[[:space:]]+preview([[:space:]]|$)/) return 1
      if (rest ~ /^[[:space:]]*$/) return 1
    }
  }

  if (!is_shell(prog)) return 0
  # Reject shell flags such as -n, -c, -x so "bash -n preview.sh" or "bash -c ..." never match.
  rest = next_token(rest)
  script_tok = tok
  if (script_tok == "" || substr(script_tok, 1, 1) == "-") return 0
  if (script_tok ~ /(^|\/)preview\.sh$/) return 1
  if (script_tok ~ /(^|\/)autopilot\.sh$/) {
    next_token(rest)
    arg_tok = tok
    if (arg_tok == "preview") return 1
  }
  return 0
}
AWK

# List this user's running preview panels, in any terminal or multiplexer, as "pid<TAB>tty<TAB>command" lines.
# Processes are the only source: a tmux pane keeps its start command after the console in it has quit.
list_previews() {
  LC_ALL=$utf8_locale ps xww -o pid=,tty=,command= 2>/dev/null |
    awk -v self="$$" "$preview_awk_lib"'
      {
        pid = $1
        tty = $2
        if (pid == self) next
        cmd = $0
        sub(/^[[:space:]]*[0-9]+[[:space:]]+[^[:space:]]+[[:space:]]+/, "", cmd)
        if (is_preview_cmd(cmd)) print pid "\t" tty "\t" cmd
      }
    '
}

# Print the value of a variable in "ps eww" output; empty when it is unset. Values may contain spaces, so one ends where
# the next NAME= starts (names may hold % . -, as in exported bash functions).
env_value() {
  local text="$1" name="$2" value=""
  local var="[[:space:]]$name=(.*)\$"
  local next_var='^(.*)[[:space:]][A-Za-z_][A-Za-z0-9_.%-]*='
  if [[ "$text" =~ $var ]]; then
    value="${BASH_REMATCH[1]}"
    # The leading space lets the next NAME= match when this value is empty.
    value=" $value"
    while [[ "$value" =~ $next_var ]]; do value="${BASH_REMATCH[1]}"; done
    value="${value# }"
  fi
  printf '%s' "$value"
}

# Print the data directory of a running panel: its --home flag, else its environment, else the default.
# Fails when the environment cannot be read.
preview_data_dir() {
  local pid="$1" cmd="$2" full value panel_home
  local home_flag='[[:space:]]--?home[=[:space:]](.+)$'
  if [[ "$cmd" =~ $home_flag ]]; then
    printf '%s' "${BASH_REMATCH[1]}"
    return 0
  fi
  full="$(LC_ALL=$utf8_locale ps eww -o command= -p "$pid" 2>/dev/null)"
  value="$(env_value "$full" SLACK_AUTOPILOT_HOME)"
  if [[ -z "$value" ]]; then
    panel_home="$(env_value "$full" HOME)"
    [[ -n "$panel_home" ]] || return 1
    value="$panel_home/.slack-autopilot"
  fi
  printf '%s' "$value"
}

canonical_dir() {
  (CDPATH='' cd -- "$1" 2>/dev/null && pwd -P) || printf '%s' "${1%/}"
}

# Print "session:index (window name)" of the tmux pane on a tty; fails when no pane has it.
tmux_window_of_tty() {
  command -v tmux >/dev/null 2>&1 || return 1
  # Separated by a space: tmux replaces a tab with "_" outside a UTF-8 locale.
  tmux list-panes -a -F '#{pane_tty} #{session_name}:#{window_index} (#{window_name})' 2>/dev/null |
    awk -v tty="/dev/$1" '$1 == tty { print substr($0, length($1) + 2); found = 1; exit } END { exit (found ? 0 : 1) }'
}

# Reuse a panel already running for this data directory. One whose directory cannot be read counts as a match, so an
# unreadable environment never leads to a duplicate panel.
while IFS=$'\t' read -r pid tty cmd; do
  [[ -n "$pid" ]] || continue
  if other_dir="$(preview_data_dir "$pid" "$cmd")" &&
    [[ "$(canonical_dir "$other_dir")" != "$(canonical_dir "$data_dir")" ]]; then
    continue
  fi
  if target="$(tmux_window_of_tty "$tty")"; then
    echo "already open in tmux $target"
  elif [[ "$tty" == *"?"* ]]; then
    echo "already open (pid $pid)"
  else
    echo "already open (pid $pid) on $tty"
  fi
  exit 0
done <<<"$(list_previews)"

if (( check_only )); then
  echo "not running"
  echo "run manually: $preview_cmd"
  exit 1
fi

open_in_tmux() {
  local session="$1" create_session="${2:-0}" pane window
  command -v tmux >/dev/null 2>&1 || return 1
  if (( create_session )); then
    tmux has-session -t "=$session" 2>/dev/null || tmux new-session -d -s "$session" || return 1
  fi
  # "=name:" is an exact session name; a bare "0" would be read as a window index.
  read -r pane window <<<"$(tmux new-window -d -P -F '#{pane_id} #{window_index}' -t "=$session:" -n slack-review "$preview_cmd")"
  [[ -n "$pane" ]] || return 1
  sleep 0.5
  # Check by pane ID: another window may already be named slack-review.
  tmux capture-pane -p -t "$pane" >/dev/null 2>&1 || return 1
  if (( create_session )); then
    echo "opened in tmux $session:$window (slack-review; attach with: tmux attach -t $session)"
  else
    echo "opened in tmux $session:$window (slack-review)"
  fi
  return 0
}

# 1. Prefer the multiplexer or terminal the user is currently inside.
if [[ -n "${TMUX:-}" ]] && command -v tmux >/dev/null 2>&1; then
  session="$(tmux display-message -p '#S' 2>/dev/null || true)"
  if [[ -n "$session" ]] && open_in_tmux "$session" 0; then
    exit 0
  fi
fi

if [[ -n "${ZELLIJ:-}" ]] && command -v zellij >/dev/null 2>&1; then
  if zellij action new-tab --no-focus --name slack-review -- "${preview_argv[@]}" >/dev/null 2>&1; then
    echo "opened in zellij tab slack-review"
    exit 0
  fi
fi

if [[ -n "${STY:-}" ]] && command -v screen >/dev/null 2>&1; then
  if screen -S "$STY" -X screen -t slack-review "${preview_argv[@]}" >/dev/null 2>&1; then
    echo "opened in screen window slack-review"
    exit 0
  fi
fi

if [[ -n "${WEZTERM_PANE:-}" ]] && command -v wezterm >/dev/null 2>&1; then
  if wezterm cli spawn -- "${preview_argv[@]}" >/dev/null 2>&1; then
    echo "opened in wezterm tab"
    exit 0
  fi
fi

if [[ -n "${KITTY_WINDOW_ID:-}" ]] && command -v kitty >/dev/null 2>&1; then
  if kitty @ launch --type=tab --tab-title=slack-review "${preview_argv[@]}" >/dev/null 2>&1; then
    echo "opened in kitty tab slack-review"
    exit 0
  fi
fi

# 2. On macOS outside a multiplexer, open in the active scriptable terminal app.
if [[ "$(uname -s 2>/dev/null || true)" == "Darwin" ]] && command -v osascript >/dev/null 2>&1; then
  term_id="${__CFBundleIdentifier:-}"
  term_prog="${TERM_PROGRAM:-}"
  if [[ "$term_id" == "com.googlecode.iterm2" || "$term_prog" == "iTerm.app" ]]; then
    if osascript - "$preview_cmd" >/dev/null 2>&1 <<'APPLESCRIPT'
on run argv
  tell application "iTerm2"
    if (count of windows) = 0 then
      create window with default profile command (item 1 of argv)
    else
      tell current window
        create tab with default profile command (item 1 of argv)
      end tell
    end if
  end tell
end run
APPLESCRIPT
    then
      echo "opened in iTerm2 tab"
      exit 0
    fi
  elif [[ "$term_id" == "com.apple.Terminal" || "$term_prog" == "Apple_Terminal" ]]; then
    if osascript - "$preview_cmd" >/dev/null 2>&1 <<'APPLESCRIPT'
on run argv
  tell application "Terminal"
    do script (item 1 of argv)
  end tell
end run
APPLESCRIPT
    then
      echo "opened in Terminal window"
      exit 0
    fi
  fi
fi

# 3. Fallback to a detached tmux session only if tmux is installed.
if command -v tmux >/dev/null 2>&1 && open_in_tmux "slack-autopilot" 1; then
  exit 0
fi

# 4. No supported multiplexer or scriptable terminal: let the user open it anywhere.
echo "no supported multiplexer or scriptable terminal found"
echo "run manually: $preview_cmd"
exit 1

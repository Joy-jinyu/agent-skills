#!/usr/bin/env bash
# Finds an existing Slack draft console preview panel, or opens one in the user's current multiplexer or terminal.
# Does not require tmux: checks tmux, Zellij, GNU screen, WezTerm, Kitty, and macOS iTerm2 / Terminal.app in turn,
# falls back to a tmux session only when tmux is installed, and otherwise prints the command to run manually (exit 1).
# Exit codes: 0 already open or opened; 1 no supported multiplexer/terminal available (manual command printed).
set -u

scripts_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
preview_sh="$scripts_dir/preview.sh"
check_only=0
if [[ "${1:-}" == "--check" ]]; then
  check_only=1
fi

# Build both argv (for multiplexers/terminals that exec directly) and a shell command string (for shell-evaluated launchers).
preview_argv=(bash "$preview_sh")
printf -v preview_cmd 'bash %q' "$preview_sh"
if [[ -n "${SLACK_AUTOPILOT_HOME:-}" ]]; then
  preview_argv=(env "SLACK_AUTOPILOT_HOME=$SLACK_AUTOPILOT_HOME" bash "$preview_sh")
  printf -v preview_cmd 'env SLACK_AUTOPILOT_HOME=%q %s' "$SLACK_AUTOPILOT_HOME" "$preview_cmd"
fi

# Shared awk helpers to recognize a running preview.sh, autopilot.sh preview, or autopilot preview command accurately.
# Used by both find_tmux_preview and find_process_preview.
read -r -d '' preview_awk_lib <<'AWK' || true
function strip_outer_quotes(s,   first, last, rem) {
  if (length(s) >= 2) {
    first = substr(s, 1, 1)
    last = substr(s, length(s), 1)
    if ((first == "\"" && last == "\"") || (first == "'" && last == "'")) {
      rem = next_token(s)
      if (rem == "") return tok
    }
  }
  return s
}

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

function is_preview_cmd(cmd, unwrap,   rest, prog, script_tok, arg_tok, prefix) {
  if (unwrap) cmd = strip_outer_quotes(cmd)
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

# Look for an existing preview pane in tmux (when tmux is installed and a server is running).
find_tmux_preview() {
  command -v tmux >/dev/null 2>&1 || return 1
  tmux list-panes -a -F $'#{session_name}:#{window_name}\t#{pane_current_command}\t#{pane_start_command}' 2>/dev/null |
    awk -F'\t' "$preview_awk_lib"'
      $2 == "autopilot" || is_preview_cmd($3, 1) {
        print $1
        found = 1
        exit
      }
      END { exit (found ? 0 : 1) }
    '
}

# Look for an existing preview panel running in any terminal or multiplexer (outside or inside tmux).
find_process_preview() {
  ps ax -o pid=,command= 2>/dev/null |
    awk -v self="$$" "$preview_awk_lib"'
      {
        pid = $1
        if (pid == self) next
        cmd = $0
        sub(/^[[:space:]]*[0-9]+[[:space:]]+/, "", cmd)
        if (is_preview_cmd(cmd, 0)) {
          print pid
          found = 1
          exit
        }
      }
      END { exit (found ? 0 : 1) }
    '
}

# Print an existing preview panel if one is already running.
if target="$(find_tmux_preview)" && [[ -n "$target" ]]; then
  echo "already open in tmux $target"
  exit 0
fi
if pid="$(find_process_preview)" && [[ -n "$pid" ]]; then
  echo "already open (pid $pid)"
  exit 0
fi

if (( check_only )); then
  echo "not running"
  echo "run manually: $preview_cmd"
  exit 1
fi

open_in_tmux() {
  local session="$1" create_session="${2:-0}"
  command -v tmux >/dev/null 2>&1 || return 1
  if (( create_session )); then
    tmux has-session -t "$session" 2>/dev/null || tmux new-session -d -s "$session" || return 1
  fi
  tmux new-window -d -t "$session" -n slack-review "$preview_cmd" || return 1
  sleep 0.5
  tmux capture-pane -p -t "$session:slack-review" >/dev/null 2>&1 || return 1
  if (( create_session )); then
    echo "opened in tmux $session:slack-review (attach with: tmux attach -t $session)"
  else
    echo "opened in tmux $session:slack-review"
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

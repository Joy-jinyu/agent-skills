#!/usr/bin/env bash
# Single CLI entry point for slack-autopilot: builds the Go binary when its sources change, then execs it.
# Pass --rebuild to force a rebuild, or --print-bin to print the binary's path (nothing is built or run).
set -euo pipefail

scripts_dir="$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
src_dir="$scripts_dir/preview"
# One binary per copy of the skill (installed, a clone, a worktree), keyed by a hash of this scripts directory: with
# one shared binary, a copy whose sources are older than it would run another copy's build. FNV-1a in plain bash,
# so no external tool is needed.
key=2166136261
for ((i = 0; i < ${#scripts_dir}; i++)); do
  printf -v c '%d' "'${scripts_dir:i:1}"
  key=$((((key ^ c) * 16777619) & 0xffffffff))
done
cache_dir="${XDG_CACHE_HOME:-$HOME/.cache}/slack-autopilot/$(printf '%08x' "$key")"
bin="$cache_dir/autopilot"

force_build=0
args=()
for arg in "$@"; do
  case "$arg" in
    --rebuild) force_build=1 ;;
    --print-bin)
      printf '%s\n' "$bin"
      exit 0
      ;;
    *) args+=("$arg") ;;
  esac
done

needs_build() {
  [[ $force_build -eq 1 || ! -x "$bin" ]] && return 0
  local f
  for f in "$src_dir"/*.go "$src_dir"/web/* "$src_dir/go.mod" "$src_dir/go.sum"; do
    [[ -e "$f" && "$f" -nt "$bin" ]] && return 0
  done
  return 1
}

if needs_build; then
  if ! command -v go >/dev/null 2>&1; then
    echo "go is not installed; cannot build autopilot (sources in $src_dir)" >&2
    exit 1
  fi
  mkdir -p "$cache_dir"
  tmp_bin="$cache_dir/autopilot.tmp.$$"
  trap 'rm -f "$tmp_bin"' EXIT
  printf 'Building autopilot…\n' >&2
  (cd "$src_dir" && go build -o "$tmp_bin" .)
  mv -f "$tmp_bin" "$bin"
  trap - EXIT
fi

# The web console runs notifier.sh from here.
export SLACK_AUTOPILOT_SCRIPTS_DIR="$scripts_dir"
if [[ ${#args[@]} -gt 0 ]]; then
  exec "$bin" "${args[@]}"
else
  exec "$bin"
fi

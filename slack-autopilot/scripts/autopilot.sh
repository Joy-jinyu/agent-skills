#!/usr/bin/env bash
# Single CLI entry point for slack-autopilot: builds the Go binary when its sources change, then execs it.
# Pass --rebuild to force a rebuild.
set -euo pipefail

scripts_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
src_dir="$scripts_dir/preview"
cache_dir="${XDG_CACHE_HOME:-$HOME/.cache}/slack-autopilot"
bin="$cache_dir/autopilot"

force_build=0
args=()
for arg in "$@"; do
  if [[ "$arg" == "--rebuild" ]]; then
    force_build=1
  else
    args+=("$arg")
  fi
done

needs_build() {
  [[ $force_build -eq 1 || ! -x "$bin" ]] && return 0
  local f
  for f in "$src_dir"/*.go "$src_dir/go.mod" "$src_dir/go.sum"; do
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

if [[ ${#args[@]} -gt 0 ]]; then
  exec "$bin" "${args[@]}"
else
  exec "$bin"
fi

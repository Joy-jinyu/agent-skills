#!/usr/bin/env bash
# Draft console preview panel (runs autopilot.sh preview).
set -euo pipefail
scripts_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec "$scripts_dir/autopilot.sh" preview "$@"

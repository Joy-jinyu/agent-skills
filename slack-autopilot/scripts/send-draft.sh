#!/usr/bin/env bash
# Sends a pending draft and marks it sent in SQLite (runs autopilot.sh draft send).
# Usage: send-draft.sh [<draft id>]
set -euo pipefail
scripts_dir="$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec "$scripts_dir/autopilot.sh" draft send "$@"

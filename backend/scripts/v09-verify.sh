#!/usr/bin/env bash
# Run from any directory with V09_REPO set to the absolute worktree path.
# Optional V09_GO selects an already installed Go 1.27.4 binary.
# V09_LOG_DIR selects a new evidence directory. Integration sanitized fixtures
# require V09_SANITIZED_SNAPSHOT, a local, reviewed, sanitized plain SQL dump.
(
  set -euo pipefail
  script_dir="$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
  exec python3 -I "$script_dir/v09_verify.py" "$@"
)

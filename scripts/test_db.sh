#!/usr/bin/env bash
# scripts/test_db.sh - Per-worktree test-DB manager.
# See docs/documentation/dev/subsystems/test-db.md for full docs.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=test_db_internal/lib.sh
source "$SCRIPT_DIR/test_db_internal/lib.sh"

usage() {
  cat <<USAGE
Usage: $(basename "$0") <command> [args]

Commands:
  ensure                     Create/update test-DB for current worktree.
                             Also runs 'gc --auto' at most once per interval.
  emit-url                   Print 'export TEST_DATABASE_URL=...' line.
  run -- <cmd> [args...]     Ensure, then set TEST_DATABASE_URL+DATABASE_URL
                             and exec <cmd>.
  drop                       Drop test-DB for current worktree.
  gc [--auto]                Drop test-DBs whose worktree no longer exists,
                             unused for an hour and without client sessions.
                             --auto skips when another gc runs and logs only
                             drops and errors.
  inspect                    List all skadia_test_* DBs with worktree mapping.
  help                       Show this message.

Environment:
  SKADIA_TEST_PG_HOST       Postgres host (default: localhost)
  SKADIA_TEST_PG_PORT       Postgres port (default: 5432)
  SKADIA_TEST_PG_USER       Postgres role (default: skadia)
  SKADIA_TEST_PG_PASSWORD   Password (default: skadia_dev_password)
  SKADIA_TEST_PG_ADMIN_DB   Admin/maintenance DB (default: postgres)
  SKADIA_TEST_DB_INSTANCE   Name of a further test-DB of this worktree with its
                            own lock, for test runs side by side (default: none)
  SKADIA_TEST_DB_AUTO_GC    1 or 0 to force the automatic gc on or off
                            (default: on, off when CI is set)
  SKADIA_TEST_DB_AUTO_GC_INTERVAL
                            Seconds between automatic gc runs (default: 3600)
  SKADIA_TEST_DB_STATE_DIR  Directory for gc lock and stamp files
                            (default: the repository's common Git directory)
USAGE
}

[[ $# -ge 1 ]] || { usage; exit 1; }
cmd="$1"; shift

case "$cmd" in
  ensure) cmd_ensure "$@" ;;
  emit-url) cmd_emit_url "$@" ;;
  run) cmd_run "$@" ;;
  drop) cmd_drop "$@" ;;
  gc) cmd_gc "$@" ;;
  inspect) cmd_inspect "$@" ;;
  help|-h|--help) usage ;;
  *) usage; exit 1 ;;
esac

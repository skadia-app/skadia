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
  server up|down|status      Run a PostgreSQL container for test databases
                             only, with its write-ahead log in memory. Once
                             it is up, every worktree of this repository uses
                             it, and ensure/run start it again when it is
                             gone. There is one such server per user; down
                             removes it with all test databases, also those
                             of other checkouts, which start it again on
                             their next run.
  help                       Show this message.

Environment:
  SKADIA_TEST_PG_HOST       Postgres host (default: the test server if one
                            is set up, else localhost)
  SKADIA_TEST_PG_PORT       Postgres port (default: the test server if one
                            is set up, else 5432)
                            Setting either one bypasses the test server.
  SKADIA_TEST_PG_USER       Postgres role (default: skadia)
  SKADIA_TEST_PG_PASSWORD   Password (default: skadia_dev_password)
  SKADIA_TEST_PG_ADMIN_DB   Admin/maintenance DB (default: postgres)
                            The test server has credentials of its own;
                            these three do not apply to it.
  SKADIA_TEST_DB_INSTANCE   Name of a further test-DB of this worktree with its
                            own lock, for test runs side by side (default: none)
  SKADIA_TEST_DB_AUTO_GC    1 or 0 to force the automatic gc on or off
                            (default: on, off when CI is set)
  SKADIA_TEST_DB_AUTO_GC_INTERVAL
                            Seconds between automatic gc runs (default: 3600)
  SKADIA_TEST_DB_STATE_DIR  Directory for gc lock and stamp files and the
                            record of the test server
                            (default: the repository's common Git directory)
  SKADIA_TEST_PG_RUNTIME    Container command for the test server, may include
                            a wrapper (default: the command the server was
                            started with, else podman, else docker)
  SKADIA_TEST_PG_SERVER_PORT
                            Local port of the test server (default: the
                            port it was started on, else 15432)
  SKADIA_TEST_PG_SERVER_MEMORY
                            Memory limit of the test server, which includes
                            its write-ahead log (default: 3g)
  SKADIA_TEST_PG_SERVER_WAL_SIZE
                            Most memory its write-ahead log may take
                            (default: 1g)
  SKADIA_TEST_PG_SERVER_IMAGE
                            Image of the test server (default: the image of
                            the postgres service in docker-compose.yml)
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
  server) cmd_server "$@" ;;
  help|-h|--help) usage ;;
  *) usage; exit 1 ;;
esac

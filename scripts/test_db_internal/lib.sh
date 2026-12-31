#!/usr/bin/env bash
# scripts/test_db_internal/lib.sh - shared functions for test_db.sh

# shellcheck source=server.sh
source "$(dirname "${BASH_SOURCE[0]}")/server.sh"
# Before the defaults: a recorded test server replaces them, an explicit
# host or port replaces the test server.
test_server_select

: "${SKADIA_TEST_PG_HOST:=localhost}"
: "${SKADIA_TEST_PG_PORT:=5432}"
: "${SKADIA_TEST_PG_USER:=skadia}"
: "${SKADIA_TEST_PG_PASSWORD:=skadia_dev_password}"
: "${SKADIA_TEST_PG_ADMIN_DB:=postgres}"
# Database name prefix. Only the test suite of this script overrides it, so its
# fixtures stay invisible to gc runs that use the default prefix.
: "${SKADIA_TEST_DB_NAME_PREFIX:=skadia_test_}"

test_db_name_prefix() {
  if [[ ! "$SKADIA_TEST_DB_NAME_PREFIX" =~ ^[a-z][a-z0-9_]{0,40}_$ ]]; then
    echo "test_db.sh: invalid SKADIA_TEST_DB_NAME_PREFIX '$SKADIA_TEST_DB_NAME_PREFIX'" >&2
    return 1
  fi
  printf '%s' "$SKADIA_TEST_DB_NAME_PREFIX"
}

worktree_root() {
  git rev-parse --show-toplevel 2>/dev/null
}

worktree_slug_for_path() {
  local path identity
  path="$(git -C "$1" rev-parse --show-toplevel 2>/dev/null)" || {
    echo "test_db.sh: not inside a git worktree" >&2
    return 1
  }
  identity="$(stat -Lc '%d:%i' "$path")" || return 1
  printf '%s' "$identity" | sha256sum | cut -c1-12
}

# worktree_slug names the database and the lock of the current worktree.
# SKADIA_TEST_DB_INSTANCE selects a further database of the worktree with a
# lock of its own, so test runs of two instances can go side by side.
worktree_slug() {
  local path slug
  path="$(worktree_root)" || {
    echo "test_db.sh: not inside a git worktree" >&2
    return 1
  }
  slug="$(worktree_slug_for_path "$path")" || return 1
  if [ -n "${SKADIA_TEST_DB_INSTANCE:-}" ]; then
    slug="$(printf '%s:%s' "$slug" "$SKADIA_TEST_DB_INSTANCE" | sha256sum | cut -c1-12)"
  fi
  printf '%s' "$slug"
}

worktree_db_name() {
  local slug prefix
  prefix="$(test_db_name_prefix)" || return 1
  slug="$(worktree_slug)" || return 1
  [ -n "$slug" ] || {
    echo "test_db.sh: could not derive a test-DB name" >&2
    return 1
  }
  printf '%s%s' "$prefix" "$slug"
}

psql_admin() {
  PGPASSWORD="$SKADIA_TEST_PG_PASSWORD" psql \
    -h "$SKADIA_TEST_PG_HOST" -p "$SKADIA_TEST_PG_PORT" \
    -U "$SKADIA_TEST_PG_USER" -d "$SKADIA_TEST_PG_ADMIN_DB" \
    -v ON_ERROR_STOP=1 --no-psqlrc -tA "$@"
}

psql_test() {
  local db
  db="$(worktree_db_name)" || return 1
  PGPASSWORD="$SKADIA_TEST_PG_PASSWORD" psql \
    -h "$SKADIA_TEST_PG_HOST" -p "$SKADIA_TEST_PG_PORT" \
    -U "$SKADIA_TEST_PG_USER" -d "$db" \
    -v ON_ERROR_STOP=1 --no-psqlrc -tA "$@"
}

# worktree_dsn fails instead of printing a DSN without a database name: such a
# DSN connects to the role's default database, which is not a test database.
worktree_dsn() {
  local db
  db="$(worktree_db_name)" || return 1
  printf 'postgres://%s:%s@%s:%s/%s?sslmode=disable' \
    "$SKADIA_TEST_PG_USER" "$SKADIA_TEST_PG_PASSWORD" \
    "$SKADIA_TEST_PG_HOST" "$SKADIA_TEST_PG_PORT" "$db"
}

migrations_fingerprint() {
  local repo_root
  repo_root="$(worktree_root)"
  migrations_fingerprint_for_root "$repo_root"
}

migrations_fingerprint_for_root() {
	local repo_root="$1"
	(
		cd "$repo_root" || exit
    {
      find services/api/internal/migrate \
      \( -name '*.up.sql' -o -name '*.down.sql' \
      -o -name 'migrate.go' -o -name 'migrations.go' -o -name 'role_bootstrap.go' -o -name 'role_bootstrap_test.go' \
      -o -name 'migration_*_test.go' \) -print0
      # Shared table rules are assembled from the application predicates.
      local src
      for src in services/api/internal/accesssql/*.go; do
        if [ -f "$src" ]; then printf '%s\0' "$src"; fi
      done
    } \
      | LC_ALL=C sort -z \
      | while IFS= read -r -d '' f; do
          printf '%s\0' "$f"
          cat "$f"
          printf '\0'
        done \
      | sha256sum | cut -c1-16
  )
}

worktree_db_lock_file() {
  [[ "$1" =~ ^[0-9a-f]{12}$ ]] || return 1
  printf '/tmp/skadia-test-db-%s.lock' "$1"
}

cmd_with_worktree_db_lock() {
  local slug lock_file
  slug="$(worktree_slug)" || return 1
  lock_file="$(worktree_db_lock_file "$slug")" || return 1

  exec 9>"$lock_file"
  flock -x 9 || { echo "test_db.sh: could not acquire lock $lock_file" >&2; return 1; }

  if [ -n "${SKADIA_TEST_LOCK_HOLD_SECONDS:-}" ]; then
    sleep "$SKADIA_TEST_LOCK_HOLD_SECONDS"
  fi

  "$@"
}

# register_test_db records the worktree path, branch, and last use in the
# database comment. gc reads it from the admin database without connecting to
# the test database, so a database whose first migration failed (and that
# therefore has no _test_meta) can still be collected. idle_seconds backdates
# the last use (tests only).
register_test_db() {
  local db="$1" path="$2" branch="$3" idle="${4:-0}"
  [[ "$idle" =~ ^[0-9]{1,10}$ ]] || idle=0
  case "$path" in
    *$'\n'*|*$'\t'*)
      echo "test_db.sh: worktree path contains a newline or tab; $db stays unregistered" >&2
      return 0 ;;
  esac
  psql_admin --set=db="$db" --set=path="$path" --set=branch="$branch" \
    --set=idle="$idle" >/dev/null <<'SQL'
SELECT format('COMMENT ON DATABASE %I IS %L', :'db',
  E'skadia-test-db v1\nlast_used_epoch='
  || (floor(extract(epoch FROM now())) - :idle)::bigint
  || E'\nbranch=' || translate(:'branch', E'\n\t', '  ')
  || E'\nworktree_path=' || :'path') \gexec
SQL
}

# DROP DATABASE leaves its roles in the cluster. Migrations mark every role
# they create for a database: capture the OIDs of the marked roles before
# dropping. Going by the mark also removes a role the database no longer
# refers to, and stays complete when a migration adds another role. DROP ROLE
# fails by itself while another database still uses the role. No role is
# removed when DROP DATABASE fails. DROP OWNED takes back rights on the server
# itself, such as setting a parameter.
drop_test_database() {
  local db="$1"
  psql_admin --set=db="$db" --set=VERBOSITY="${2:-default}" <<'SQL'
SELECT coalesce(array_agg(r.oid), '{}'::oid[]) AS scoped_roles
FROM pg_roles r
WHERE shobj_description(r.oid, 'pg_authid') = 'Skadia database role for ' || :'db'
  AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls) \gset
DROP DATABASE IF EXISTS :"db";
SELECT format('DROP OWNED BY %1$I; DROP ROLE %1$I', rolname) FROM pg_roles
WHERE oid = ANY(:'scoped_roles'::oid[])
  AND NOT EXISTS (SELECT FROM pg_database WHERE datname = :'db') \gexec
SQL
}

cmd_ensure_locked() {
  local db fingerprint repo_root branch
  db="$(worktree_db_name)"
  fingerprint="$(migrations_fingerprint)"
  repo_root="$(worktree_root)"
  branch="$(git rev-parse --abbrev-ref HEAD)"
  # The name of an instance is only a part of a hash: inspect shows it here.
  [ -z "${SKADIA_TEST_DB_INSTANCE:-}" ] || branch="$branch [$SKADIA_TEST_DB_INSTANCE]"

  local needs_rebuild=1
  if psql_admin --set=db="$db" <<'SQL' | grep -q 1; then
SELECT 1 FROM pg_database WHERE datname = :'db';
SQL
    local current_fp
    current_fp="$(psql_test -c "SELECT migrations_fingerprint FROM _test_meta WHERE id = 1" 2>/dev/null | tr -d '[:space:]' || true)"
    if [ "$current_fp" = "$fingerprint" ]; then
      needs_rebuild=0
    fi
  fi

  if [ "$needs_rebuild" -eq 0 ]; then
    # Refresh the path too: `git worktree move` keeps the slug but changes it.
    psql_test --set=repo_root="$repo_root" --set=branch="$branch" >/dev/null <<'SQL'
UPDATE _test_meta
SET worktree_path = :'repo_root', branch = :'branch', last_used_at = now()
WHERE id = 1;
SQL
    register_test_db "$db" "$repo_root" "$branch"
    echo "test_db.sh: $db is current (fingerprint=$fingerprint)" >&2
    return 0
  fi

  echo "test_db.sh: rebuilding $db (fingerprint=$fingerprint)" >&2

  psql_admin --set=db="$db" <<'SQL'
SELECT pg_terminate_backend(pid)
FROM pg_stat_activity
WHERE datname = :'db' AND pid <> pg_backend_pid();
SQL
  drop_test_database "$db"
  # The data is disposable, so a commit does not wait for the disk. Migrations
  # and tests commit thousands of times, and every wait costs extra writes.
  psql_admin --set=db="$db" --set=owner="$SKADIA_TEST_PG_USER" <<'SQL'
CREATE DATABASE :"db" OWNER :"owner";
ALTER DATABASE :"db" SET synchronous_commit = off;
SQL
  register_test_db "$db" "$repo_root" "$branch"

	(
		cd "$repo_root/services/api" || exit
		DATABASE_URL="$(worktree_dsn)" go run ./cmd/migrate
	) >&2

  psql_test \
    --set=repo_root="$repo_root" \
    --set=branch="$branch" \
    --set=fingerprint="$fingerprint" \
    <<'SQL'
CREATE TABLE _test_meta (
  id INT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  worktree_path TEXT NOT NULL,
  branch TEXT NOT NULL,
  migrations_fingerprint TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_used_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO _test_meta (worktree_path, branch, migrations_fingerprint)
VALUES (:'repo_root', :'branch', :'fingerprint');
SQL
  register_test_db "$db" "$repo_root" "$branch"
}

cmd_ensure() {
  test_server_ensure_running
  auto_gc_maybe
  cmd_with_worktree_db_lock cmd_ensure_locked
}
cmd_emit_url() {
  local dsn
  dsn="$(worktree_dsn)" || return 1
  printf 'export TEST_DATABASE_URL="%s"\n' "$dsn"
}
cmd_run() {
  if [ "${1:-}" != "--" ]; then
    echo "test_db.sh run: missing '--' separator before command" >&2
    return 2
  fi
  shift
  if [ $# -eq 0 ]; then
    echo "test_db.sh run: no command given after '--'" >&2
    return 2
  fi
  test_server_ensure_running
  auto_gc_maybe
  cmd_with_worktree_db_lock cmd_ensure_locked
  local dsn
  dsn="$(worktree_dsn)" || return 1
  # Tests that need the programs of the server itself, such as pg_dump.
  if [ "${TEST_DB_USES_SERVER:-0}" = 1 ]; then
    test_server_load_runtime
    export SKADIA_TEST_PG_EXEC="${TEST_SERVER_RUNTIME[*]} exec -i $TEST_SERVER_NAME"
  fi
  TEST_DATABASE_URL="$dsn" DATABASE_URL="$dsn" exec "$@"
}
cmd_drop() {
  local db
  db="$(worktree_db_name)"
  psql_admin --set=db="$db" <<'SQL' >/dev/null
SELECT pg_terminate_backend(pid)
FROM pg_stat_activity
WHERE datname = :'db' AND pid <> pg_backend_pid();
SQL
  drop_test_database "$db" >/dev/null
  echo "test_db.sh: dropped $db" >&2
}
# Minimum seconds between two automatic gc runs started by ensure/run.
: "${SKADIA_TEST_DB_AUTO_GC_INTERVAL:=3600}"
# gc never drops a database that was used more recently than this.
TEST_DB_GC_MIN_IDLE_SECONDS=3600

TEST_DB_LIB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# gc_state_file names the gc lock and the rate-limit stamp in the directory
# that all worktrees of the repository share (see test_db_state_dir).
gc_state_file() {
  local dir
  dir="$(test_db_state_dir)" || return 1
  printf '%s/skadia-test-db-gc-%s.%s' "$dir" "$(id -u)" "$1"
}

# auto_gc_enabled: SKADIA_TEST_DB_AUTO_GC=0|1 decides explicitly; otherwise the
# automatic gc runs everywhere except in CI, where the database server is
# ephemeral and holds no leftover databases.
auto_gc_enabled() {
  case "${SKADIA_TEST_DB_AUTO_GC:-}" in
    0|false|no|off) return 1 ;;
    1|true|yes|on) return 0 ;;
  esac
  case "${CI:-}" in
    ''|0|false) return 0 ;;
    *) return 1 ;;
  esac
}

# auto_gc_maybe runs `gc --auto` at most once per interval. It is best effort:
# it never changes the exit status of ensure/run and writes only to stderr.
auto_gc_maybe() {
  auto_gc_enabled || return 0
  command -v timeout >/dev/null 2>&1 || return 0
  command -v flock >/dev/null 2>&1 || return 0
  local interval="$SKADIA_TEST_DB_AUTO_GC_INTERVAL" stamp last now
  [[ "$interval" =~ ^[0-9]+$ ]] || interval=3600
  stamp="$(gc_state_file stamp)" || return 0
  if [ -e "$stamp" ]; then
    last="$(stat -c %Y "$stamp" 2>/dev/null)" || last=0
    now="$(date +%s)"
    if [ "$now" -ge "$last" ] && [ $((now - last)) -lt "$interval" ]; then
      return 0
    fi
  fi
  # Touch before running so a failing gc is also rate-limited.
  if ! touch "$stamp" 2>/dev/null; then
    echo "test_db.sh: cannot write $stamp; automatic gc skipped" >&2
    return 0
  fi
  # --foreground keeps gc in the terminal's process group, so Ctrl-C stops it.
  if ! PGCONNECT_TIMEOUT=5 timeout --foreground 60 \
      bash "$TEST_DB_LIB_DIR/../test_db.sh" gc --auto >&2; then
    echo "test_db.sh: automatic gc failed; continuing (run 'scripts/test_db.sh gc' to retry)" >&2
  fi
  return 0
}

# registered_worktree_state prints the state of a worktree path stored in
# _test_meta:
#   present - the path is a Git worktree
#   missing - the path does not exist and its parent directory is readable
#   invalid - the path exists but is not a Git worktree
#   unknown - the path cannot be checked (relative, or parent not accessible)
# Only "missing" lets gc drop a database. An existing path that is not a
# worktree (for example an unmounted mount point) and an inaccessible parent
# are treated as possibly temporarily unavailable.
registered_worktree_state() {
  local path="$1" parent
  case "$path" in
    /*) ;;
    *) echo unknown; return 0 ;;
  esac
  if [ -e "$path" ] || [ -L "$path" ]; then
    if git -C "$path" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
      echo present
    else
      echo invalid
    fi
    return 0
  fi
  parent="$(dirname -- "$path")"
  if [ -d "$parent" ] && [ -r "$parent" ] && [ -x "$parent" ]; then
    echo missing
  else
    echo unknown
  fi
}

# locked_worktree_paths lists the locked worktrees of the repository gc runs
# in. `git worktree lock` marks worktrees on removable or network storage that
# must not be pruned while unavailable; gc honours the same marker.
locked_worktree_paths() {
  { git worktree list --porcelain 2>/dev/null || true; } | awk '
    /^worktree / { path = substr($0, 10) }
    /^locked/ { print path }'
}

# gc_registration prints "<worktree_path>\t<last_used_epoch>\t<idle_seconds>"
# or nothing. The path and timestamp are stable across reads unless the
# registration changed. The database comment takes precedence over _test_meta.
gc_registration() {
  local db="$1" reg
  reg="$(psql_admin --set=db="$db" 2>/dev/null <<'SQL' && printf '.'
SELECT path || E'\t' || last_used || E'\t'
  || (floor(extract(epoch FROM now())) - last_used)::bigint
FROM (
  SELECT substring(c FROM E'\nworktree_path=([^\n\t]*)$') AS path,
         substring(c FROM E'\nlast_used_epoch=([0-9]{1,12})\n')::bigint AS last_used
  FROM (
    SELECT shobj_description(oid, 'pg_database') AS c
    FROM pg_database WHERE datname = :'db'
  ) d
  WHERE c LIKE E'skadia-test-db v1\n%'
) registration
WHERE path IS NOT NULL AND last_used IS NOT NULL;
SQL
)" || return 1
  if [ "$reg" != '.' ]; then
    printf '%s' "${reg%.}"
    return 0
  fi
  PGPASSWORD="$SKADIA_TEST_PG_PASSWORD" psql \
    -h "$SKADIA_TEST_PG_HOST" -p "$SKADIA_TEST_PG_PORT" \
    -U "$SKADIA_TEST_PG_USER" -d "$db" \
    -tA -F $'\t' -v ON_ERROR_STOP=1 --no-psqlrc \
    -c "SELECT worktree_path, extract(epoch FROM last_used_at),
              floor(extract(epoch FROM now() - last_used_at))::bigint
        FROM _test_meta WHERE id = 1" 2>/dev/null
}

# Require one complete row. A sentinel prevents command substitution from
# hiding extra newlines. A legacy worktree path can contain tabs or newlines;
# never mistake its first field for the full path of a missing worktree.
gc_read_registration() {
  local raw reg record_re=$'^/[^\t\n]*\t-?[0-9]+([.][0-9]+)?\t-?[0-9]+$'
  raw="$(gc_registration "$1" && printf '.')" || return 1
  [[ "$raw" == *$'\n.' ]] || return 1
  reg="${raw%$'\n.'}"
  [[ "$reg" =~ $record_re ]] || return 1
  printf '%s' "$reg"
}

# gc_drop_database drops one orphaned database. It never terminates sessions:
# a database with a client session is skipped, and DROP DATABASE without FORCE
# refuses (SQLSTATE 55006) when a client connects between the check and the
# drop. Returns 0 when dropped, 2 when in use, 1 on other errors.
gc_drop_database() {
  local db="$1" clients err
  clients="$(psql_admin --set=db="$db" <<'SQL'
SELECT count(*) FROM pg_stat_activity
WHERE datname = :'db' AND backend_type = 'client backend';
SQL
)" || return 1
  [ "$clients" = "0" ] || return 2
  if ! err="$(drop_test_database "$db" sqlstate 2>&1 >/dev/null)"; then
    case "$err" in
      *55006*) return 2 ;;
    esac
    printf '%s\n' "$err" >&2
    return 1
  fi
  return 0
}

# Serialize local collection with ensure/run, which may have no database
# connection yet. A moved worktree still uses the same lock when its identity
# is unchanged. The subshell releases the lock on every exit path.
gc_drop_orphan_locked() (
  local db="$1" slug="$2" registration="$3" path="$4"
  local lock_file lock_fd reg idle locked
  lock_file="$(worktree_db_lock_file "$slug")" || return 2
  { exec {lock_fd}>>"$lock_file"; } 2>/dev/null || return 2
  flock -n "$lock_fd" 2>/dev/null || return 2

  reg="$(gc_read_registration "$db")" || return 2
  idle="${reg##*$'\t'}"
  [ "${reg%$'\t'*}" = "$registration" ] || return 2
  [ "$idle" -ge "$TEST_DB_GC_MIN_IDLE_SECONDS" ] || return 2
  [ "$(registered_worktree_state "$path")" = missing ] || return 2
  locked="$(locked_worktree_paths)" || return 2
  if grep -Fxq -- "$path" <<<"$locked"; then
    return 2
  fi
  gc_drop_database "$db"
)

# cmd_gc drops test databases whose registered worktree no longer exists.
# With --auto (used by ensure/run) it skips when another gc is running and
# reports only dropped databases and errors.
cmd_gc() {
  local auto=0
  case "${1:-}" in
    --auto) auto=1 ;;
    '') ;;
    *) echo "test_db.sh gc: unknown argument '$1'" >&2; return 2 ;;
  esac

  local prefix_re
  prefix_re="$(test_db_name_prefix)" || return 1

  local lock_file
  lock_file="$(gc_state_file lock)" || return 1
  exec 8>"$lock_file" || { echo "test_db.sh: could not open $lock_file" >&2; return 1; }
  if [ "$auto" -eq 1 ]; then
    flock -n 8 || return 0
  else
    flock -w 120 8 || { echo "test_db.sh: another gc holds $lock_file" >&2; return 1; }
  fi

  local log_keep=1 prefix="test_db.sh:"
  if [ "$auto" -eq 1 ]; then
    log_keep=0
    prefix="test_db.sh: auto-gc:"
  fi

  local current_db locked dbs failures=0
  current_db="$(worktree_db_name 2>/dev/null)" || current_db=""
  locked="$(locked_worktree_paths)" || locked=""
  dbs="$(psql_admin --set=re="^${prefix_re}[0-9a-f]{12}\$" <<'SQL'
SELECT datname FROM pg_database WHERE datname ~ :'re' ORDER BY datname;
SQL
)" || return 1

  local db reg registration path idle state rc
  while IFS= read -r db; do
    [ -n "$db" ] || continue
    if [ "$db" = "$current_db" ]; then
      continue
    fi
    if ! reg="$(gc_read_registration "$db")"; then
      [ "$log_keep" -eq 0 ] || echo "$prefix $db has no valid registration - leaving alone" >&2
      continue
    fi
    registration="${reg%$'\t'*}"
    path="${registration%%$'\t'*}"
    idle="${reg##*$'\t'}"
    state="$(registered_worktree_state "$path")"
    case "$state" in
      present)
        # A run can hold its instance lock while compiling without a database
        # connection. A stale registration alone cannot prove it is unused.
        # Keep every database at a live worktree, including named instances.
        continue ;;
      invalid)
        [ "$log_keep" -eq 0 ] || echo "$prefix $db: $path exists but is not a Git worktree - leaving alone" >&2
        continue ;;
      unknown)
        [ "$log_keep" -eq 0 ] || echo "$prefix $db: cannot check $path - leaving alone" >&2
        continue ;;
    esac
    if [ -n "$locked" ] && grep -Fxq -- "$path" <<<"$locked"; then
      [ "$log_keep" -eq 0 ] || echo "$prefix $db: worktree $path is locked - leaving alone" >&2
      continue
    fi
    if [ "$idle" -lt "$TEST_DB_GC_MIN_IDLE_SECONDS" ]; then
      [ "$log_keep" -eq 0 ] || echo "$prefix $db: used ${idle}s ago - leaving alone" >&2
      continue
    fi
    rc=0
    gc_drop_orphan_locked "$db" "${db#"$prefix_re"}" "$registration" "$path" || rc=$?
    case "$rc" in
      0) echo "$prefix dropped $db (worktree $path gone)" >&2 ;;
      2) [ "$log_keep" -eq 0 ] || echo "$prefix $db is in use or no longer collectible - leaving alone" >&2 ;;
      *) echo "$prefix could not drop $db" >&2; failures=$((failures + 1)) ;;
    esac
  done <<< "$dbs"

  local roles
  roles="$(psql_admin -c "
    SELECT r.rolname
    FROM pg_roles r
    WHERE r.rolname LIKE 'skadia\_test\_ro\_%' ESCAPE '\'
      AND (r.rolvaliduntil IS NULL OR r.rolvaliduntil < now())
      AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.usename = r.rolname)
      AND NOT EXISTS (SELECT 1 FROM pg_shdepend d WHERE d.refobjid = r.oid)
    ORDER BY r.rolname")" || return 1
  local role
  while IFS= read -r role; do
    [ -n "$role" ] || continue
    if psql_admin --set=role="$role" <<'SQL' >/dev/null
DROP ROLE IF EXISTS :"role";
SQL
    then
      echo "$prefix dropped orphaned readonly role $role" >&2
    else
      echo "$prefix could not drop readonly role $role" >&2
      failures=$((failures + 1))
    fi
  done <<< "$roles"

  [ "$failures" -eq 0 ]
}

cmd_inspect() {
  printf 'db_name\tworktree_path\tbranch\tlast_used_at\tfingerprint\n'
  local dbs prefix_re
  prefix_re="$(test_db_name_prefix)" || return 1
  dbs="$(psql_admin --set=re="^${prefix_re}" <<'SQL'
SELECT datname FROM pg_database WHERE datname ~ :'re' ORDER BY datname;
SQL
)"
  while IFS= read -r db; do
    [ -n "$db" ] || continue
    local meta
    meta="$(PGPASSWORD="$SKADIA_TEST_PG_PASSWORD" psql \
      -h "$SKADIA_TEST_PG_HOST" -p "$SKADIA_TEST_PG_PORT" \
      -U "$SKADIA_TEST_PG_USER" -d "$db" \
      -tA -F $'\t' -v ON_ERROR_STOP=1 --no-psqlrc \
      -c "SELECT worktree_path, branch, last_used_at, migrations_fingerprint FROM _test_meta WHERE id = 1" \
      2>/dev/null || printf '(no _test_meta)\t\t\t')"
    printf '%s\t%s\n' "$db" "$meta"
  done <<< "$dbs"
}

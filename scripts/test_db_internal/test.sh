#!/usr/bin/env bash
# scripts/test_db_internal/test.sh - smoke tests for test_db.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TEST_DB_SH="$SCRIPT_DIR/../test_db.sh"
cleanup_paths=()
cleanup_dirs=()
cleanup_dbs=()
restore_specs=()

# A test server is found through its record in the state directory, which
# the suite replaces below. Name the server explicitly first, so the suite
# uses it too and does not fall back to the development database server.
suite_server="$(
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  [ "$TEST_DB_USES_SERVER" = 1 ] || exit 0
  test_server_ensure_running >&2 || exit 1
  printf '%s %s %s %s %s' "$SKADIA_TEST_PG_HOST" "$SKADIA_TEST_PG_PORT" \
    "$SKADIA_TEST_PG_USER" "$SKADIA_TEST_PG_PASSWORD" "$SKADIA_TEST_PG_ADMIN_DB"
)"
if [ -n "$suite_server" ]; then
  read -r SKADIA_TEST_PG_HOST SKADIA_TEST_PG_PORT SKADIA_TEST_PG_USER \
    SKADIA_TEST_PG_PASSWORD SKADIA_TEST_PG_ADMIN_DB <<<"$suite_server"
  export SKADIA_TEST_PG_HOST SKADIA_TEST_PG_PORT SKADIA_TEST_PG_USER \
    SKADIA_TEST_PG_PASSWORD SKADIA_TEST_PG_ADMIN_DB
fi

# Keep gc lock/stamp files out of the repository's Git directory, and keep the
# automatic gc off unless a test enables it explicitly.
GC_STATE_DIR="$(mktemp -d)"
export SKADIA_TEST_DB_STATE_DIR="$GC_STATE_DIR"
export SKADIA_TEST_DB_AUTO_GC=0
# The tests name the instances they use.
unset SKADIA_TEST_DB_INSTANCE
# Test databases and fixtures use their own prefix: the suite never touches the
# developer's skadia_test_* databases, and gc runs of other sessions never touch
# the fixtures.
FIX=skadia_tfix_
export SKADIA_TEST_DB_NAME_PREFIX="$FIX"
cleanup_dirs+=("$GC_STATE_DIR")

drop_fixture_dbs() {
  local db
  for db in "${cleanup_dbs[@]:-}"; do
    [ -n "$db" ] || continue
    (
      # shellcheck source=lib.sh
      source "$SCRIPT_DIR/lib.sh"
      psql_admin --set=db="$db" <<'SQL' >/dev/null 2>&1 || true
SELECT pg_terminate_backend(pid) FROM pg_stat_activity
WHERE datname = :'db' AND pid <> pg_backend_pid();
SQL
      drop_test_database "$db" >/dev/null
    )
  done
  cleanup_dbs=()
}

cleanup() {
  local spec backup target
  # A record that a server test left behind must not choose the server.
  rm -f "$GC_STATE_DIR"/skadia-test-db-server-*.record
  # The suite's own worktree database also uses the fixture prefix; do not
  # leave it behind.
  cleanup_dbs+=("$FIX$(source "$SCRIPT_DIR/lib.sh"; worktree_slug 2>/dev/null)")
  drop_fixture_dbs
  for spec in "${restore_specs[@]:-}"; do
    backup="${spec%%::*}"
    target="${spec#*::}"
    if [ -f "$backup" ]; then
      cp "$backup" "$target"
      rm -f "$backup"
    fi
  done
  if [ "${#cleanup_paths[@]}" -gt 0 ]; then
    rm -f "${cleanup_paths[@]}"
  fi
  if [ "${#cleanup_dirs[@]}" -gt 0 ]; then
    rm -rf "${cleanup_dirs[@]}"
  fi
}
trap cleanup EXIT
trap 'cleanup; exit 130' INT TERM

assert_eq() {
  local actual="$1" expected="$2" name="$3"
  if [ "$actual" = "$expected" ]; then
    echo "  PASS: $name"
  else
    echo "  FAIL: $name"
    echo "    actual:   $actual"
    echo "    expected: $expected"
    TEST_FAILED=1
    return 1
  fi
}

# run_test fails when the test returns non-zero or when any assertion inside
# it failed, also one whose status the test did not propagate. Fixture
# databases are dropped after every test.
run_test() {
  echo "=== $1 ==="
  TEST_FAILED=0
  local rc=0
  "$@" || rc=$?
  drop_fixture_dbs
  if [ "$rc" -ne 0 ] || [ "$TEST_FAILED" -ne 0 ]; then
    echo "  test runner: FAILURE"
    exit 1
  fi
}

test_help_exits_zero() {
  "$TEST_DB_SH" help >/dev/null
}

test_emit_url_format() {
  local url
  url="$("$TEST_DB_SH" emit-url)"
  case "$url" in
    'export TEST_DATABASE_URL="postgres://'*'/skadia_tfix_'*'?sslmode=disable"')
      echo "  PASS: emit-url format" ;;
    *)
      echo "  FAIL: emit-url format mismatch"
      echo "    got: $url"
      return 1 ;;
  esac
}

test_emit_url_fails_outside_worktree() {
  local dir out rc
  dir="$(mktemp -d)"
  cleanup_dirs+=("$dir")
  set +e
  out="$(cd "$dir" && "$TEST_DB_SH" emit-url 2>/dev/null)"
  rc=$?
  set -e
  assert_eq "$rc" "1" "emit-url exits 1 outside a worktree"
  assert_eq "$out" "" "emit-url prints nothing outside a worktree"
}

test_slug_stable() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local s1 s2
  s1="$(worktree_slug)"
  s2="$(worktree_slug)"
  assert_eq "$s1" "$s2" "slug stable across calls"
  [ "${#s1}" -eq 12 ] || { echo "  FAIL: slug length != 12 (got ${#s1})"; return 1; }
  echo "  PASS: slug length is 12"
}

# Further databases of one worktree: each instance has its own database and
# its own lock, so test runs of two instances can go side by side.
test_instances_have_their_own_database_and_lock() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local main one two
  main="$(worktree_db_name)"
  one="$(SKADIA_TEST_DB_INSTANCE=1 worktree_db_name)"
  two="$(SKADIA_TEST_DB_INSTANCE=2 worktree_db_name)"
  assert_eq "$(SKADIA_TEST_DB_INSTANCE='' worktree_db_name)" "$main" "an empty instance is the usual database"
  assert_eq "$(SKADIA_TEST_DB_INSTANCE=1 worktree_db_name)" "$one" "the name of an instance is stable"
  assert_eq "$(printf '%s\n' "$main" "$one" "$two" | sort -u | grep -cE "^${FIX}[0-9a-f]{12}\$")" "3" \
    "every instance has a database name of its own"

  # The first run of instance 1 holds the lock until the file "release" is
  # there, or for a minute. Each run writes down when it has its lock.
  local dir first second
  dir="$(mktemp -d)"
  cleanup_dirs+=("$dir")
  # shellcheck disable=SC2016  # $0 is the folder, given to the inner shell.
  SKADIA_TEST_DB_INSTANCE=1 cmd_with_worktree_db_lock bash -c '
    echo "instance 1" >> "$0/log"
    for _ in {1..600}; do [ ! -e "$0/release" ] || break; sleep 0.1; done
    echo "instance 1 ends" >> "$0/log"' "$dir" &
  first=$!
  until [ -s "$dir/log" ]; do
    kill -0 "$first" || return 1
    sleep 0.1
  done
  # shellcheck disable=SC2016
  SKADIA_TEST_DB_INSTANCE=1 cmd_with_worktree_db_lock bash -c 'echo "instance 1 again" >> "$0/log"' "$dir" &
  second=$!
  # shellcheck disable=SC2016
  (SKADIA_TEST_DB_INSTANCE=2 cmd_with_worktree_db_lock bash -c 'echo "instance 2" >> "$0/log"' "$dir")
  touch "$dir/release"
  wait "$first"
  wait "$second"
  assert_eq "$(paste -sd, "$dir/log")" "instance 1,instance 2,instance 1 ends,instance 1 again" \
    "instances do not wait for each other, runs of one instance do"
}

test_slug_same_for_home_aliases() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local root alt_root s1 s2
  root="$(git rev-parse --show-toplevel)"
  case "$root" in
    /home/*) alt_root="/var${root}" ;;
    /var/home/*) alt_root="${root#/var}" ;;
    *) echo "  PASS: no /home <-> /var/home alias on this checkout"; return 0 ;;
  esac
  if [ ! -d "$alt_root" ]; then
    echo "  PASS: alias path $alt_root not present"
    return 0
  fi
  if [ "$(stat -Lc '%d:%i' "$root")" != "$(stat -Lc '%d:%i' "$alt_root")" ]; then
    echo "  PASS: alias path is not the same inode"
    return 0
  fi
  s1="$(worktree_slug_for_path "$root")"
  s2="$(worktree_slug_for_path "$alt_root")"
  assert_eq "$s1" "$s2" "slug stable across /home and /var/home aliases"
}

test_fingerprint_changes_on_content_edit() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local fixture fp1 fp2 tmpfile
  fixture="$(make_fingerprint_fixture)"
  fp1="$(migrations_fingerprint_for_root "$fixture")"
  tmpfile="$(mktemp -p "$fixture/services/api/internal/migrate/migrations" \
    test_fingerprint_XXXXXX.up.sql)"
  echo "-- temporary marker" > "$tmpfile"
  fp2="$(migrations_fingerprint_for_root "$fixture")"
  if [ "$fp1" = "$fp2" ]; then
    echo "  FAIL: fingerprint unchanged after adding migration file"
    return 1
  fi
  local bootstrap
  for bootstrap in role_bootstrap.go role_bootstrap_test.go; do
    fp1="$fp2"
    echo "package migrate" > "$fixture/services/api/internal/migrate/$bootstrap"
    fp2="$(migrations_fingerprint_for_root "$fixture")"
    if [ "$fp1" = "$fp2" ]; then
      echo "  FAIL: fingerprint ignores $bootstrap"
      return 1
    fi
  done
  mkdir -p "$fixture/services/api/internal/accesssql"
  echo "package accesssql" > "$fixture/services/api/internal/accesssql/account_shared.go"
  fp1="$(migrations_fingerprint_for_root "$fixture")"
  echo "// changed" >> "$fixture/services/api/internal/accesssql/account_shared.go"
  fp2="$(migrations_fingerprint_for_root "$fixture")"
  if [ "$fp1" = "$fp2" ]; then
    echo "  FAIL: fingerprint ignores shared account rules"
    return 1
  fi
  echo "  PASS: fingerprint reacts to file add"
}

test_fingerprint_changes_on_filename_only_edit() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local fixture target fp1 fp2
  fixture="$(make_fingerprint_fixture)"
  target="$fixture/services/api/internal/migrate/migrations/000001_init_extensions.up.sql"
  fp1="$(migrations_fingerprint_for_root "$fixture")"
  echo "-- modified" >> "$target"
  fp2="$(migrations_fingerprint_for_root "$fixture")"
  if [ "$fp1" = "$fp2" ]; then
    echo "  FAIL: fingerprint unchanged after content edit"
    return 1
  fi
  echo "  PASS: fingerprint reacts to content edit"
}

make_fingerprint_fixture() {
  local fixture
  fixture="$(mktemp -d)"
  cleanup_dirs+=("$fixture")
  mkdir -p "$fixture/services/api/internal/migrate/migrations"
  printf '%s\n' '-- fixture migration' > \
    "$fixture/services/api/internal/migrate/migrations/000001_init_extensions.up.sql"
  printf '%s\n' '-- fixture down migration' > \
    "$fixture/services/api/internal/migrate/migrations/000001_init_extensions.down.sql"
  printf '%s\n' 'package migrate' > "$fixture/services/api/internal/migrate/migrate.go"
  printf '%s\n' 'package migrations_test' > \
    "$fixture/services/api/internal/migrate/migrations/migration_000001_test.go"
  printf '%s\n' "$fixture"
}

test_ensure_creates_db_first_call() {
  "$TEST_DB_SH" drop >/dev/null 2>&1 || true

  "$TEST_DB_SH" ensure >/dev/null
  local url
  url="$("$TEST_DB_SH" emit-url | sed 's/^export TEST_DATABASE_URL="//; s/"$//')"
  PGPASSWORD=skadia_dev_password psql "$url" -c "SELECT 1 FROM activity_lift_candidates LIMIT 0" \
    >/dev/null 2>&1 \
    || { echo "  FAIL: activity_lift_candidates not present after ensure"; return 1; }
  echo "  PASS: ensure creates DB and applies migrations"
  local commit_setting
  commit_setting="$(source "$SCRIPT_DIR/lib.sh"; psql_test -c "SELECT setting, source FROM pg_settings WHERE name = 'synchronous_commit'")"
  assert_eq "$commit_setting" "off|database" "commits in the test DB do not wait for the disk"
  local comment_path
  comment_path="$(source "$SCRIPT_DIR/lib.sh"; gc_registration "$(worktree_db_name)" | cut -f1)"
  assert_eq "$comment_path" "$(git rev-parse --show-toplevel)" "ensure registers the worktree path in the database comment"
}

test_ensure_idempotent_when_fingerprint_unchanged() {
  "$TEST_DB_SH" ensure >/dev/null
  local first_created second_created
  first_created="$(source "$SCRIPT_DIR/lib.sh"; psql_test -c "SELECT created_at FROM _test_meta WHERE id = 1")"
  sleep 1
  "$TEST_DB_SH" ensure >/dev/null
  second_created="$(source "$SCRIPT_DIR/lib.sh"; psql_test -c "SELECT created_at FROM _test_meta WHERE id = 1")"
  if [ "$first_created" != "$second_created" ]; then
    echo "  FAIL: ensure rebuilt DB despite unchanged fingerprint"
    return 1
  fi
  echo "  PASS: ensure is idempotent on unchanged fingerprint"
}

test_ensure_concurrent_calls_serialize() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local db
  db="$(worktree_db_name)"
  psql_admin -c "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '$db' AND pid <> pg_backend_pid()" >/dev/null
  drop_test_database "$db" >/dev/null
  rm -f "/tmp/skadia-test-db-$(worktree_slug).lock"

  local pid1 pid2 start2 end2
  ( SKADIA_TEST_LOCK_HOLD_SECONDS=2 "$TEST_DB_SH" ensure \
      >/tmp/test_db_concurrent_1.log 2>&1 ) &
  pid1=$!
  sleep 0.5
  start2=$(date +%s%N)
  ( "$TEST_DB_SH" ensure >/tmp/test_db_concurrent_2.log 2>&1 ) &
  pid2=$!
  wait "$pid1"
  wait "$pid2"
  end2=$(date +%s%N)

  local pid2_wait_ms=$(( (end2 - start2) / 1000000 ))
  if [ "$pid2_wait_ms" -lt 1000 ]; then
    echo "  FAIL: pid2 finished in ${pid2_wait_ms}ms - lock did not block"
    return 1
  fi
  if ! grep -q "is current" /tmp/test_db_concurrent_2.log; then
    echo "  FAIL: pid2 did not see 'is current' - race or rebuild loop"
    cat /tmp/test_db_concurrent_2.log
    return 1
  fi

  rm -f /tmp/test_db_concurrent_1.log /tmp/test_db_concurrent_2.log
  echo "  PASS: concurrent ensure serializes (pid2 waited ${pid2_wait_ms}ms)"
}

test_run_sets_both_urls_in_subprocess() {
  "$TEST_DB_SH" ensure >/dev/null
  local out expected_test expected_main
  out="$("$TEST_DB_SH" run -- env | grep -E '^(TEST_DATABASE_URL|DATABASE_URL)=' | sort)"
  expected_test="$("$TEST_DB_SH" emit-url | sed 's/^export //; s/"$//; s/="/=/')"
  expected_main="$(echo "$expected_test" | sed 's/^TEST_DATABASE_URL=/DATABASE_URL=/')"
  if [ "$out" != "$(printf '%s\n%s\n' "$expected_main" "$expected_test" | sort)" ]; then
    echo "  FAIL: run did not set both URLs"
    echo "    got: $out"
    return 1
  fi
  echo "  PASS: run sets both DATABASE_URL and TEST_DATABASE_URL"
}

test_run_passes_through_exit_code() {
  set +e
  "$TEST_DB_SH" run -- bash -c "exit 42"
  local code=$?
  set -e
  if [ "$code" -ne 42 ]; then
    echo "  FAIL: exit code passthrough (got $code, want 42)"
    return 1
  fi
  echo "  PASS: run passes through exit code"
}

test_drop_removes_db() {
  "$TEST_DB_SH" ensure >/dev/null
  "$TEST_DB_SH" drop >/dev/null
  local db exists
  db="$(source "$SCRIPT_DIR/lib.sh"; worktree_db_name)"
  exists="$(source "$SCRIPT_DIR/lib.sh"; psql_admin -c "SELECT 1 FROM pg_database WHERE datname = '$db'" 2>/dev/null || true)"
  if [ -n "$exists" ]; then
    echo "  FAIL: DB $db still exists after drop"
    return 1
  fi
  echo "  PASS: drop removes DB"
}

test_drop_idempotent() {
  "$TEST_DB_SH" drop >/dev/null
  "$TEST_DB_SH" drop >/dev/null
  echo "  PASS: drop is idempotent"
}

test_inspect_lists_current_db() {
  "$TEST_DB_SH" ensure >/dev/null
  local db out
  db="$(source "$SCRIPT_DIR/lib.sh"; worktree_db_name)"
  out="$("$TEST_DB_SH" inspect)"
  if ! grep -q "$db" <<<"$out"; then
    echo "  FAIL: inspect did not list current DB"
    return 1
  fi
  echo "  PASS: inspect lists current DB"
}

# make_registered_db creates a database with a _test_meta row that points at
# the given worktree path, as ensure would. idle_seconds backdates
# last_used_at; the default is older than the gc idle guard.
make_registered_db() {
  local name="$1" path="$2" idle="${3:-7200}" fingerprint="${4:-deadbeef}"
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  cleanup_dbs+=("$name")
  psql_admin --set=db="$name" --set=owner="$SKADIA_TEST_PG_USER" <<'SQL' >/dev/null
SET client_min_messages = warning;
SELECT pg_terminate_backend(pid)
FROM pg_stat_activity
WHERE datname = :'db' AND pid <> pg_backend_pid();
SQL
  drop_test_database "$name" >/dev/null
  psql_admin --set=db="$name" --set=owner="$SKADIA_TEST_PG_USER" <<'SQL' >/dev/null
CREATE DATABASE :"db" OWNER :"owner";
SQL
  [ "$path" != "-" ] || return 0
  fixture_psql "$name" --set=path="$path" --set=idle="$idle" \
    --set=fp="$fingerprint" >/dev/null <<'SQL'
CREATE TABLE _test_meta (
  id INT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  worktree_path TEXT,
  branch TEXT,
  migrations_fingerprint TEXT,
  created_at TIMESTAMPTZ DEFAULT now(),
  last_used_at TIMESTAMPTZ DEFAULT now()
);
INSERT INTO _test_meta (worktree_path, branch, migrations_fingerprint, last_used_at)
VALUES (:'path', 'feature/fixture', :'fp', now() - make_interval(secs => :idle));
SQL
}

fixture_psql() {
  local db="$1"
  shift
  PGPASSWORD="$SKADIA_TEST_PG_PASSWORD" psql \
    -h "$SKADIA_TEST_PG_HOST" -p "$SKADIA_TEST_PG_PORT" \
    -U "$SKADIA_TEST_PG_USER" -d "$db" \
    -v ON_ERROR_STOP=1 --no-psqlrc -tA "$@"
}

db_exists() {
  local out
  out="$(source "$SCRIPT_DIR/lib.sh"; psql_admin --set=db="$1" <<'SQL'
SELECT 1 FROM pg_database WHERE datname = :'db';
SQL
)"
  [ "$out" = "1" ]
}

assert_db_dropped() {
  if db_exists "$1"; then
    echo "  FAIL: $2"
    TEST_FAILED=1
    return 1
  fi
  echo "  PASS: $2"
}

assert_db_kept() {
  if ! db_exists "$1"; then
    echo "  FAIL: $2"
    TEST_FAILED=1
    return 1
  fi
  echo "  PASS: $2"
}

# make_git_repo creates a repository whose commit contains the files the
# migration fingerprint reads, so ensure can treat a fixture database as current.
make_git_repo() {
  local dir
  dir="$(mktemp -d)"
  cleanup_dirs+=("$dir")
  git -C "$dir" init -q
  mkdir -p "$dir/services/api/internal/migrate/migrations"
  printf '%s\n' '-- fixture migration' > \
    "$dir/services/api/internal/migrate/migrations/000001_init.up.sql"
  git -C "$dir" add -A
  git -C "$dir" -c user.name=test -c user.email=test@example.invalid \
    commit -q -m init
  printf '%s\n' "$dir"
}

new_parent_dir() {
  local dir
  dir="$(mktemp -d)"
  cleanup_dirs+=("$dir")
  printf '%s\n' "$dir"
}

test_gc_drops_zombie_db() {
  local parent orphan="${FIX}0000000000a1" role unused similar remaining
  role="skadia_stream_$orphan"
  # A marked role the database does not refer to, and the role of a database
  # whose name only starts the same.
  unused="skadia_other_$orphan"
  similar="skadia_stream_${orphan}b"
  parent="$(new_parent_dir)"
  make_registered_db "$orphan" "$parent/removed-worktree"

  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  fixture_psql "$orphan" --set=role="$role" --set=unused="$unused" --set=similar="$similar" \
    --set=db="$orphan" >/dev/null <<'SQL' || return 1
DROP ROLE IF EXISTS :"similar";
BEGIN;
CREATE ROLE :"role" NOLOGIN;
SELECT format('COMMENT ON ROLE %I IS %L', :'role', 'Skadia database role for ' || :'db') \gexec
GRANT SELECT ON _test_meta TO :"role";
CREATE ROLE :"unused" NOLOGIN;
SELECT format('COMMENT ON ROLE %I IS %L', :'unused', 'Skadia database role for ' || :'db') \gexec
CREATE ROLE :"similar" NOLOGIN;
SELECT format('COMMENT ON ROLE %I IS %L', :'similar', 'Skadia database role for ' || :'db' || 'b') \gexec
COMMIT;
SQL

  "$TEST_DB_SH" gc 2>/dev/null || return 1

  assert_db_dropped "$orphan" "gc drops a DB whose worktree path is gone" || return 1
  remaining="$(psql_admin --set=role="$role" --set=unused="$unused" --set=similar="$similar" <<'SQL'
SELECT string_agg(rolname, ' ' ORDER BY rolname) FROM pg_roles WHERE rolname IN (:'role', :'unused', :'similar');
SQL
)" || return 1
  psql_admin --set=similar="$similar" >/dev/null <<'SQL' || return 1
DROP ROLE IF EXISTS :"similar";
SQL
  assert_eq "$remaining" "$similar" "gc drops every role marked for the removed DB and keeps the role of another DB"
}

test_gc_keeps_dbs_it_must_not_drop() {
  local repo plain parent
  repo="$(make_git_repo)"
  plain="$(new_parent_dir)"
  parent="$(new_parent_dir)"
  make_registered_db "${FIX}0000000000a2" "$repo"
  make_registered_db "${FIX}0000000000a3" "$plain"
  make_registered_db "${FIX}0000000000a4" "$parent/missing-parent/worktree"
  make_registered_db "${FIX}0000000000a8" "relative/worktree"
  make_registered_db "${FIX}0000000000b2" "$parent/removed-worktree" 60
  make_registered_db "${FIX}0000000000b3" -
  make_registered_db "${FIX}zombie000000" "$parent/removed-worktree"

  "$TEST_DB_SH" gc 2>/dev/null

  assert_db_kept "${FIX}0000000000a2" "gc keeps a DB whose worktree exists"
  assert_db_kept "${FIX}0000000000a3" "gc keeps a DB whose path exists but is not a worktree"
  assert_db_kept "${FIX}0000000000a4" "gc keeps a DB whose path cannot be checked"
  assert_db_kept "${FIX}0000000000a8" "gc keeps a DB with a relative worktree path"
  assert_db_kept "${FIX}0000000000b2" "gc keeps an orphan used within the last hour"
  assert_db_kept "${FIX}0000000000b3" "gc keeps a DB that was never registered"
  assert_db_kept "${FIX}zombie000000" "gc keeps DBs outside the <prefix><12 hex> pattern"
}

test_gc_keeps_current_worktree_db() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local repo parent db
  repo="$(make_git_repo)"
  parent="$(new_parent_dir)"
  db="${FIX}$(worktree_slug_for_path "$repo")"
  make_registered_db "$db" "$parent/removed-worktree"

  (cd "$repo" && "$TEST_DB_SH" gc 2>/dev/null)
  assert_db_kept "$db" "gc never drops the DB of the worktree it runs in"

  (cd "$parent" && "$TEST_DB_SH" gc 2>/dev/null)
  assert_db_dropped "$db" "the same DB is dropped by a gc started elsewhere"
}

test_gc_keeps_busy_db() {
  local parent busy="${FIX}0000000000a5" holder
  parent="$(new_parent_dir)"
  make_registered_db "$busy" "$parent/removed-worktree"
  fixture_psql "$busy" -c "SELECT pg_sleep(30)" >/dev/null 2>&1 &
  holder=$!
  local _
  for _ in $(seq 1 50); do
    [ "$(source "$SCRIPT_DIR/lib.sh"; psql_admin --set=db="$busy" <<'SQL'
SELECT count(*) FROM pg_stat_activity WHERE datname = :'db' AND backend_type = 'client backend';
SQL
)" = "1" ] && break
    sleep 0.1
  done

  local rc=0
  "$TEST_DB_SH" gc 2>/dev/null || rc=$?

  local holder_alive=0
  kill -0 "$holder" 2>/dev/null && holder_alive=1
  kill "$holder" 2>/dev/null || true
  wait "$holder" 2>/dev/null || true

  assert_eq "$rc" "0" "gc succeeds when an orphan is in use"
  assert_eq "$holder_alive" "1" "gc does not terminate the client session"
  assert_db_kept "$busy" "gc keeps an orphaned DB with a client session"
}

test_gc_keeps_locked_worktree_db() {
  local repo wt locked="${FIX}0000000000a6"
  repo="$(make_git_repo)"
  wt="$repo-locked-wt"
  cleanup_dirs+=("$wt")
  git -C "$repo" worktree add -q --detach "$wt"
  git -C "$repo" worktree lock "$wt"
  make_registered_db "$locked" "$wt"
  rm -rf "$wt"

  (cd "$repo" && "$TEST_DB_SH" gc 2>/dev/null)

  assert_db_kept "$locked" "gc keeps the DB of a locked worktree whose path is unavailable"
}

test_gc_follows_moved_worktree() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local repo wt moved slug moved_slug moved_db fp
  repo="$(make_git_repo)"
  wt="$repo-wt"
  moved="$repo-moved"
  cleanup_dirs+=("$wt" "$moved")
  git -C "$repo" worktree add -q --detach "$wt"
  slug="$(worktree_slug_for_path "$wt")"
  fp="$(migrations_fingerprint_for_root "$wt")"
  moved_db="${FIX}${slug}"
  make_registered_db "$moved_db" "$wt" 0 "$fp"

  git -C "$repo" worktree move "$wt" "$moved"
  moved_slug="$(worktree_slug_for_path "$moved")"
  if [ "$moved_slug" != "$slug" ]; then
    echo "  PASS: worktree move changed the filesystem identity; nothing to check"
    return 0
  fi

  (cd "$repo" && "$TEST_DB_SH" gc 2>/dev/null)
  assert_db_kept "$moved_db" "gc keeps a recently used DB whose recorded path moved away"

  (cd "$moved" && "$TEST_DB_SH" ensure >/dev/null 2>&1)
  local path
  path="$(fixture_psql "$moved_db" -c "SELECT worktree_path FROM _test_meta WHERE id = 1")"
  assert_eq "$path" "$moved" "ensure records the new path of a moved worktree"
  path="$(source "$SCRIPT_DIR/lib.sh"; gc_registration "$moved_db" | cut -f1)"
  assert_eq "$path" "$moved" "ensure records the new path in the database comment"

  register_test_db "$moved_db" "$moved" fixture 7200
  (cd "$repo" && "$TEST_DB_SH" gc 2>/dev/null)
  assert_db_kept "$moved_db" "gc keeps the DB of a moved worktree after ensure ran there"
}

test_gc_uses_database_comment_registration() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local parent repo
  parent="$(new_parent_dir)"
  repo="$(make_git_repo)"

  make_registered_db "${FIX}0000000000d1" -
  register_test_db "${FIX}0000000000d1" "$parent/removed-worktree" fixture 7200
  make_registered_db "${FIX}0000000000d2" -
  register_test_db "${FIX}0000000000d2" "$parent/removed-worktree" fixture 60
  # The comment wins over a stale _test_meta row.
  make_registered_db "${FIX}0000000000d3" "$parent/removed-worktree"
  register_test_db "${FIX}0000000000d3" "$repo" fixture 7200

  (cd "$parent" && "$TEST_DB_SH" gc 2>/dev/null)

  assert_db_dropped "${FIX}0000000000d1" "gc drops an orphan registered only by its comment"
  assert_db_kept "${FIX}0000000000d2" "gc keeps a recently used comment-registered orphan"
  assert_db_kept "${FIX}0000000000d3" "gc prefers the comment over _test_meta"
}

test_gc_drops_db_whose_first_migration_failed() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local repo db rc=0
  repo="$(make_git_repo)"
  db="${FIX}$(worktree_slug_for_path "$repo")"
  cleanup_dbs+=("$db")
  # The fixture repository has no Go module, so the migration step fails.
  (cd "$repo" && "$TEST_DB_SH" ensure >/dev/null 2>&1) || rc=$?
  if [ "$rc" -eq 0 ]; then
    echo "  FAIL: ensure unexpectedly succeeded in the fixture repository"
    return 1
  fi
  assert_db_kept "$db" "a failed first migration leaves the database behind"
  register_test_db "$db" "$repo" fixture 7200
  rm -rf "$repo"

  "$TEST_DB_SH" gc 2>/dev/null
  assert_db_dropped "$db" "gc drops the database of a removed worktree whose migration failed"
}

test_gc_keeps_dbs_at_existing_worktree() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local repo parent own
  repo="$(make_git_repo)"
  parent="$(new_parent_dir)"
  own="${FIX}$(worktree_slug_for_path "$repo")"
  make_registered_db "${FIX}0000000000b1" "$repo" $((8 * 86400))
  make_registered_db "${FIX}0000000000b4" "$repo" 86400
  make_registered_db "$own" "$repo" $((8 * 86400))

  (cd "$parent" && "$TEST_DB_SH" gc 2>/dev/null)

  assert_db_kept "${FIX}0000000000b1" "gc keeps an old DB while its path holds a worktree"
  assert_db_kept "${FIX}0000000000b4" "gc keeps a recently used DB whose path holds another worktree"
  assert_db_kept "$own" "gc keeps a week-old DB of the worktree at its path"
}

# Instance databases remain registered while their worktree exists, even
# when the last use is old. Removing the worktree makes them GC candidates.
test_instance_databases_are_listed_and_cleaned_up() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local repo parent used unused
  repo="$(make_git_repo)"
  parent="$(new_parent_dir)"
  used="$(cd "$repo" && SKADIA_TEST_DB_INSTANCE=used worktree_db_name)"
  unused="$(cd "$repo" && SKADIA_TEST_DB_INSTANCE=unused worktree_db_name)"
  make_registered_db "$used" "$repo" $((8 * 86400)) "$(migrations_fingerprint_for_root "$repo")"
  make_registered_db "$unused" "$repo" $((8 * 86400))
  (cd "$repo" && SKADIA_TEST_DB_INSTANCE=used "$TEST_DB_SH" ensure >/dev/null 2>&1)

  assert_eq "$("$TEST_DB_SH" inspect | grep "^$used" | cut -f3 | grep -o '\[.*')" "[used]" \
    "inspect shows the name of the instance"
  (cd "$parent" && "$TEST_DB_SH" gc 2>/dev/null)
  assert_db_kept "$used" "gc keeps the DB of an instance after a new run"
  assert_db_kept "$unused" "gc keeps an old instance DB while its worktree exists"

  rm -rf "$repo"
  (cd "$parent" && "$TEST_DB_SH" gc 2>/dev/null)
  assert_db_dropped "$unused" "gc drops the old instance DB after its worktree is removed"
}

# Keep a running instance through a worktree move even if its old
# registration has not been refreshed and there are no database connections.
test_gc_keeps_active_instance_without_db_connection() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local fixture_old fixture_moved fixture_dir fixture_db fixture_lock
  local fixture_bad_path fixture_record=
  fixture_dir="$(mktemp -d)" || return 1
  cleanup_dirs+=("$fixture_dir")
  fixture_old="$fixture_dir/worktree"
  fixture_moved="$fixture_dir/moved"
  git init -q "$fixture_old" || return 1
  fixture_db="$(cd "$fixture_old" && SKADIA_TEST_DB_INSTANCE=compiling worktree_db_name)" || return 1
  fixture_lock="$(worktree_db_lock_file "${fixture_db#"$FIX"}")" || return 1
  cleanup_paths+=("$fixture_lock")

  # shellcheck disable=SC2329 # The stubs and callback are invoked indirectly.
  (
    # Stub every database boundary; the only client count is zero.
    psql_admin() {
      case "${1:-}" in
        --set=re=*) printf '%s\n' "$fixture_db" ;;
        --set=db=*) echo 0 ;;
        -c) return 0 ;;
        *) return 1 ;;
      esac
    }
    gc_registration() {
      if [ -n "$fixture_record" ]; then
        printf '%s' "$fixture_record"
        return
      fi
      local reads last_used=1.500000
      reads="$(cat "$fixture_dir/reads")" || return 1
      printf '%s\n' "$((reads + 1))" > "$fixture_dir/reads" || return 1
      if [ "$fixture_refresh" = yes ] && [ "$reads" -gt 0 ]; then
        last_used=2.500000
      fi
      printf '%s\t%s\t%s\n' "$fixture_old" "$last_used" "$((8 * 86400 + reads))"
    }
    drop_test_database() { printf '%s\n' "$1" >> "$fixture_dir/dropped"; }
    collect_fixture() {
      echo 0 > "$fixture_dir/reads" || return 1
      (cd "$fixture_dir" && cmd_gc "")
    }

    fixture_refresh=no
    : > "$fixture_dir/dropped" || exit 1
    (cd "$fixture_old" && SKADIA_TEST_DB_INSTANCE=compiling cmd_with_worktree_db_lock collect_fixture) || exit 1
    assert_eq "$(cat "$fixture_dir/dropped")" "" \
      "gc keeps an active instance at an existing worktree" || exit 1

    mv -- "$fixture_old" "$fixture_moved" || exit 1
    assert_eq "$(cd "$fixture_moved" && SKADIA_TEST_DB_INSTANCE=compiling worktree_db_name)" "$fixture_db" \
      "moving a worktree within its filesystem preserves the instance name" || exit 1
    (cd "$fixture_moved" && SKADIA_TEST_DB_INSTANCE=compiling cmd_with_worktree_db_lock collect_fixture) || exit 1
    assert_eq "$(cat "$fixture_dir/dropped")" "" \
      "gc keeps a moved active instance with no DB connection" || exit 1

    # The characters are legal in worktree names, but not unambiguous in
    # the tab-separated registration. In both cases the prefix alone is gone.
    for fixture_bad_path in "$fixture_old"$'\tworktree' "$fixture_old"$'\nworktree'; do
      mv -- "$fixture_moved" "$fixture_bad_path" || exit 1
      fixture_record="$fixture_bad_path"$'\t1\t691200\n'
      collect_fixture || exit 1
      assert_eq "$(cat "$fixture_dir/dropped")" "" \
        "gc rejects a registration with a tab or newline in the worktree path" || exit 1
      mv -- "$fixture_bad_path" "$fixture_moved" || exit 1
    done

    for fixture_record in \
      "$fixture_old"$'\tinvalid\t691200\n' \
      "$fixture_old"$'\t1\tinvalid\n' \
      "$fixture_old"$'\t1\t691200\n/another-worktree\t2\t691200\n' \
      "$fixture_old"$'\t1\t691200\n\n'; do
      collect_fixture || exit 1
      assert_eq "$(cat "$fixture_dir/dropped")" "" \
        "gc rejects malformed and multiline registration records" || exit 1
    done
    fixture_record=
    rm -rf -- "$fixture_moved" || exit 1
    fixture_refresh=yes
    collect_fixture || exit 1
    assert_eq "$(cat "$fixture_dir/dropped")" "" \
      "gc keeps an unlocked orphan when the registration changes before recheck" || exit 1
    fixture_refresh=no
    collect_fixture || exit 1
    assert_eq "$(cat "$fixture_dir/dropped")" "$fixture_db" \
      "gc collects an unlocked orphan whose registration is unchanged"
  )
}

test_gc_drops_db_with_timescaledb_scheduler() {
  local parent sched_db="${FIX}0000000000c1" has_ext n=0 _
  parent="$(new_parent_dir)"
  make_registered_db "$sched_db" "$parent/removed-worktree"
  has_ext="$(fixture_psql "$sched_db" -c "SELECT count(*) FROM pg_extension WHERE extname = 'timescaledb'")"
  if [ "$has_ext" != "1" ]; then
    echo "  PASS: no timescaledb extension in new databases; nothing to check"
    return 0
  fi
  fixture_psql "$sched_db" -c "SELECT _timescaledb_functions.start_background_workers()" >/dev/null
  for _ in $(seq 1 100); do
    n="$(source "$SCRIPT_DIR/lib.sh"; psql_admin --set=db="$sched_db" <<'SQL'
SELECT count(*) FROM pg_stat_activity
WHERE datname = :'db' AND backend_type = 'TimescaleDB Background Worker Scheduler';
SQL
)"
    [ "$n" = "0" ] || break
    sleep 0.2
  done
  if [ "$n" = "0" ]; then
    local workers max
    workers="$(source "$SCRIPT_DIR/lib.sh"; psql_admin -c "SELECT count(*) FROM pg_stat_activity WHERE backend_type LIKE 'TimescaleDB%'")"
    max="$(source "$SCRIPT_DIR/lib.sh"; psql_admin -c "SHOW timescaledb.max_background_workers")"
    if [ "$workers" -ge "$max" ]; then
      echo "  PASS: all $max TimescaleDB background workers are busy; nothing to check"
      return 0
    fi
  fi
  assert_eq "$n" "1" "a TimescaleDB scheduler runs for the fixture DB"

  "$TEST_DB_SH" gc 2>/dev/null
  assert_db_dropped "$sched_db" "gc drops an orphan whose TimescaleDB scheduler is running"
}

test_gc_races_with_connecting_client() {
  local parent db="${FIX}0000000000c2" loop rc=0
  parent="$(new_parent_dir)"
  make_registered_db "$db" "$parent/removed-worktree"
  (
    end=$((SECONDS + 8))
    while [ "$SECONDS" -lt "$end" ]; do
      fixture_psql "$db" -c "SELECT pg_sleep(0.05)" >/dev/null 2>&1 || true
    done
  ) &
  loop=$!
  sleep 0.3

  "$TEST_DB_SH" gc 2>/dev/null || rc=$?
  wait "$loop" 2>/dev/null || true

  assert_eq "$rc" "0" "gc exits 0 while a client keeps connecting"
  if db_exists "$db"; then
    echo "  PASS: gc kept the DB that was in use (no error)"
  else
    echo "  PASS: gc dropped the DB between client sessions (no error)"
  fi
}

test_ensure_and_run_auto_gc() {
  local parent orphan="${FIX}0000000000a7" out
  parent="$(new_parent_dir)"

  make_registered_db "$orphan" "$parent/removed-worktree"
  SKADIA_TEST_DB_AUTO_GC=0 "$TEST_DB_SH" ensure >/dev/null 2>&1
  assert_db_kept "$orphan" "ensure does not gc when SKADIA_TEST_DB_AUTO_GC=0"

  rm -f "$GC_STATE_DIR"/skadia-test-db-gc-*.stamp
  env -u SKADIA_TEST_DB_AUTO_GC CI=true "$TEST_DB_SH" ensure >/dev/null 2>&1
  assert_db_kept "$orphan" "ensure does not gc in CI by default"

  SKADIA_TEST_DB_AUTO_GC=1 SKADIA_TEST_DB_AUTO_GC_INTERVAL=0 \
    "$TEST_DB_SH" ensure >/dev/null 2>&1
  assert_db_dropped "$orphan" "ensure drops orphaned DBs automatically"

  make_registered_db "$orphan" "$parent/removed-worktree"
  touch "$GC_STATE_DIR/skadia-test-db-gc-$(id -u).stamp"
  SKADIA_TEST_DB_AUTO_GC=1 SKADIA_TEST_DB_AUTO_GC_INTERVAL=3600 \
    "$TEST_DB_SH" ensure >/dev/null 2>&1
  assert_db_kept "$orphan" "automatic gc is rate-limited"

  out="$(SKADIA_TEST_DB_AUTO_GC=1 SKADIA_TEST_DB_AUTO_GC_INTERVAL=0 \
    "$TEST_DB_SH" run -- echo payload 2>/dev/null)"
  assert_eq "$out" "payload" "run keeps stdout free of gc output"
  assert_db_dropped "$orphan" "run drops orphaned DBs automatically"
}

test_auto_gc_skips_while_another_gc_runs() {
  local parent orphan="${FIX}0000000000a9" lock holder
  parent="$(new_parent_dir)"
  make_registered_db "$orphan" "$parent/removed-worktree"
  lock="$GC_STATE_DIR/skadia-test-db-gc-$(id -u).lock"
  flock -x "$lock" sleep 20 &
  holder=$!
  sleep 0.5

  local start end
  start=$(date +%s)
  SKADIA_TEST_DB_AUTO_GC=1 SKADIA_TEST_DB_AUTO_GC_INTERVAL=0 \
    "$TEST_DB_SH" ensure >/dev/null 2>&1
  end=$(date +%s)
  kill "$holder" 2>/dev/null || true
  wait "$holder" 2>/dev/null || true

  assert_db_kept "$orphan" "automatic gc skips while another gc holds the lock"
  if [ $((end - start)) -ge 15 ]; then
    echo "  FAIL: ensure waited for the gc lock"
    return 1
  fi
  echo "  PASS: ensure does not wait for the gc lock"
}

test_auto_gc_failure_does_not_break_ensure_or_run() {
  local shim rc out
  shim="$(new_parent_dir)"
  # A failing `timeout` stands in for any gc failure or timeout.
  printf '#!/bin/sh\necho "simulated gc failure" >&2\nexit 124\n' > "$shim/timeout"
  chmod +x "$shim/timeout"

  rc=0
  PATH="$shim:$PATH" SKADIA_TEST_DB_AUTO_GC=1 SKADIA_TEST_DB_AUTO_GC_INTERVAL=0 \
    "$TEST_DB_SH" ensure >/dev/null 2>&1 || rc=$?
  assert_eq "$rc" "0" "ensure succeeds when the automatic gc fails"

  rc=0
  out="$(PATH="$shim:$PATH" SKADIA_TEST_DB_AUTO_GC=1 SKADIA_TEST_DB_AUTO_GC_INTERVAL=0 \
    "$TEST_DB_SH" run -- sh -c 'echo payload; exit 7' 2>/dev/null)" || rc=$?
  assert_eq "$rc" "7" "run passes the exit code through when the automatic gc fails"
  assert_eq "$out" "payload" "run output is unaffected when the automatic gc fails"

  rc=0
  SKADIA_TEST_DB_STATE_DIR="$shim/not-a-directory" SKADIA_TEST_DB_AUTO_GC=1 \
    SKADIA_TEST_DB_AUTO_GC_INTERVAL=0 "$TEST_DB_SH" ensure >/dev/null 2>&1 || rc=$?
  assert_eq "$rc" "0" "ensure succeeds when the gc state directory is unusable"
}

test_gc_outside_git_repository() {
  local dir rc=0
  dir="$(new_parent_dir)"
  (cd "$dir" && "$TEST_DB_SH" gc 2>/dev/null) || rc=$?
  assert_eq "$rc" "0" "gc runs outside a Git repository"
}

test_gc_drops_expired_readonly_roles() {
  # shellcheck source=lib.sh
  source "$SCRIPT_DIR/lib.sh"
  local expired_role="skadia_test_ro_000000000001"
  local active_role="skadia_test_ro_000000000002"
  psql_admin --set=expired="$expired_role" --set=active="$active_role" <<'SQL' >/dev/null
DROP ROLE IF EXISTS :"expired";
DROP ROLE IF EXISTS :"active";
CREATE ROLE :"expired" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT VALID UNTIL '2000-01-01 00:00:00+00';
CREATE ROLE :"active" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT VALID UNTIL '2099-01-01 00:00:00+00';
SQL

  "$TEST_DB_SH" gc >/dev/null

  local expired_exists active_exists
  expired_exists="$(psql_admin --set=r="$expired_role" <<'SQL' 2>/dev/null || true
SELECT 1 FROM pg_roles WHERE rolname = :'r';
SQL
)"
  active_exists="$(psql_admin --set=r="$active_role" <<'SQL' 2>/dev/null || true
SELECT 1 FROM pg_roles WHERE rolname = :'r';
SQL
)"
  psql_admin --set=expired="$expired_role" --set=active="$active_role" <<'SQL' >/dev/null
DROP ROLE IF EXISTS :"expired";
DROP ROLE IF EXISTS :"active";
SQL

  if [ -n "$expired_exists" ]; then
    echo "  FAIL: gc did not drop expired readonly role"
    return 1
  fi
  if [ "$active_exists" != "1" ]; then
    echo "  FAIL: gc dropped non-expired readonly role"
    return 1
  fi
  echo "  PASS: gc drops expired readonly roles and preserves active ones"
}

# The tests of `server` replace the container runtime with a stub that logs
# its arguments and keeps the state of one container and one volume in
# files of $STUB_DIR:
#   container   state of the container (running, exited, ...); no file, no
#               container
#   label       "1" for a container that test_db.sh created
#   port, image what the container was started with
#   volume      exists with the volume; holds its label
#   fail_CMD    makes CMD fail (ps, inspect, rm, volume_ls, ...)
#   run_state   state that "run" leaves (default running)
#   run_sleep   seconds that "run" takes
#   fd8         commands that inherited descriptor 8, the lock of the server
# The stub reads its input to the end, as a wrapper around the container
# command may do.
# The port of the suite's own database server stands in for a test server
# that answers, port 19 for one that does not.
STUB_NAME=skadia-test-db-server
STUB_VOLUME=skadia-test-db-server-data

server_test_setup() {
  STUB_DIR="$(mktemp -d)"
  cleanup_dirs+=("$STUB_DIR")
  cat > "$STUB_DIR/runtime" <<'STUB'
#!/usr/bin/env bash
d="$STUB_DIR"
printf '%s\n' "$*" >> "$d/calls"
if [ -e /proc/self/fd/8 ]; then echo "$1" >> "$d/fd8"; fi
cat > /dev/null
cmd="$1"; shift
if [ "$cmd" = volume ]; then cmd="volume_$1"; shift; fi
if [ -e "$d/fail_$cmd" ]; then echo "stub: $cmd fails" >&2; exit 125; fi
case "$cmd" in
  ps) if [ -f "$d/container" ]; then echo skadia-test-db-server; fi ;;
  inspect)
    case "$*" in
      *HostPort*) cat "$d/port" ;;
      *) printf '%s|%s|%s\n' "$(cat "$d/container")" "$(cat "$d/label" 2>/dev/null)" "$(cat "$d/image" 2>/dev/null)" ;;
    esac ;;
  logs) echo "stub log line" ;;
  rm)
    if [ "$1" != --force ] && [ "$(cat "$d/container" 2>/dev/null)" = running ]; then
      echo "stub: the container is running" >&2
      exit 2
    fi
    rm -f "$d/container" "$d/label" "$d/port" "$d/image" ;;
  volume_ls) if [ -f "$d/volume" ]; then echo skadia-test-db-server-data; fi ;;
  volume_inspect) cat "$d/volume" ;;
  volume_rm) rm -f "$d/volume" ;;
  volume_create) echo 1 > "$d/volume" ;;
  run)
    if [ -f "$d/run_sleep" ]; then sleep "$(cat "$d/run_sleep")"; fi
    previous=''
    while [ $# -gt 0 ]; do
      case "$1" in
        --publish) port="${2#*:}"; echo "${port%%:*}" > "$d/port" ;;
        --label) echo 1 > "$d/label" ;;
        postgres) if [ ! -f "$d/image" ]; then echo "$previous" > "$d/image"; fi ;;
      esac
      previous="$1"
      shift
    done
    if [ -f "$d/run_state" ]; then cat "$d/run_state" > "$d/container"; else echo running > "$d/container"; fi ;;
esac
exit 0
STUB
  chmod +x "$STUB_DIR/runtime"
  : > "$STUB_DIR/calls"
  export STUB_DIR
  SERVER_RECORD="$GC_STATE_DIR/skadia-test-db-server-$(id -u).record"
  rm -f "$SERVER_RECORD"
  LIVE_PORT="${SKADIA_TEST_PG_PORT:-5432}"
  # The stand-in must accept the fixed credentials of a test server on the
  # loopback address. The container of a test job and a test server do.
  if ! PGPASSWORD=skadia_dev_password PGCONNECT_TIMEOUT=3 psql -h 127.0.0.1 -p "$LIVE_PORT" \
      -U skadia -d postgres --no-psqlrc -tAc 'SELECT 1' >/dev/null 2>&1; then
    if [ -n "${CI:-}" ]; then
      echo "  FAIL: the database server of this suite does not accept the credentials of a test server"
      TEST_FAILED=1
    else
      echo "  SKIP: the database server of this suite cannot stand in for a test server"
    fi
    return 1
  fi
}

# stub_container puts a container of the given state into the stub.
stub_container() {
  echo "$1" > "$STUB_DIR/container"
  echo "$2" > "$STUB_DIR/label"
  echo "$3" > "$STUB_DIR/port"
  echo "example/image:1" > "$STUB_DIR/image"
}

stub_calls() {
  grep -c -- "$1" "$STUB_DIR/calls" || true
}

# server_sh runs test_db.sh with the stub, with short waits, with a lock of
# its own and without the settings a developer may have exported. STUB_PORT
# names the port for a new server.
server_sh() {
  local -a port=()
  if [ -n "${STUB_PORT:-}" ]; then port=(SKADIA_TEST_PG_SERVER_PORT="$STUB_PORT"); fi
  env -u SKADIA_TEST_PG_HOST -u SKADIA_TEST_PG_PORT -u SKADIA_TEST_PG_SERVER_MEMORY \
    -u SKADIA_TEST_PG_SERVER_WAL_SIZE -u SKADIA_TEST_PG_SERVER_IMAGE -u SKADIA_TEST_PG_SERVER_PORT \
    SKADIA_TEST_PG_RUNTIME="${STUB_RUNTIME:-$STUB_DIR/runtime}" \
    SKADIA_TEST_PG_SERVER_LOCK_DIR="$STUB_DIR" \
    SKADIA_TEST_PG_SERVER_WAIT_SECONDS="${STUB_WAIT:-1}" \
    SKADIA_TEST_PG_SERVER_PATIENCE_SECONDS="${STUB_PATIENCE:-1}" \
    SKADIA_TEST_PG_SERVER_LOCK_SECONDS="${STUB_LOCK:-60}" "${port[@]}" "$TEST_DB_SH" "$@"
}

# recorded_sh runs test_db.sh as a worktree that knows the server from its
# record only.
recorded_sh() {
  env -u SKADIA_TEST_PG_HOST -u SKADIA_TEST_PG_PORT -u SKADIA_TEST_PG_RUNTIME \
    -u SKADIA_TEST_PG_SERVER_PORT SKADIA_TEST_PG_SERVER_LOCK_DIR="$STUB_DIR" \
    SKADIA_TEST_PG_SERVER_WAIT_SECONDS=1 SKADIA_TEST_PG_SERVER_PATIENCE_SECONDS=1 "$TEST_DB_SH" "$@"
}

test_server_record_selects_the_server() {
  server_test_setup || return 0
  local url
  printf 'port=15999\nruntime=%s\n' "$STUB_DIR/runtime" > "$SERVER_RECORD"
  url="$(env -u SKADIA_TEST_PG_HOST -u SKADIA_TEST_PG_PORT SKADIA_TEST_PG_USER=someone \
    SKADIA_TEST_PG_PASSWORD=elsewhere "$TEST_DB_SH" emit-url)"
  case "$url" in
    *'//skadia:skadia_dev_password@127.0.0.1:15999/'*) echo "  PASS: the record sets host, port and the credentials of the test server" ;;
    *) echo "  FAIL: record ignored: $url"; return 1 ;;
  esac
  url="$(env -u SKADIA_TEST_PG_HOST SKADIA_TEST_PG_PORT=15001 SKADIA_TEST_PG_USER=someone \
    SKADIA_TEST_PG_PASSWORD=elsewhere "$TEST_DB_SH" emit-url)"
  case "$url" in
    *'//someone:elsewhere@localhost:15001/'*) echo "  PASS: an explicit port bypasses the record and keeps the caller's credentials" ;;
    *) echo "  FAIL: explicit port lost: $url"; return 1 ;;
  esac
  url="$(env -u SKADIA_TEST_PG_PORT SKADIA_TEST_PG_HOST=db.example "$TEST_DB_SH" emit-url)"
  case "$url" in
    *'@db.example:5432/'*) echo "  PASS: an explicit host bypasses the record" ;;
    *) echo "  FAIL: explicit host lost: $url"; return 1 ;;
  esac
  printf 'port=not-a-port\n' > "$SERVER_RECORD"
  url="$(env -u SKADIA_TEST_PG_HOST -u SKADIA_TEST_PG_PORT "$TEST_DB_SH" emit-url)"
  case "$url" in
    *'@localhost:5432/'*) echo "  PASS: an invalid record is ignored" ;;
    *) echo "  FAIL: invalid record used: $url"; return 1 ;;
  esac
  rm -f "$SERVER_RECORD"
}

test_server_up_starts_and_records() {
  server_test_setup || return 0
  local err run want key image compose="$SCRIPT_DIR/../../docker-compose.yml"
  err="$(STUB_PORT="$LIVE_PORT" server_sh server up 2>&1 >/dev/null)"
  run="$(grep '^run ' "$STUB_DIR/calls" || true)"
  for want in "--name $STUB_NAME" "--label app.skadia.test-db-server=1" \
      "--publish 127.0.0.1:$LIVE_PORT:5432" "--volume $STUB_VOLUME:/home/postgres/pgdata" \
      "--tmpfs /home/postgres/wal:rw,size=1g,mode=1777" \
      "POSTGRES_INITDB_WALDIR=/home/postgres/wal/pg_wal" "--memory 3g" \
      "POSTGRES_PASSWORD=skadia_dev_password" \
      "fsync=off" "full_page_writes=off" "timescaledb.telemetry_level=off" "vacuum_truncate=off"; do
    case "$run" in
      *"$want"*) ;;
      *) echo "  FAIL: the start lacks '$want': $run"; return 1 ;;
    esac
  done
  # This server lives on and needs maintenance, unlike the one of a test job.
  case "$run" in
    *autovacuum=off*) echo "  FAIL: the start switches autovacuum off: $run"; return 1 ;;
  esac
  echo "  PASS: the container starts with its log in memory and without crash safety"
  # The worker and connection settings are those of the development database.
  for key in timescaledb.max_background_workers max_worker_processes max_parallel_workers max_connections; do
    want="$(sed -n "s/^ *-c $key=\${[A-Z_]*:-\([0-9]*\)}\$/\1/p" "$compose")"
    case "$run " in
      *" -c $key=$want "*) ;;
      *) echo "  FAIL: $key is not '$want' as in docker-compose.yml: $run"; return 1 ;;
    esac
  done
  echo "  PASS: worker and connection settings follow docker-compose.yml"
  image="docker.io/$(awk '$1 == "image:" { print $2; exit }' "$compose")"
  case "$run" in
    *" $image postgres "*) echo "  PASS: the image is the one of the postgres service, with its registry" ;;
    *) echo "  FAIL: image '$image' not used: $run"; return 1 ;;
  esac
  assert_eq "$(cat "$SERVER_RECORD")" "port=$LIVE_PORT"$'\n'"runtime=$STUB_DIR/runtime"$'\n'"image=$image" "up records port, runtime and image"
  assert_eq "$(stub_calls "^volume create --label app.skadia.test-db-server=1 $STUB_VOLUME\$")" "1" "up creates a labelled volume"
  assert_eq "$(stub_calls '^\(rm\|volume rm\) ')" "0" "up removes nothing when nothing was there"
  if [ -e "$STUB_DIR/fd8" ]; then
    echo "  FAIL: the container command inherited the lock: $(sort -u "$STUB_DIR/fd8" | tr '\n' ' ')"
    return 1
  fi
  echo "  PASS: the container command does not inherit the lock"
  case "$err" in
    *"from now on every worktree"*) echo "  PASS: the first start explains what changes" ;;
    *) echo "  FAIL: no note after the first start: $err"; return 1 ;;
  esac

  # A second call finds the server running and changes nothing.
  : > "$STUB_DIR/calls"
  err="$(server_sh server up 2>&1 >/dev/null)"
  assert_eq "$(stub_calls '^\(run\|rm\|volume\) ')" "0" "up leaves a running server alone"
  assert_eq "$(sed -n 's/^port=//p' "$SERVER_RECORD")" "$LIVE_PORT" "the recorded port stays"
  case "$err" in
    *"from now on every worktree"*) echo "  FAIL: the note of the first start is repeated"; return 1 ;;
  esac

  # Another port needs a new server, which up never creates over a running one.
  local rc=0
  STUB_PORT=19 server_sh server up 2>/dev/null || rc=$?
  assert_eq "$rc" "1" "up refuses to move a running server to another port"
  assert_eq "$(stub_calls '^\(run\|rm\|volume\) ')" "0" "and leaves it alone"
  rm -f "$SERVER_RECORD"
}

test_server_up_replaces_only_its_own_stopped_container() {
  server_test_setup || return 0
  stub_container exited 1 "$LIVE_PORT"
  echo 1 > "$STUB_DIR/volume"
  STUB_PORT="$LIVE_PORT" server_sh server up 2>/dev/null
  assert_eq "$(tr '\n' '|' < "$STUB_DIR/calls" | grep -c -- "|rm $STUB_NAME|.*|volume rm $STUB_VOLUME|.*|run ")" "1" "up removes its stopped container and the data, then starts anew"
  assert_eq "$(stub_calls '--force')" "0" "without forcing a removal"

  # A stopped container or a volume of the same name that test_db.sh did
  # not create stays.
  rm -f "$SERVER_RECORD" "$STUB_DIR/volume"
  stub_container exited "" "$LIVE_PORT"
  : > "$STUB_DIR/calls"
  local rc=0
  server_sh server up 2>/dev/null || rc=$?
  assert_eq "$rc" "1" "up fails for a foreign container"
  assert_eq "$(stub_calls '^\(run\|rm\|volume rm\|volume create\) ')" "0" "and touches nothing"
  rm -f "$STUB_DIR/container"
  : > "$STUB_DIR/volume"
  : > "$STUB_DIR/calls"
  rc=0
  server_sh server up 2>/dev/null || rc=$?
  assert_eq "$rc" "1" "up fails for a foreign volume"
  assert_eq "$(stub_calls '^\(run\|rm\|volume rm\|volume create\) ')" "0" "and touches nothing"
  if [ -e "$SERVER_RECORD" ]; then
    echo "  FAIL: a record was written although no server started"
    return 1
  fi
}

test_server_is_not_replaced_while_its_state_is_unclear() {
  server_test_setup || return 0
  local rc fail
  # No answer from the container command is not a stopped container.
  for fail in ps inspect; do
    stub_container running 1 19
    : > "$STUB_DIR/fail_$fail"
    : > "$STUB_DIR/calls"
    rc=0
    server_sh server up 2>/dev/null || rc=$?
    assert_eq "$rc" "1" "up fails when '$fail' fails"
    assert_eq "$(stub_calls '^\(run\|rm\|volume\) ')" "0" "and removes or starts nothing"
    rc=0
    server_sh server down 2>/dev/null || rc=$?
    assert_eq "$rc" "1" "down fails when '$fail' fails"
    assert_eq "$(stub_calls '^\(run\|rm\|volume\) ')" "0" "and removes nothing"
    rm -f "$STUB_DIR/fail_$fail"
  done

  # A paused container and one without a state are not stopped either.
  local state
  for state in paused ""; do
    stub_container "$state" 1 19
    : > "$STUB_DIR/calls"
    rc=0
    server_sh server up 2>/dev/null || rc=$?
    assert_eq "$rc" "1" "up fails for a container in the state '$state'"
    assert_eq "$(stub_calls '^\(run\|rm\|volume\) ')" "0" "and removes or starts nothing"
  done
  rm -f "$STUB_DIR/container"

  # Nor is an unclear answer about the volume an absent volume.
  echo 1 > "$STUB_DIR/volume"
  for fail in volume_ls volume_inspect; do
    : > "$STUB_DIR/fail_$fail"
    : > "$STUB_DIR/calls"
    rc=0
    server_sh server up 2>/dev/null || rc=$?
    assert_eq "$rc" "1" "up fails when '${fail/_/ }' fails"
    assert_eq "$(stub_calls '^\(run\|rm\|volume rm\|volume create\) ')" "0" "and removes or starts nothing"
    rm -f "$STUB_DIR/fail_$fail"
  done
  rm -f "$STUB_DIR/volume"

  # A caller that does not get the lock gives up with a report.
  local err
  ( flock -x 9; sleep 3 ) 9>>"$STUB_DIR/skadia-test-db-server-$(id -u).lock" &
  sleep 0.3
  : > "$STUB_DIR/calls"
  rc=0
  err="$(STUB_LOCK=1 server_sh server up 2>&1 >/dev/null)" || rc=$?
  wait
  assert_eq "$rc" "1" "up fails when another caller keeps the lock"
  assert_eq "$(cat "$STUB_DIR/calls")" "" "without a call of the container command"
  case "$err" in
    *"has held the lock"*) echo "  PASS: and says who is in the way" ;;
    *) echo "  FAIL: no report about the lock: $err"; return 1 ;;
  esac

  # The same for the automatic start of ensure.
  printf 'port=19\nruntime=%s\n' "$STUB_DIR/runtime" > "$SERVER_RECORD"
  : > "$STUB_DIR/fail_ps"
  : > "$STUB_DIR/calls"
  rc=0
  recorded_sh ensure >/dev/null 2>&1 || rc=$?
  assert_eq "$rc" "1" "ensure fails when the state of the server is unclear"
  assert_eq "$(stub_calls '^\(run\|rm\|volume\) ')" "0" "and removes or starts nothing"
  rm -f "$SERVER_RECORD"
}

test_server_up_waits_for_a_running_container() {
  server_test_setup || return 0
  stub_container running 1 19
  local rc=0 started="$SECONDS" err
  err="$(STUB_PATIENCE=2 server_sh server up 2>&1 >/dev/null)" || rc=$?
  assert_eq "$rc" "1" "up fails for a running container that does not answer"
  if [ $((SECONDS - started)) -lt 2 ]; then
    echo "  FAIL: up did not wait for the container"
    return 1
  fi
  echo "  PASS: up waits for the container first"
  assert_eq "$(stub_calls '^\(rm\|volume\|run\) ')" "0" "a running container is neither removed nor replaced"
  case "$err" in
    *"stub log line"*) echo "  PASS: the report shows the container log" ;;
    *) echo "  FAIL: no container log in the report: $err"; return 1 ;;
  esac
  if [ -e "$SERVER_RECORD" ]; then
    echo "  FAIL: a record was written for a server that does not answer"
    return 1
  fi

  # A running container that answers is adopted, also by a checkout that
  # has no record of it yet.
  echo "$LIVE_PORT" > "$STUB_DIR/port"
  server_sh server up 2>/dev/null
  assert_eq "$(cat "$SERVER_RECORD")" "port=$LIVE_PORT"$'\n'"runtime=$STUB_DIR/runtime"$'\n'"image=example/image:1" "a running container that answers is recorded"
  assert_eq "$(stub_calls '^run ')" "0" "and not started again"
  rm -f "$SERVER_RECORD"
}

test_server_up_notices_a_container_that_stops() {
  server_test_setup || return 0
  echo exited > "$STUB_DIR/run_state"
  local rc=0 started="$SECONDS" err
  err="$(STUB_WAIT=60 STUB_PORT=19 server_sh server up 2>&1 >/dev/null)" || rc=$?
  assert_eq "$rc" "1" "up fails when the new container stops"
  if [ $((SECONDS - started)) -ge 30 ]; then
    echo "  FAIL: up waited for a container that had stopped"
    return 1
  fi
  case "$err" in
    *"stopped right after its start"*"stub log line"*) echo "  PASS: up reports the stop with the container log at once" ;;
    *) echo "  FAIL: unexpected report: $err"; return 1 ;;
  esac
  if [ -e "$SERVER_RECORD" ]; then
    echo "  FAIL: a record was written for a server that stopped"
    return 1
  fi
}

test_server_up_runs_once_for_two_callers() {
  server_test_setup || return 0
  echo 1 > "$STUB_DIR/run_sleep"
  local first second rc=0
  STUB_PORT="$LIVE_PORT" server_sh server up 2>/dev/null &
  first=$!
  STUB_PORT="$LIVE_PORT" server_sh server up 2>/dev/null &
  second=$!
  wait "$first" || rc=$?
  wait "$second" || rc=$?
  assert_eq "$rc" "0" "two callers at once both succeed"
  assert_eq "$(stub_calls '^run ')" "1" "and start one server"
  rm -f "$SERVER_RECORD"
}

test_server_runtime_may_have_several_words() {
  server_test_setup || return 0
  local runtime="env STUB_WORD=1 $STUB_DIR/runtime"
  STUB_RUNTIME="$runtime" STUB_PORT="$LIVE_PORT" server_sh server up 2>/dev/null
  assert_eq "$(sed -n 's/^runtime=//p' "$SERVER_RECORD")" "$runtime" "a container command with a wrapper is recorded as given"
  assert_eq "$(stub_calls '^run ')" "1" "and used for the start"
  # Later calls take it from the record.
  : > "$STUB_DIR/calls"
  recorded_sh server down 2>/dev/null
  assert_eq "$(stub_calls "^rm --force $STUB_NAME\$")" "1" "down uses the recorded container command"
}

test_ensure_starts_a_lost_server_again() {
  server_test_setup || return 0
  printf 'port=19\nruntime=%s\n' "$STUB_DIR/runtime" > "$SERVER_RECORD"
  local rc=0 err
  # The stub starts nothing that answers, so the start times out; the call
  # must have been made with the recorded runtime and port.
  err="$(recorded_sh ensure 2>&1 >/dev/null)" || rc=$?
  assert_eq "$rc" "1" "ensure fails when the server cannot be started"
  case "$err" in
    *"does not answer; starting it again"*) echo "  PASS: ensure reports the lost server" ;;
    *) echo "  FAIL: no report of the lost server: $err"; return 1 ;;
  esac
  assert_eq "$(stub_calls '^run .*--publish 127.0.0.1:19:5432 ')" "1" "ensure starts the server on its recorded port"

  # Another worktree started the server again on another port: run follows
  # the new record and goes on with the test database. Its command gets the
  # input of the caller, which the container command must not read.
  echo "$LIVE_PORT" > "$STUB_DIR/port"
  : > "$STUB_DIR/calls"
  local out
  # The output starts with the report about the rebuilt database.
  out="$(recorded_sh run -- cat 2>/dev/null <<<"input of the test command" | tail -n 1)"
  assert_eq "$out" "input of the test command" "the command of run keeps its input when the server is looked up first"
  assert_eq "$(sed -n 's/^port=//p' "$SERVER_RECORD")" "$LIVE_PORT" "run records the port the server runs on now"
  assert_eq "$(stub_calls '^\(run\|rm\|volume\) ')" "0" "and leaves the running server alone"
  local db
  db="$FIX$(source "$SCRIPT_DIR/lib.sh"; worktree_slug)"
  assert_eq "$(PGPASSWORD=skadia_dev_password psql -h 127.0.0.1 -p "$LIVE_PORT" -U skadia -d postgres \
    --no-psqlrc -tAc "SELECT count(*) FROM pg_database WHERE datname = '$db'")" "1" "and creates the test database there"

  # An explicit port never touches the container runtime.
  : > "$STUB_DIR/calls"
  SKADIA_TEST_PG_PORT="$LIVE_PORT" "$TEST_DB_SH" ensure >/dev/null 2>&1
  assert_eq "$(cat "$STUB_DIR/calls")" "" "ensure with an explicit port leaves the server alone"
  rm -f "$SERVER_RECORD"
}

test_server_down_and_status() {
  server_test_setup || return 0
  local out rc
  out="$(server_sh server status)"
  assert_eq "$out" "test server: not set up in this repository ('scripts/test_db.sh server up' starts it, or adopts one that runs)" "status without a server"
  printf 'port=19\nruntime=%s\n' "$STUB_DIR/runtime" > "$SERVER_RECORD"
  out="$(server_sh server status)"
  assert_eq "$out" "test server: recorded on 127.0.0.1:19, not answering (the next ensure or run starts it again)" "status of a lost server"

  # down keeps the record while the container is still there.
  stub_container running 1 19
  echo 1 > "$STUB_DIR/volume"
  : > "$STUB_DIR/fail_rm"
  rc=0
  server_sh server down 2>/dev/null || rc=$?
  assert_eq "$rc" "1" "down fails when the container cannot be removed"
  if [ ! -e "$SERVER_RECORD" ]; then
    echo "  FAIL: down dropped the record of a server that still runs"
    return 1
  fi
  echo "  PASS: the server stays recorded"
  rm -f "$STUB_DIR/fail_rm"

  # A container of the same name that test_db.sh did not create stays.
  echo "" > "$STUB_DIR/label"
  : > "$STUB_DIR/calls"
  rc=0
  server_sh server down 2>/dev/null || rc=$?
  assert_eq "$rc" "1" "down fails for a foreign container"
  assert_eq "$(stub_calls '^\(rm\|volume rm\) ')" "0" "and removes nothing"
  echo 1 > "$STUB_DIR/label"

  : > "$STUB_DIR/calls"
  server_sh server down 2>/dev/null
  assert_eq "$(grep '^\(rm\|volume rm\) ' "$STUB_DIR/calls" | tr '\n' '|')" "rm --force $STUB_NAME|volume rm $STUB_VOLUME|" "down removes container and data"
  if [ -e "$SERVER_RECORD" ]; then
    echo "  FAIL: down left the record"
    return 1
  fi

  # Once the container is gone the record goes too, also when the data
  # cannot be removed: nothing would answer on the recorded port.
  stub_container running 1 19
  : > "$STUB_DIR/volume"
  printf 'port=19\nruntime=%s\n' "$STUB_DIR/runtime" > "$SERVER_RECORD"
  rc=0
  server_sh server down 2>/dev/null || rc=$?
  assert_eq "$rc" "1" "down fails for a foreign volume"
  if [ -e "$SERVER_RECORD" ] || [ -e "$STUB_DIR/container" ]; then
    echo "  FAIL: down left the container or its record"
    return 1
  fi
  echo "  PASS: but removes the container and its record"
  rm -f "$STUB_DIR/volume"

  # Nothing to remove is no error.
  : > "$STUB_DIR/calls"
  server_sh server down 2>/dev/null
  assert_eq "$(stub_calls '^\(rm\|volume rm\) ')" "0" "down without a server removes nothing"
  rc=0
  server_sh server sideways 2>/dev/null || rc=$?
  assert_eq "$rc" "2" "an unknown server command exits 2"
}

run_test test_help_exits_zero
run_test test_emit_url_format
run_test test_emit_url_fails_outside_worktree
run_test test_slug_stable
run_test test_instances_have_their_own_database_and_lock
run_test test_slug_same_for_home_aliases
run_test test_fingerprint_changes_on_content_edit
run_test test_fingerprint_changes_on_filename_only_edit
run_test test_ensure_creates_db_first_call
run_test test_ensure_idempotent_when_fingerprint_unchanged
run_test test_ensure_concurrent_calls_serialize
run_test test_run_sets_both_urls_in_subprocess
run_test test_run_passes_through_exit_code
run_test test_drop_removes_db
run_test test_drop_idempotent
run_test test_inspect_lists_current_db
run_test test_gc_drops_zombie_db
run_test test_gc_keeps_dbs_it_must_not_drop
run_test test_gc_keeps_current_worktree_db
run_test test_gc_keeps_busy_db
run_test test_gc_keeps_locked_worktree_db
run_test test_gc_follows_moved_worktree
run_test test_gc_uses_database_comment_registration
run_test test_gc_drops_db_whose_first_migration_failed
run_test test_gc_keeps_dbs_at_existing_worktree
run_test test_instance_databases_are_listed_and_cleaned_up
run_test test_gc_keeps_active_instance_without_db_connection
run_test test_gc_drops_db_with_timescaledb_scheduler
run_test test_gc_races_with_connecting_client
run_test test_gc_outside_git_repository
run_test test_ensure_and_run_auto_gc
run_test test_auto_gc_skips_while_another_gc_runs
run_test test_auto_gc_failure_does_not_break_ensure_or_run
run_test test_gc_drops_expired_readonly_roles
run_test test_server_record_selects_the_server
run_test test_server_up_starts_and_records
run_test test_server_up_replaces_only_its_own_stopped_container
run_test test_server_is_not_replaced_while_its_state_is_unclear
run_test test_server_up_waits_for_a_running_container
run_test test_server_up_notices_a_container_that_stops
run_test test_server_up_runs_once_for_two_callers
run_test test_server_runtime_may_have_several_words
run_test test_ensure_starts_a_lost_server_again
run_test test_server_down_and_status

echo ""
echo "=== all tests passed ==="

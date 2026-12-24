#!/usr/bin/env bash
# scripts/test_db_internal/server.sh - a PostgreSQL server for test databases.
#
# `test_db.sh server up` starts a container that holds nothing but test
# databases and records its address for every worktree of the repository.
# Its write-ahead log lives in memory and its settings give up crash safety,
# so test runs write less to the disk than on the development database
# server. The price: after a crash or a restart of the host the server cannot
# start again. It is then created anew, and each worktree rebuilds its test
# database on its next run.
#
# The container, its volume and its lock belong to the user, not to one
# checkout: several clones of the repository share one server.

# shellcheck source=../../.github/actions/test-postgres/disposable-server-flags.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../.github/actions/test-postgres/disposable-server-flags.sh"

# The write-ahead log is held in memory and counts towards the memory limit.
: "${SKADIA_TEST_PG_SERVER_MEMORY:=3g}"
: "${SKADIA_TEST_PG_SERVER_WAL_SIZE:=1g}"
TEST_SERVER_DEFAULT_PORT=15432
TEST_SERVER_NAME=skadia-test-db-server
TEST_SERVER_VOLUME=skadia-test-db-server-data
# Marks the container and the volume this script created. It removes nothing
# without this label.
TEST_SERVER_LABEL=app.skadia.test-db-server
TEST_SERVER_HOST=127.0.0.1
# The server listens on the loopback address only and holds disposable data,
# so its credentials are fixed. They are the defaults of test_db.sh and of
# the container of a test job. Credentials for another server, which a shell
# may export, never reach it.
TEST_SERVER_USER=skadia
TEST_SERVER_PASSWORD=skadia_dev_password
TEST_SERVER_ADMIN_DB=postgres
# Seconds to wait for a new server, for a running container that does not
# answer, and for the lock. Overridden by the tests only, as is
# SKADIA_TEST_PG_SERVER_LOCK_DIR, the directory of the lock.
: "${SKADIA_TEST_PG_SERVER_WAIT_SECONDS:=180}"
: "${SKADIA_TEST_PG_SERVER_PATIENCE_SECONDS:=30}"
: "${SKADIA_TEST_PG_SERVER_LOCK_SECONDS:=900}"

# test_db_state_dir holds the gc lock and stamp, which all worktrees of the
# repository share. Default: the repository's common Git directory, which is
# owned by the user.
test_db_state_dir() {
  if [ -n "${SKADIA_TEST_DB_STATE_DIR:-}" ]; then
    printf '%s' "$SKADIA_TEST_DB_STATE_DIR"
    return 0
  fi
  git rev-parse --path-format=absolute --git-common-dir 2>/dev/null \
    || printf '%s' "${TMPDIR:-/tmp}"
}

# test_server_record_file prints the path of the record of the test server.
# The record names a command that this script runs, so it never lies in a
# directory that other users can write to: outside a repository there is
# none, unless SKADIA_TEST_DB_STATE_DIR names a directory.
test_server_record_file() {
  local dir="${SKADIA_TEST_DB_STATE_DIR:-}"
  if [ -z "$dir" ]; then
    dir="$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" || return 1
  fi
  printf '%s/skadia-test-db-server-%s.record' "$dir" "$(id -u)"
}

test_server_valid_port() {
  [[ "$1" =~ ^[1-9][0-9]{1,4}$ ]] && [ "$1" -le 65535 ]
}

# test_server_recorded KEY prints the value of KEY (port, runtime or image)
# from the record, and fails when there is no record of this user or no
# valid value.
test_server_recorded() {
  local file value
  file="$(test_server_record_file)" || return 1
  [ -f "$file" ] && [ -O "$file" ] || return 1
  value="$(sed -n "s/^$1=//p" "$file" | head -n 1)"
  case "$1" in
    port) test_server_valid_port "$value" || return 1 ;;
    *) [ -n "$value" ] || return 1 ;;
  esac
  printf '%s' "$value"
}

test_server_write_record() {
  local file
  file="$(test_server_record_file)" || {
    echo "test_db.sh: no place for the record of the test server; run this inside the repository or set SKADIA_TEST_DB_STATE_DIR" >&2
    return 1
  }
  printf 'port=%s\nruntime=%s\nimage=%s\n' "$1" "$2" "$3" > "$file.tmp" && mv "$file.tmp" "$file"
}

# test_server_select points this run at the recorded test server, unless the
# caller named a host or a port. It runs once, when lib.sh is loaded.
test_server_select() {
  TEST_DB_USES_SERVER=0
  if [ -n "${SKADIA_TEST_PG_HOST:-}" ] || [ -n "${SKADIA_TEST_PG_PORT:-}" ]; then
    return 0
  fi
  local port
  port="$(test_server_recorded port)" || return 0
  # shellcheck disable=SC2034  # read by lib.sh, as the two before
  {
    SKADIA_TEST_PG_HOST="$TEST_SERVER_HOST"
    SKADIA_TEST_PG_PORT="$port"
    SKADIA_TEST_PG_USER="$TEST_SERVER_USER"
    SKADIA_TEST_PG_PASSWORD="$TEST_SERVER_PASSWORD"
    SKADIA_TEST_PG_ADMIN_DB="$TEST_SERVER_ADMIN_DB"
  }
  TEST_DB_USES_SERVER=1
}

# test_server_load_runtime sets TEST_SERVER_RUNTIME to the container command:
# SKADIA_TEST_PG_RUNTIME (may hold a wrapper and its arguments), then the
# command the server was started with, then podman or docker.
test_server_load_runtime() {
  local runtime="${SKADIA_TEST_PG_RUNTIME:-}"
  [ -n "$runtime" ] || runtime="$(test_server_recorded runtime || true)"
  if [ -z "$runtime" ]; then
    if command -v podman >/dev/null 2>&1; then
      runtime=podman
    elif command -v docker >/dev/null 2>&1; then
      runtime=docker
    else
      echo "test_db.sh: neither podman nor docker found; set SKADIA_TEST_PG_RUNTIME" >&2
      return 1
    fi
  fi
  case "$runtime" in
    *$'\n'*) echo "test_db.sh: SKADIA_TEST_PG_RUNTIME must be one line" >&2; return 1 ;;
  esac
  read -r -a TEST_SERVER_RUNTIME <<<"$runtime"
  if [ "${#TEST_SERVER_RUNTIME[@]}" -eq 0 ]; then
    echo "test_db.sh: SKADIA_TEST_PG_RUNTIME names no command" >&2
    return 1
  fi
}

# test_server_rt runs the container command. A container outlives this
# script, so its processes must not inherit the lock (descriptor 8). The
# input of this script belongs to the command of `run`, so the container
# command gets none.
test_server_rt() {
  "${TEST_SERVER_RUNTIME[@]}" "$@" </dev/null 8>&-
}

# test_server_image prints the image of the development database, so the
# test server runs the same PostgreSQL build.
test_server_image() {
  if [ -n "${SKADIA_TEST_PG_SERVER_IMAGE:-}" ]; then
    printf '%s' "$SKADIA_TEST_PG_SERVER_IMAGE"
    return 0
  fi
  local compose image first
  compose="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/docker-compose.yml"
  image="$(awk '
    /^  [A-Za-z0-9_-]+:[[:space:]]*$/ { in_postgres = ($1 == "postgres:") }
    in_postgres && $1 == "image:" { print $2; exit }' "$compose" 2>/dev/null)"
  if [[ ! "$image" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]]; then
    echo "test_db.sh: no plain image name of the postgres service in $compose (found '$image'); set SKADIA_TEST_PG_SERVER_IMAGE" >&2
    return 1
  fi
  # A name without a registry would make a container command ask which
  # registry is meant, and it cannot ask without a terminal.
  first="${image%%/*}"
  if [[ "$image" != */* ]]; then
    image="docker.io/library/$image"
  elif [[ "$first" != *.* && "$first" != *:* && "$first" != localhost ]]; then
    image="docker.io/$image"
  fi
  printf '%s' "$image"
}

test_server_answers() {
  PGPASSWORD="$TEST_SERVER_PASSWORD" PGCONNECT_TIMEOUT="${PGCONNECT_TIMEOUT:-3}" psql \
    -h "$TEST_SERVER_HOST" -p "$1" -U "$TEST_SERVER_USER" \
    -d "$TEST_SERVER_ADMIN_DB" --no-psqlrc -tAc 'SELECT 1' >/dev/null 2>&1
}

# test_server_with_lock runs a command while no other test_db.sh of this user
# starts or stops the server. Test runs do not hold this lock. Its place must
# be the same for every shell of the user, so it does not follow environment
# variables: the runtime directory of the user where there is one, else /tmp.
test_server_with_lock() {
  local lock_dir lock_file
  lock_dir="/run/user/$(id -u)"
  if [ ! -d "$lock_dir" ] || [ ! -O "$lock_dir" ] || [ ! -w "$lock_dir" ]; then
    lock_dir=/tmp
  fi
  lock_file="${SKADIA_TEST_PG_SERVER_LOCK_DIR:-$lock_dir}/skadia-test-db-server-$(id -u).lock"
  (
    if ! flock -w "$SKADIA_TEST_PG_SERVER_LOCK_SECONDS" -x 8; then
      echo "test_db.sh: another test_db.sh has held the lock of the test server ($lock_file) for $SKADIA_TEST_PG_SERVER_LOCK_SECONDS s" >&2
      exit 1
    fi
    "$@"
  ) 8>>"$lock_file"
}

# test_server_inspect sets TEST_SERVER_STATE to missing, stopped or active,
# and for a container that exists TEST_SERVER_OWNED (1 or 0) and
# TEST_SERVER_RUNNING_IMAGE. It fails when the container command gives no
# clear answer: no answer is not a stopped container.
test_server_inspect() {
  local names out status label
  TEST_SERVER_STATE='' TEST_SERVER_OWNED=0 TEST_SERVER_RUNNING_IMAGE=''
  if ! names="$(test_server_rt ps --all --filter "name=^${TEST_SERVER_NAME}\$" --format '{{.Names}}')"; then
    echo "test_db.sh: '${TEST_SERVER_RUNTIME[*]} ps' failed; the state of the test server is unknown" >&2
    return 1
  fi
  if ! grep -qxF "$TEST_SERVER_NAME" <<<"$names"; then
    TEST_SERVER_STATE=missing
    return 0
  fi
  if ! out="$(test_server_rt inspect --type container \
      --format "{{.State.Status}}|{{index .Config.Labels \"$TEST_SERVER_LABEL\"}}|{{.Config.Image}}" \
      "$TEST_SERVER_NAME")"; then
    echo "test_db.sh: '${TEST_SERVER_RUNTIME[*]} inspect' failed; the state of the test server is unknown" >&2
    return 1
  fi
  IFS='|' read -r status label TEST_SERVER_RUNNING_IMAGE <<<"$out"
  [ "$label" = 1 ] && TEST_SERVER_OWNED=1
  case "$status" in
    exited|stopped|created|configured|dead) TEST_SERVER_STATE=stopped ;;
    '')
      echo "test_db.sh: '${TEST_SERVER_RUNTIME[*]} inspect' named no state; the state of the test server is unknown" >&2
      return 1 ;;
    # Running, paused, restarting or on its way from one state to another.
    *) TEST_SERVER_STATE=active ;;
  esac
}

test_server_require_owned() {
  [ "$TEST_SERVER_OWNED" = 1 ] && return 0
  echo "test_db.sh: a container named $TEST_SERVER_NAME exists that this script did not create; it stays untouched" >&2
  return 1
}

test_server_logs() {
  echo "--- last lines of the container log (${TEST_SERVER_RUNTIME[*]} logs $TEST_SERVER_NAME)" >&2
  test_server_rt logs --tail 30 "$TEST_SERVER_NAME" >&2 2>&1 || true
}

# test_server_remove_volume removes the data of an earlier server, which is
# useless without its write-ahead log. It leaves a volume that it did not
# create or that a container still uses.
test_server_remove_volume() {
  local names label
  names="$(test_server_rt volume ls --filter "name=^${TEST_SERVER_VOLUME}\$" --format '{{.Name}}')" || {
    echo "test_db.sh: '${TEST_SERVER_RUNTIME[*]} volume ls' failed" >&2
    return 1
  }
  grep -qxF "$TEST_SERVER_VOLUME" <<<"$names" || return 0
  label="$(test_server_rt volume inspect --format "{{index .Labels \"$TEST_SERVER_LABEL\"}}" "$TEST_SERVER_VOLUME")" || return 1
  if [ "$label" != 1 ]; then
    echo "test_db.sh: a volume named $TEST_SERVER_VOLUME exists that this script did not create; it stays untouched" >&2
    return 1
  fi
  test_server_rt volume rm "$TEST_SERVER_VOLUME" >/dev/null || {
    echo "test_db.sh: could not remove the volume $TEST_SERVER_VOLUME" >&2
    return 1
  }
}

test_server_image_note() {
  local running="$1" wanted
  wanted="$(test_server_image 2>/dev/null)" || return 0
  [ -n "$running" ] && [ "$running" != "$wanted" ] || return 0
  echo "test_db.sh: the test server runs $running, a new one would run $wanted; 'scripts/test_db.sh server down' and 'server up' replace it" >&2
}

test_server_up_locked() {
  local port="${SKADIA_TEST_PG_SERVER_PORT:-}" image first_setup=0
  if [ -n "$port" ] && ! test_server_valid_port "$port"; then
    echo "test_db.sh: invalid SKADIA_TEST_PG_SERVER_PORT '$port'" >&2
    return 1
  fi
  test_server_recorded port >/dev/null || first_setup=1
  test_server_load_runtime || return 1
  test_server_inspect || return 1

  if [ "$TEST_SERVER_STATE" = active ]; then
    # The container may hold the test databases of running tests. It is
    # never replaced here, also when it does not answer: it may be busy or
    # still starting.
    test_server_require_owned || return 1
    local actual
    actual="$(test_server_rt inspect --type container \
      --format '{{(index (index .HostConfig.PortBindings "5432/tcp") 0).HostPort}}' "$TEST_SERVER_NAME")" || actual=''
    if ! test_server_valid_port "$actual"; then
      echo "test_db.sh: '${TEST_SERVER_RUNTIME[*]} inspect' did not name the port of the test server" >&2
      return 1
    fi
    if [ -n "$port" ] && [ "$port" != "$actual" ]; then
      echo "test_db.sh: the test server runs on port $actual, not $port; 'scripts/test_db.sh server down' removes it with all test databases" >&2
      return 1
    fi
    local patience=$((SECONDS + SKADIA_TEST_PG_SERVER_PATIENCE_SECONDS))
    until test_server_answers "$actual"; do
      if [ "$SECONDS" -ge "$patience" ]; then
        echo "test_db.sh: the container $TEST_SERVER_NAME runs but does not answer on port $actual. It was left as it is; check it before removing it with 'scripts/test_db.sh server down', which ends the tests of every worktree" >&2
        test_server_logs
        return 1
      fi
      sleep 1
    done
    test_server_write_record "$actual" "${TEST_SERVER_RUNTIME[*]}" "$TEST_SERVER_RUNNING_IMAGE" || return 1
    test_server_image_note "$TEST_SERVER_RUNNING_IMAGE"
    echo "test_db.sh: the test server is running on port $actual" >&2
    return 0
  fi

  [ -n "$port" ] || port="$(test_server_recorded port || true)"
  [ -n "$port" ] || port="$TEST_SERVER_DEFAULT_PORT"
  image="$(test_server_image)" || return 1
  # Check before the container is touched that the record can be written.
  test_server_record_file >/dev/null || {
    echo "test_db.sh: no place for the record of the test server; run this inside the repository or set SKADIA_TEST_DB_STATE_DIR" >&2
    return 1
  }

  # The container is gone or stopped. Both removals are refused by the
  # container command if it runs after all.
  if [ "$TEST_SERVER_STATE" = stopped ]; then
    test_server_require_owned || return 1
    test_server_rt rm "$TEST_SERVER_NAME" >/dev/null || {
      echo "test_db.sh: could not remove the stopped container $TEST_SERVER_NAME" >&2
      return 1
    }
  fi
  test_server_remove_volume || return 1

  echo "test_db.sh: starting the test server ($image) on port $port" >&2
  test_server_rt volume create --label "$TEST_SERVER_LABEL=1" "$TEST_SERVER_VOLUME" >/dev/null || {
    echo "test_db.sh: could not create the volume $TEST_SERVER_VOLUME" >&2
    return 1
  }
  # Besides the settings of every disposable test server, this one keeps its
  # log in memory and small. The worker settings follow the postgres service
  # in docker-compose.yml: every test database with the TimescaleDB extension
  # keeps a background scheduler. Planner settings stay at the defaults of
  # the image, as in the container of a test job.
  if ! test_server_rt run --detach --init --name "$TEST_SERVER_NAME" \
      --label "$TEST_SERVER_LABEL=1" \
      --memory "$SKADIA_TEST_PG_SERVER_MEMORY" --shm-size 512m \
      --publish "$TEST_SERVER_HOST:$port:5432" \
      --volume "$TEST_SERVER_VOLUME:/home/postgres/pgdata" \
      --tmpfs "/home/postgres/wal:rw,size=$SKADIA_TEST_PG_SERVER_WAL_SIZE,mode=1777" \
      --env POSTGRES_INITDB_WALDIR=/home/postgres/wal/pg_wal \
      --env POSTGRES_USER="$TEST_SERVER_USER" \
      --env POSTGRES_PASSWORD="$TEST_SERVER_PASSWORD" \
      --env POSTGRES_DB=skadia \
      "$image" postgres "${TEST_POSTGRES_DISPOSABLE_FLAGS[@]}" \
      -c wal_level=minimal -c max_wal_senders=0 \
      -c max_wal_size=256MB -c checkpoint_timeout=30min \
      -c shared_buffers=256MB -c max_connections=200 \
      -c timescaledb.max_background_workers=32 \
      -c max_worker_processes=64 -c max_parallel_workers=16 >/dev/null; then
    echo "test_db.sh: '${TEST_SERVER_RUNTIME[*]} run' failed, the test server did not start. If port $port is taken, name another with SKADIA_TEST_PG_SERVER_PORT; for another container command set SKADIA_TEST_PG_RUNTIME" >&2
    return 1
  fi

  local deadline=$((SECONDS + SKADIA_TEST_PG_SERVER_WAIT_SECONDS))
  until test_server_answers "$port"; do
    if test_server_inspect 2>/dev/null && [ "$TEST_SERVER_STATE" != active ]; then
      echo "test_db.sh: the test server stopped right after its start" >&2
      test_server_logs
      return 1
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo "test_db.sh: the test server did not answer within $SKADIA_TEST_PG_SERVER_WAIT_SECONDS s" >&2
      test_server_logs
      return 1
    fi
    sleep 1
  done
  test_server_write_record "$port" "${TEST_SERVER_RUNTIME[*]}" "$image" || return 1
  echo "test_db.sh: the test server is ready on port $port" >&2
  if [ "$first_setup" = 1 ]; then
    cat >&2 <<NOTE
test_db.sh: from now on every worktree of this repository uses the test server.
  Test databases on the server used so far stay there: remove the one of a
  worktree with 'SKADIA_TEST_PG_PORT=<port of that server> scripts/test_db.sh drop'.
  A TEST_DATABASE_URL that a shell exported earlier still names the old server.
NOTE
  fi
}

test_server_down_locked() {
  local file
  test_server_load_runtime || return 1
  test_server_inspect || return 1
  if [ "$TEST_SERVER_STATE" != missing ]; then
    test_server_require_owned || return 1
    test_server_rt rm --force "$TEST_SERVER_NAME" >/dev/null || true
    test_server_inspect || return 1
    if [ "$TEST_SERVER_STATE" != missing ]; then
      echo "test_db.sh: could not remove the container $TEST_SERVER_NAME; the test server stays recorded" >&2
      return 1
    fi
  fi
  # The server is gone, whatever happens to its data.
  if file="$(test_server_record_file)"; then
    rm -f "$file"
  fi
  test_server_remove_volume || return 1
  echo "test_db.sh: removed the test server and its test databases. test_db.sh uses SKADIA_TEST_PG_HOST and SKADIA_TEST_PG_PORT again (default localhost:5432)" >&2
}

test_server_status() {
  local port
  if ! port="$(test_server_recorded port)"; then
    echo "test server: not set up in this repository ('scripts/test_db.sh server up' starts it, or adopts one that runs)"
    return 0
  fi
  if test_server_answers "$port"; then
    echo "test server: running on $TEST_SERVER_HOST:$port"
  else
    echo "test server: recorded on $TEST_SERVER_HOST:$port, not answering (the next ensure or run starts it again)"
  fi
  test_server_image_note "$(test_server_recorded image || true)" 2>&1
  if [ "${TEST_DB_USES_SERVER:-0}" != 1 ]; then
    echo "this shell: SKADIA_TEST_PG_HOST or SKADIA_TEST_PG_PORT is set and takes precedence"
  fi
}

# test_server_ensure_running starts the recorded test server again when it no
# longer answers, which is the normal state after a restart of the host.
test_server_ensure_running() {
  [ "${TEST_DB_USES_SERVER:-0}" = 1 ] || return 0
  if test_server_answers "$SKADIA_TEST_PG_PORT"; then
    test_server_image_note "$(test_server_recorded image || true)"
    return 0
  fi
  echo "test_db.sh: the test server does not answer; starting it again" >&2
  test_server_with_lock test_server_up_locked || return 1
  # Another worktree may have started it on another port in the meantime.
  SKADIA_TEST_PG_PORT="$(test_server_recorded port)" || return 1
}

cmd_server() {
  case "${1:-}" in
    up) test_server_with_lock test_server_up_locked ;;
    down) test_server_with_lock test_server_down_locked ;;
    status) test_server_status ;;
    *)
      echo "test_db.sh server: expected up, down or status" >&2
      return 2 ;;
  esac
}

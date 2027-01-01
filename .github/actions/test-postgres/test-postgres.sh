#!/usr/bin/env bash
# Starts the PostgreSQL container of a test job in the background, waits
# for it and prints its log. The contract is described in action.yml.
set -euo pipefail

# shellcheck source=disposable-server-flags.sh
source "$(dirname "${BASH_SOURCE[0]}")/disposable-server-flags.sh"

mode="${INPUT_MODE:-}"
image="${INPUT_IMAGE:-}"
name=skadia-test-postgres
state_dir="${RUNNER_TEMP:?RUNNER_TEMP is not set}/test-postgres"
start_log="$state_dir/start.log"
start_status="$state_dir/start.status"
started_at="$state_dir/started-at"
pull_attempts=3
# Overridden by the tests only.
pull_pause_seconds="${TEST_POSTGRES_PULL_PAUSE_SECONDS:-10}"
wait_seconds="${TEST_POSTGRES_WAIT_SECONDS:-300}"
poll_seconds="${TEST_POSTGRES_POLL_SECONDS:-1}"

fail() {
  echo "::error::$1"
  if [ -s "$start_log" ]; then
    echo "--- output of the start"
    cat "$start_log"
  fi
  echo "--- container log"
  docker logs --tail 100 "$name" 2>&1 || true
  exit 1
}

# Runs in the background. Returns the exit status of the start.
pull_and_run() {
  local attempt=1
  until docker pull --quiet "$image"; do
    if [ "$attempt" -ge "$pull_attempts" ]; then
      echo "docker pull failed $attempt times."
      return 1
    fi
    attempt=$((attempt + 1))
    sleep "$pull_pause_seconds"
  done
  # The server ends with the job. Its settings are in
  # disposable-server-flags.sh, except autovacuum. Maintenance holds its lock
  # on a table and then waits for the catalog row of that table. A migration
  # test that has changed the row, as GRANT does, and next needs the table for
  # itself deadlocks with it, whenever both happen to meet. The server of a
  # job does not live long enough to need maintenance. The server of a
  # developer machine does, so it keeps autovacuum.
  docker run --detach --name "$name" --publish 5432:5432 \
    --env POSTGRES_USER=skadia \
    --env POSTGRES_PASSWORD=skadia_dev_password \
    --env POSTGRES_DB=skadia \
    "$image" postgres "${TEST_POSTGRES_DISPOSABLE_FLAGS[@]}" -c autovacuum=off
}

start() {
  if [[ ! "$image" =~ ^[a-z0-9][a-z0-9._/:-]*@sha256:[0-9a-f]{64}$ ]]; then
    echo "::error::mode=start needs an image pinned by digest, got '$image'."
    exit 2
  fi
  mkdir -p "$state_dir"
  rm -f "$start_log" "$start_status"
  date +%s > "$started_at"
  # The subshell outlives this step and keeps none of its streams open, so
  # the step ends at once. Its exit status reaches mode=wait through a
  # file, which appears complete or not at all.
  (
    status=0
    pull_and_run || status=$?
    echo "$status" > "$start_status.tmp"
    mv "$start_status.tmp" "$start_status"
  ) > "$start_log" 2>&1 < /dev/null &
  echo "Starting $image in the background."
}

wait_ready() {
  if [ ! -f "$started_at" ]; then
    echo "::error::mode=wait needs an earlier step with mode=start."
    exit 2
  fi
  local deadline=$((SECONDS + wait_seconds)) status state
  while :; do
    if [ -f "$start_status" ]; then
      status="$(cat "$start_status")"
      if [ "$status" != 0 ]; then
        fail "The test database did not start (exit status $status)."
      fi
      # No answer from docker inspect is not a stopped container: ask again.
      state="$(docker inspect --format '{{.State.Status}}' "$name" 2>/dev/null || true)"
      if [ -n "$state" ] && [ "$state" != running ]; then
        fail "The test database container is not running (state: $state)."
      fi
      # On its first start the image runs a setup server that listens on
      # its socket only, and restarts afterwards. An answer over TCP
      # therefore comes from the final server.
      if [ "$state" = running ] \
        && docker exec "$name" pg_isready -h 127.0.0.1 -U skadia -d postgres > /dev/null 2>&1; then
        break
      fi
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      fail "The test database was not ready after $wait_seconds s."
    fi
    sleep "$poll_seconds"
  done
  echo "The test database is ready, $(($(date +%s) - $(cat "$started_at"))) s after its start and $SECONDS s into this step."
}

case "$mode" in
  start) start ;;
  wait) wait_ready ;;
  logs) docker logs --tail 200 "$name" 2>&1 || true ;;
  *)
    echo "::error::mode must be start, wait or logs, got '$mode'."
    exit 2
    ;;
esac

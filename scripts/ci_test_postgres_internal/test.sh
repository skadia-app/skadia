#!/usr/bin/env bash
# Tests for .github/actions/test-postgres/test-postgres.sh. docker is
# replaced with a stub that logs its arguments and answers from files, so
# no container runtime is needed. The last tests check that the workflows
# use the action the way it expects.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="${REPO_ROOT:-$(cd "$SCRIPT_DIR/../.." && pwd -P)}"
SCRIPT_UNDER_TEST="${SCRIPT_UNDER_TEST:-$REPO_ROOT/.github/actions/test-postgres/test-postgres.sh}"
TEST_ROOT="$(mktemp -d)"
trap 'rm -rf -- "$TEST_ROOT"' EXIT

IMAGE='example/db@sha256:0000000000000000000000000000000000000000000000000000000000000000'

# docker stub. Behaviour per call comes from files in $FAKE_DIR:
#   pull-failures number of failing "docker pull" calls before the first success
#   run-sleep     seconds that "docker run" takes
#   run-status    exit status of "docker run" (default 0)
#   state         container state that "docker inspect" prints (default
#                 running); "none" makes the call fail without output
#   logs-status   exit status of "docker logs" (default 0)
#   ready-after   number of failing pg_isready calls before the first success
FAKE_BIN="$TEST_ROOT/bin"
mkdir -p "$FAKE_BIN"
cat > "$FAKE_BIN/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$FAKE_DIR/docker.log"
value() { if [ -f "$FAKE_DIR/$1" ]; then cat "$FAKE_DIR/$1"; else echo "$2"; fi; }
case "$1" in
  pull)
    calls="$(value pull-calls 0)"
    echo $((calls + 1)) > "$FAKE_DIR/pull-calls"
    if [ "$calls" -lt "$(value pull-failures 0)" ]; then
      echo "docker: fake download failure" >&2
      exit 1
    fi
    ;;
  run)
    sleep "$(value run-sleep 0)"
    status="$(value run-status 0)"
    if [ "$status" != 0 ]; then
      echo "docker: fake start failure" >&2
      exit "$status"
    fi
    echo fake-container-id
    ;;
  inspect)
    state="$(value state running)"
    if [ "$state" = none ]; then
      echo "docker: fake inspect failure" >&2
      exit 1
    fi
    echo "$state"
    ;;
  exec)
    case "$*" in
      *pg_isready*)
        calls="$(value ready-calls 0)"
        echo $((calls + 1)) > "$FAKE_DIR/ready-calls"
        [ "$calls" -ge "$(value ready-after 0)" ]
        ;;
      *)
        echo "docker stub: unexpected exec: $*" >&2
        exit 99
        ;;
    esac
    ;;
  logs)
    status="$(value logs-status 0)"
    if [ "$status" != 0 ]; then
      echo "docker: fake logs failure" >&2
      exit "$status"
    fi
    echo "fake container log"
    ;;
  *)
    echo "docker stub: unexpected command: $*" >&2
    exit 99
    ;;
esac
STUB
chmod +x "$FAKE_BIN/docker"

fail() {
  echo "  FAIL: $1" >&2
  exit 1
}

# new_case: fresh runner directory and stub state for one test.
new_case() {
  FAKE_DIR="$(mktemp -d -p "$TEST_ROOT")"
  RUNNER_TEMP="$FAKE_DIR/runner"
  mkdir -p "$RUNNER_TEMP"
  : > "$FAKE_DIR/docker.log"
  export FAKE_DIR RUNNER_TEMP
}

# action <mode> [image]: runs the script like the action does. Sets $status
# and $output; $elapsed is the run time in seconds.
action() {
  local begin=$SECONDS
  status=0
  output="$(PATH="$FAKE_BIN:$PATH" INPUT_MODE="$1" INPUT_IMAGE="${2:-}" \
    TEST_POSTGRES_POLL_SECONDS="${POLL:-0.05}" TEST_POSTGRES_WAIT_SECONDS="${WAIT:-20}" \
    TEST_POSTGRES_PULL_PAUSE_SECONDS="${PULL_PAUSE:-0.05}" \
    "$SCRIPT_UNDER_TEST" 2>&1)" || status=$?
  elapsed=$((SECONDS - begin))
}

# await_start: waits until the background "docker run" has reported.
await_start() {
  local tries=0
  until [ -f "$RUNNER_TEMP/test-postgres/start.status" ]; do
    tries=$((tries + 1))
    [ "$tries" -le 200 ] || fail "the background start never reported"
    sleep 0.05
  done
}

assert_status() {
  [ "$status" = "$1" ] || fail "exit status $status, expected $1; output: $output"
}

assert_output() {
  case "$output" in
    *"$1"*) ;;
    *) fail "output lacks '$1': $output" ;;
  esac
}

assert_logged() {
  grep -qF -- "$1" "$FAKE_DIR/docker.log" || fail "docker was not called with '$1': $(cat "$FAKE_DIR/docker.log")"
}

assert_not_logged() {
  if grep -qF -- "$1" "$FAKE_DIR/docker.log"; then
    fail "docker was called with '$1': $(cat "$FAKE_DIR/docker.log")"
  fi
}

run_test() {
  echo "=== $1 ==="
  "$1"
  echo "  PASS: $1"
}

test_start_returns_before_the_container_runs() {
  new_case
  echo 3 > "$FAKE_DIR/run-sleep"
  action start "$IMAGE"
  assert_status 0
  [ "$elapsed" -le 1 ] || fail "start took $elapsed s although docker run takes 3 s"
  [ ! -f "$RUNNER_TEMP/test-postgres/start.status" ] || fail "docker run reported before it ended"
  await_start
  [ "$(cat "$RUNNER_TEMP/test-postgres/start.status")" = 0 ] || fail "start status is not 0"
}

test_start_passes_the_container_settings() {
  new_case
  action start "$IMAGE"
  assert_status 0
  await_start
  local line
  line="$(grep '^run ' "$FAKE_DIR/docker.log")"
  for want in '--detach' '--name skadia-test-postgres' '--publish 5432:5432' \
    '--env POSTGRES_USER=skadia' '--env POSTGRES_PASSWORD=skadia_dev_password' \
    '--env POSTGRES_DB=skadia'; do
    case "$line" in
      *"$want"*) ;;
      *) fail "docker run lacks '$want': $line" ;;
    esac
  done
  # After the image comes the server command, with the usage report of the
  # image switched off from the first start, without crash safety, without
  # vacuum truncation and without automatic maintenance.
  case "$line" in
    *" $IMAGE postgres -c timescaledb.telemetry_level=off -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c vacuum_truncate=off -c max_connections=200 -c autovacuum=off") ;;
    *) fail "docker run does not end with the image and the server settings: $line" ;;
  esac
  assert_logged "pull --quiet $IMAGE"
}

test_start_refuses_an_unpinned_image() {
  local image
  for image in "" "example/db" "example/db:18" "example/db@sha256:abc" "-v /:/host example/db"; do
    new_case
    action start "$image"
    assert_status 2
    assert_output "needs an image pinned by digest"
    [ ! -s "$FAKE_DIR/docker.log" ] || fail "docker was called for '$image': $(cat "$FAKE_DIR/docker.log")"
    [ ! -e "$RUNNER_TEMP/test-postgres" ] || fail "state was written for '$image'"
  done
}

test_start_repeats_a_failed_download() {
  new_case
  echo 2 > "$FAKE_DIR/pull-failures"
  action start "$IMAGE"
  assert_status 0
  await_start
  [ "$(cat "$RUNNER_TEMP/test-postgres/start.status")" = 0 ] || fail "the start failed although the third download worked"
  [ "$(cat "$FAKE_DIR/pull-calls")" = 3 ] || fail "expected 3 downloads, got $(cat "$FAKE_DIR/pull-calls")"
  assert_logged "run --detach"
}

test_wait_reports_a_download_that_keeps_failing() {
  new_case
  echo 1000 > "$FAKE_DIR/pull-failures"
  action start "$IMAGE"
  assert_status 0
  await_start
  [ "$(cat "$FAKE_DIR/pull-calls")" = 3 ] || fail "expected 3 downloads, got $(cat "$FAKE_DIR/pull-calls")"
  assert_not_logged "run --detach"
  WAIT=60 action wait
  assert_status 1
  [ "$elapsed" -le 2 ] || fail "wait took $elapsed s after a failed download"
  assert_output "did not start (exit status 1)"
  assert_output "docker: fake download failure"
  assert_output "docker pull failed 3 times."
}

test_wait_joins_a_slow_start() {
  new_case
  echo 1 > "$FAKE_DIR/run-sleep"
  echo 3 > "$FAKE_DIR/ready-after"
  action start "$IMAGE"
  assert_status 0
  action wait
  assert_status 0
  assert_output "The test database is ready"
  [ "$(cat "$FAKE_DIR/ready-calls")" = 4 ] || fail "expected 4 readiness checks, got $(cat "$FAKE_DIR/ready-calls")"
  # Readiness is asked over TCP: the setup server of the image answers on
  # its socket only.
  assert_logged "exec skadia-test-postgres pg_isready -h 127.0.0.1 -U skadia -d postgres"
}

test_wait_fails_at_once_when_the_start_failed() {
  new_case
  echo 125 > "$FAKE_DIR/run-status"
  action start "$IMAGE"
  assert_status 0
  await_start
  WAIT=60 action wait
  assert_status 1
  [ "$elapsed" -le 2 ] || fail "wait took $elapsed s after a failed start"
  assert_output "did not start (exit status 125)"
  assert_output "docker: fake start failure"
  assert_not_logged "pg_isready"
}

test_wait_fails_when_the_container_stopped() {
  new_case
  echo exited > "$FAKE_DIR/state"
  action start "$IMAGE"
  await_start
  WAIT=60 action wait
  assert_status 1
  [ "$elapsed" -le 2 ] || fail "wait took $elapsed s for a stopped container"
  assert_output "not running (state: exited)"
  assert_output "fake container log"
}

test_wait_asks_again_when_the_state_is_unknown() {
  new_case
  echo none > "$FAKE_DIR/state"
  action start "$IMAGE"
  await_start
  # No state is no reason to give up early, and no reason to call the
  # database ready either.
  WAIT=1 action wait
  assert_status 1
  assert_output "not ready after 1 s"
  assert_not_logged "pg_isready"
  echo running > "$FAKE_DIR/state"
  action wait
  assert_status 0
}

test_wait_times_out() {
  new_case
  echo 1000000 > "$FAKE_DIR/ready-after"
  action start "$IMAGE"
  await_start
  WAIT=1 action wait
  assert_status 1
  assert_output "not ready after 1 s"
  assert_output "fake container log"
}

test_logs_prints_the_container_log() {
  new_case
  action logs
  assert_status 0
  assert_output "fake container log"
  assert_logged "logs --tail 200 skadia-test-postgres"
  # Without a container the step must not add a failure of its own.
  echo 1 > "$FAKE_DIR/logs-status"
  action logs
  assert_status 0
  assert_output "docker: fake logs failure"
}

test_usage_errors() {
  new_case
  action wait
  assert_status 2
  assert_output "needs an earlier step"
  action restart "$IMAGE"
  assert_status 2
  assert_output "mode must be start, wait or logs"
  action ""
  assert_status 2
  [ ! -s "$FAKE_DIR/docker.log" ] || fail "docker was called on a usage error: $(cat "$FAKE_DIR/docker.log")"
}

# job_steps <workflow> <job>: the steps of a job, in order, with the
# action mode and the failure/cancellation condition of log steps appended.
job_steps() {
  # shellcheck disable=SC2016  # The workflow expression is matched as text.
  awk -v job="  $2:" '
    function emit() {
      if (name != "") print name mode (mode == " [logs]" ? condition : "")
    }
    $0 == job { inside = 1; next }
    inside && /^  [A-Za-z0-9_-]+:$/ { exit }
    !inside { next }
    /^      - / {
      emit()
      name = /^      - name: / ? substr($0, 15) : "[unnamed step]"
      mode = condition = ""
      uses = 0
    }
    $0 == "        if: ${{ failure() || cancelled() }}" { condition = " [failure/cancellation]" }
    /^        uses: \.\/\.github\/actions\/test-postgres$/ { uses = 1 }
    uses && /^          mode: / { mode = " [" $2 "]" }
    END { emit() }
  ' "$REPO_ROOT/.github/workflows/$1"
}

# position <steps> <step name>: 1-based line of the step, 0 if missing.
position() {
  awk -v want="$2" '$0 == want { print NR; found = 1; exit } END { if (!found) print 0 }' <<< "$1"
}

# check_job <workflow> <job> <compile step> <first step that uses the database>
check_job() {
  local workflow="$1" job="$2" compile_step="$3" first_use="$4"
  local steps start go cache compile wait use logs
  steps="$(job_steps "$workflow" "$job")"
  start="$(position "$steps" "Start the test database [start]")"
  go="$(position "$steps" "Set up Go")"
  cache="$(position "$steps" "Restore Go caches")"
  compile="$(position "$steps" "$compile_step")"
  wait="$(position "$steps" "Wait for the test database [wait]")"
  use="$(position "$steps" "$first_use")"
  logs="$(position "$steps" "Show the test database log [logs] [failure/cancellation]")"
  for n in "$start" "$go" "$cache" "$compile" "$wait" "$use" "$logs"; do
    [ "$n" -gt 0 ] || fail "$workflow job $job lacks an expected step: $steps"
  done
  # The download overlaps with setting up Go, restoring the caches and
  # compiling, and the job waits before its first use of the database.
  [ "$start" -lt "$go" ] && [ "$cache" -lt "$compile" ] && [ "$compile" -lt "$wait" ] && [ "$wait" -lt "$use" ] \
    || fail "$workflow job $job runs its steps in the wrong order: $steps"
  # The log step is the last one, so it covers every step that can fail.
  [ "$logs" = "$(wc -l <<< "$steps")" ] || fail "$workflow job $job does not end with the log step: $steps"
}

check_ml_job() {
  local steps step current previous=0
  steps="$(job_steps tests.yml ml-tests)"
  # The image pulls during Python and Go setup; only the migrated test pass
  # needs the database. Diagnostics still cover a failed or cancelled setup.
  for step in \
    "Check out repository" \
    "Start the ML test database [start]" \
    "Read the Python version of the ML image" \
    "Install ML test dependencies" \
    "Set up Go for the standard test migrations" \
    "Install PostgreSQL client" \
    "Wait for the ML test database [wait]" \
    "Run ML unit and numerical regression tests" \
    "Show the ML test database log [logs] [failure/cancellation]"; do
    current="$(position "$steps" "$step")"
    [ "$current" -gt "$previous" ] || fail "tests.yml job ml-tests lacks '$step' in the expected order: $steps"
    previous="$current"
  done
  [ "$previous" = "$(wc -l <<< "$steps")" ] || fail "tests.yml job ml-tests does not end with the log step: $steps"
}

test_workflows_start_early_and_wait_before_the_database() {
  check_job tests.yml go-tests "Compile the test binaries" "Run Go tests"
  check_job tests.yml migration-database "Compile the migration tests" "Apply all migrations in isolated test DB"
  check_job go-race.yml race "Compile the test binaries" "Run Go tests with the race detector"
  check_ml_job
}

test_log_steps_run_after_a_failure_or_cancellation() {
  local count
  # shellcheck disable=SC2016  # The workflow expression is matched as text.
  count="$(grep -h -A 2 -xE -- '      - name: Show the (ML )?test database log' \
    "$REPO_ROOT/.github/workflows/tests.yml" "$REPO_ROOT/.github/workflows/go-race.yml" \
    | grep -c -xF '        if: ${{ failure() || cancelled() }}' || true)"
  [ "$count" = 4 ] || fail "expected 4 log steps for failed and cancelled jobs, found $count"
}

test_workflows_keep_one_pinned_image() {
  local files=("$REPO_ROOT/.github/workflows/tests.yml" "$REPO_ROOT/.github/workflows/go-race.yml") lines count
  # A service container would start before the first step again and take
  # the port.
  if grep -nE '^    services:' "${files[@]}"; then
    fail "a job declares a service container"
  fi
  # The version watch reads the image from lines of this form in the
  # workflow files, so the reference stays there as an input of the action.
  lines="$(grep -hE '^\s+image:\s' "${files[@]}" | sed -E 's/^\s+image:\s*//' | sort)"
  count="$(wc -l <<< "$lines")"
  [ "$count" = 4 ] || fail "expected 4 image lines, found $count: $lines"
  [ "$(sort -u <<< "$lines" | wc -l)" = 1 ] || fail "the jobs use different images: $lines"
  [[ "$(head -n 1 <<< "$lines")" =~ ^[a-z0-9./-]+@sha256:[0-9a-f]{64}$ ]] || fail "the image is not pinned by digest: $lines"
}

test_race_workflow_runs_on_changes_of_the_action() {
  grep -qxF '      - .github/actions/test-postgres/**' "$REPO_ROOT/.github/workflows/go-race.yml" \
    || fail "go-race.yml does not run on pull requests that change the action"
  grep -qxF '            .github/actions/test-postgres/**' "$REPO_ROOT/.github/workflows/go-race.yml" \
    || fail "go-race.yml does not run on pushes that change the action"
}

run_test test_start_returns_before_the_container_runs
run_test test_start_passes_the_container_settings
run_test test_start_refuses_an_unpinned_image
run_test test_start_repeats_a_failed_download
run_test test_wait_reports_a_download_that_keeps_failing
run_test test_wait_joins_a_slow_start
run_test test_wait_fails_at_once_when_the_start_failed
run_test test_wait_fails_when_the_container_stopped
run_test test_wait_asks_again_when_the_state_is_unknown
run_test test_wait_times_out
run_test test_logs_prints_the_container_log
run_test test_usage_errors
run_test test_workflows_start_early_and_wait_before_the_database
run_test test_log_steps_run_after_a_failure_or_cancellation
run_test test_workflows_keep_one_pinned_image
run_test test_race_workflow_runs_on_changes_of_the_action
echo "All test-postgres tests passed."

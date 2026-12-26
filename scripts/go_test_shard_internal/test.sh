#!/usr/bin/env bash
# Tests for scripts/go-test-shard.sh. The package tests replace go with a
# stub that prints a fixed package list, so they need no Go toolchain; the
# other tests read the workflow files and the test sources of the repository.
# selection.sh next to this file runs the flags of the parts with a real
# Go toolchain.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd -P)"
SCRIPT_UNDER_TEST="${SCRIPT_UNDER_TEST:-$REPO_ROOT/scripts/go-test-shard.sh}"
TEST_ROOT="$(mktemp -d)"
trap 'rm -rf -- "$TEST_ROOT"' EXIT

# The shards each workflow must run; the workflow tests below compare the
# matrix of each workflow with its list.
TEST_SHARDS="handler-1 handler-2 database-1 database-2 rest-1 rest-2"
RACE_SHARDS="handler-1 handler-2 database rest-1 rest-2"

MODULE="example.invalid/api"
PACKAGES="$MODULE/cmd/server
$MODULE/internal/alpha
$MODULE/internal/bravo
$MODULE/internal/database
$MODULE/internal/handler
$MODULE/internal/migrate
$MODULE/internal/migrate/migrations
$MODULE/internal/zulu"

# go stub: answers the two calls of the script and records test runs, fails
# on request or on any other call. The test run of FAKE_FAILING_SHARD fails
# at once, the others take a moment.
FAKE_BIN="$TEST_ROOT/bin"
mkdir -p "$FAKE_BIN"
cat > "$FAKE_BIN/go" <<'EOF'
#!/usr/bin/env bash
if [[ "${FAKE_GO_FAIL:-0}" == 1 ]]; then
  echo "go: stub failure" >&2
  exit 1
fi
case "$*" in
  "list -m") printf '%s\n' "$FAKE_GO_MODULE" ;;
  "list ./...") printf '%s\n' "$FAKE_GO_PACKAGES" ;;
  "test "*)
    if [[ "$SHARD" == "${FAKE_FAILING_SHARD:-}" ]]; then
      exit 1
    fi
    if [[ "${FAKE_PARALLEL_BARRIER:-0}" == 1 ]]; then
      touch "$FAKE_DB_STATE/$SHARD.started"
      other="${SHARD%-*}-$((3 - ${SHARD##*-}))"
      for ((attempt = 0; attempt < 500; attempt++)); do
        [[ ! -f "$FAKE_DB_STATE/$other.started" ]] || break
        sleep 0.01
      done
      [[ -f "$FAKE_DB_STATE/$other.started" ]] || {
        echo "go stub: the other test worker never started" >&2
        exit 1
      }
    fi
    sleep 0.3
    echo "$SHARD on $TEST_DATABASE_URL: go $*" >> "$FAKE_GO_TEST_LOG"
    ;;
  *) echo "go stub: unexpected call: $*" >&2; exit 1 ;;
esac
EOF
chmod +x "$FAKE_BIN/go"

shard() {
  PATH="$FAKE_BIN:$PATH" FAKE_GO_MODULE="$MODULE" FAKE_GO_PACKAGES="$PACKAGES" \
    GITHUB_ACTIONS="" "$SCRIPT_UNDER_TEST" "$@"
}

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

assert_eq() {
  local expected="$1" actual="$2" what="$3"
  if [[ "$expected" != "$actual" ]]; then
    printf 'FAIL: %s\n--- expected\n%s\n--- actual\n%s\n' "$what" "$expected" "$actual" >&2
    exit 1
  fi
}

# Every package except the migrations package lands in exactly one of the
# given package groups.
assert_partition() {
  local what="$1" got expected name
  shift
  got="$(for name in "$@"; do shard "$name"; done | sort)"
  expected="$(printf '%s\n' "$PACKAGES" | grep -vFx "$MODULE/internal/migrate/migrations" | sort)"
  assert_eq "$expected" "$got" "$what"
}

test_packages_of_the_race_shards() {
  assert_eq "$MODULE/internal/database" "$(shard database)" "database packages"
  # Both workflows use the same complementary handler parts checked below.
  assert_partition "race shards cover every package once" handler-1 database rest-1 rest-2
}

test_packages_of_the_test_shards() {
  local name
  for name in handler-1 handler-2; do
    assert_eq "$MODULE/internal/handler" "$(shard "$name")" "$name packages"
  done
  for name in database-1 database-2; do
    assert_eq "$MODULE/internal/database" "$(shard "$name")" "$name packages"
  done
  # One part of each split package stands for the package.
  assert_partition "test shards cover every package once" handler-1 database-1 rest-1 rest-2
}

# The packages with a run time in the script go first, each to the half with
# less time so far; the others fill up the shorter half. The only package
# here with a run time is internal/migrate.
test_rest_halves_follow_the_run_times() {
  assert_eq "$MODULE/internal/migrate" "$(shard rest-1)" "rest-1 packages"
  assert_eq "$MODULE/cmd/server
$MODULE/internal/alpha
$MODULE/internal/bravo
$MODULE/internal/zulu" "$(shard rest-2)" "rest-2 packages"
}

# Entries of the run time table: package and seconds per line.
rest_seconds() {
  sed -n "/^rest_seconds='$/,/^'$/p" "$SCRIPT_UNDER_TEST" | sed '1d;$d'
}

# A package that is new in the middle of the list does not move the packages
# with a run time.
test_new_package_keeps_the_long_packages_in_place() {
  local table before after
  table="$(rest_seconds | sed -E "s|^([^ ]+) .*|$MODULE/\\1|" | sort)"
  before="$(PACKAGES="$table" shard rest-1)"
  after="$(PACKAGES="$(printf '%s\n%s\n' "$table" "$MODULE/internal/dawn" | sort)" shard rest-1 | grep -vFx "$MODULE/internal/dawn")"
  [[ -n "$before" ]] || fail "no long packages in rest-1"
  assert_eq "$before" "$after" "long packages of rest-1 after adding a package"
}

# A renamed or removed package would lose its run time unnoticed.
test_run_times_name_real_packages() {
  local name seconds last=999999 count=0
  while read -r name seconds; do
    compgen -G "$REPO_ROOT/services/api/$name/*_test.go" >/dev/null \
      || fail "rest_seconds names $name, which has no tests in services/api"
    case "$name" in
      internal/handler | internal/database | internal/migrate/migrations)
        fail "rest_seconds names $name, which is not one of the other packages" ;;
    esac
    [[ "$seconds" =~ ^[1-9][0-9]*$ ]] || fail "rest_seconds: no whole number of seconds for $name"
    [[ "$seconds" -le "$last" ]] || fail "rest_seconds: $name is not in order, longest first"
    last="$seconds"
    count=$((count + 1))
  done < <(rest_seconds)
  [[ "$count" -gt 0 ]] || fail "no run times found in the script"
  assert_eq "" "$(rest_seconds | cut -d' ' -f1 | sort | uniq -d)" "packages listed twice in rest_seconds"
}

# The two parts of a package carry the same expression, once with -run and
# once with -skip: only then does every test run in exactly one part.
test_flags_of_the_parts_are_complements() {
  local pkg first second
  for pkg in handler database; do
    mapfile -t first < <(PATH="$FAKE_BIN:$PATH" FAKE_GO_FAIL=1 "$SCRIPT_UNDER_TEST" --test-flags "$pkg-1")
    mapfile -t second < <(PATH="$FAKE_BIN:$PATH" FAKE_GO_FAIL=1 "$SCRIPT_UNDER_TEST" --test-flags "$pkg-2")
    assert_eq 2 "${#first[@]}" "$pkg-1 prints two arguments"
    assert_eq 2 "${#second[@]}" "$pkg-2 prints two arguments"
    assert_eq "-run" "${first[0]}" "$pkg-1 selects with -run"
    assert_eq "-skip" "${second[0]}" "$pkg-2 selects with -skip"
    assert_eq "${first[1]}" "${second[1]}" "$pkg parts share one expression"
    # Anchored on the name of a test function and free of a slash, which
    # would split the expression into one per subtest level.
    [[ "${first[1]}" == '^Test['*']' ]] || fail "$pkg expression is not of the form ^Test[...]: ${first[1]}"
    [[ "${first[1]}" != */* ]] || fail "$pkg expression contains a slash: ${first[1]}"
  done
}

test_whole_shards_have_no_flags() {
  local name out
  for name in database rest-1 rest-2; do
    out="$(PATH="$FAKE_BIN:$PATH" FAKE_GO_FAIL=1 "$SCRIPT_UNDER_TEST" --test-flags "$name")"
    assert_eq "" "$out" "$name prints no test flags"
  done
}

test_usage_errors() {
  local args rc
  for args in "" "nope" "handler-3" "--test-flags" "--test-flags nope" "handler-1 database"; do
    rc=0
    # shellcheck disable=SC2086 # word splitting builds the argument list
    shard $args >/dev/null 2>&1 || rc=$?
    assert_eq 2 "$rc" "exit status for arguments '$args'"
  done
}

test_failing_go_list_fails() {
  local rc=0
  PATH="$FAKE_BIN:$PATH" FAKE_GO_FAIL=1 "$SCRIPT_UNDER_TEST" rest-1 >/dev/null 2>&1 || rc=$?
  [[ "$rc" -ne 0 ]] || fail "a failing go list must fail the script"
}

test_empty_shard_fails() {
  local rc=0
  PATH="$FAKE_BIN:$PATH" FAKE_GO_MODULE="$MODULE" FAKE_GO_PACKAGES="$MODULE/internal/handler" \
    GITHUB_ACTIONS="" "$SCRIPT_UNDER_TEST" rest-1 >/dev/null 2>&1 || rc=$?
  assert_eq 1 "$rc" "exit status for a shard without packages"
}

# Names of the test functions of a package as the test jobs build it:
# without the files behind a build tag, and without TestMain.
real_tests() {
  local file
  for file in "$REPO_ROOT/services/api/internal/$1"/*_test.go; do
    if grep -qE '^//go:build ' "$file"; then
      continue
    fi
    sed -nE 's/^func (Test[A-Za-z0-9_]*)\(.*/\1/p' "$file"
  done | grep -vx 'TestMain' || true
}

# The split of the real packages: both parts hold a fair share of the
# tests, so a mass rename cannot leave one part nearly empty unnoticed.
test_split_of_the_real_packages_is_balanced() {
  local pkg expr names total part share
  for pkg in handler database; do
    expr="$("$SCRIPT_UNDER_TEST" --test-flags "$pkg-1" | sed -n 2p)"
    names="$(real_tests "$pkg")"
    [[ -n "$names" ]] || fail "no tests found in $pkg"
    total="$(printf '%s\n' "$names" | wc -l)"
    part="$(printf '%s\n' "$names" | grep -cE "$expr" || true)"
    share=$((100 * part / total))
    if [[ "$share" -lt 30 || "$share" -gt 70 ]]; then
      fail "$pkg: $part of $total tests match $expr ($share %); move the boundary in scripts/go-test-shard.sh"
    fi
  done
}

# The names in the matrix list of a workflow file, space separated.
matrix_names() {
  local file="$1" key="$2" line
  line="$(grep -E "^[[:space:]]+$key: \[[a-z]" "$file")" || fail "no $key matrix in $file"
  [[ "$(printf '%s\n' "$line" | wc -l)" -eq 1 ]] || fail "more than one $key matrix in $file"
  printf '%s\n' "$line" | sed -E 's/^[^[]*\[([^]]*)\].*$/\1/; s/,[[:space:]]*/ /g'
}

extract_step() {
  awk -v step="$2" '
    /^      - / { inside = ($0 == "      - name: " step) }
    inside && script { sub(/^          /, ""); print }
    inside && $0 == "        run: |" { script = 1 }
  ' "$REPO_ROOT/.github/workflows/$1" > "$3"
  [[ -s "$3" ]] || fail "no step '$2' in $1"
}

# Check the actual race command for each matrix entry. The shared package
# and flag tests verify that the two handler parts are complementary.
test_race_workflow_runs_every_shard() {
  local dir="$TEST_ROOT/race" names name packages flags expected
  names="$(matrix_names "$REPO_ROOT/.github/workflows/go-race.yml" shard)"
  assert_eq "$RACE_SHARDS" "$names" "shards of go-race.yml"
  mkdir -p "$dir/scripts" "$dir/services/api"
  cp "$SCRIPT_UNDER_TEST" "$dir/scripts/go-test-shard.sh"
  cat > "$dir/scripts/test_db.sh" <<'EOF'
#!/usr/bin/env bash
[[ "$1" == run && "$2" == -- ]] || exit 1
shift 2
exec "$@"
EOF
  chmod +x "$dir/scripts/test_db.sh"
  extract_step go-race.yml "Run Go tests with the race detector" "$dir/step.sh"
  for name in $names; do
    : > "$dir/log"
    (cd "$dir" && PATH="$FAKE_BIN:$PATH" FAKE_GO_MODULE="$MODULE" FAKE_GO_PACKAGES="$PACKAGES" \
      FAKE_GO_TEST_LOG="$dir/log" TEST_DATABASE_URL=stub SHARD="$name" bash -e "$dir/step.sh") >/dev/null
    packages="$(shard "$name" | paste -sd' ' -)"
    flags="$(shard --test-flags "$name" | paste -sd' ' -)"
    expected="$name on stub: go test -race -timeout 50m -p 1 -count=1 ${flags:+$flags }$packages"
    assert_eq "$expected" "$(cat "$dir/log")" "race run of the shard $name"
  done

  # Without its packages or its flags a shard must not run any test.
  local failing
  for failing in packages flags; do
    cat > "$dir/scripts/go-test-shard.sh" <<EOF
#!/usr/bin/env bash
[[ "\$1" == --test-flags ]] && part=flags || part=packages
[[ "\$part" == "$failing" ]] && exit 3
echo "$MODULE/internal/handler"
EOF
    : > "$dir/log"
    if (cd "$dir" && PATH="$FAKE_BIN:$PATH" FAKE_GO_TEST_LOG="$dir/log" TEST_DATABASE_URL=stub \
      SHARD=handler-1 bash -e "$dir/step.sh") >/dev/null 2>&1; then
      fail "go-race.yml goes on after the shard script failed to print the $failing"
    fi
    assert_eq "" "$(cat "$dir/log")" "race run without the $failing of the shard"
  done
}

# Runs the step "Run Go tests" of the test workflow as it is written there,
# for the group $1, with stubs for go and for the test database helper.
# Prints what the step prints; the test runs are in $TEST_ROOT/step/log.
run_test_step() {
  local dir="$TEST_ROOT/step"
  rm -rf "$dir"
  mkdir -p "$dir/scripts" "$dir/services/api" "$dir/db-state"
  cp "$SCRIPT_UNDER_TEST" "$dir/scripts/go-test-shard.sh"
  cat > "$dir/scripts/test_db.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
instance="$SKADIA_TEST_DB_INSTANCE"
case "$1" in
  ensure)
    [[ "$#" -eq 1 ]] || exit 1
    echo "start $instance" >> "$FAKE_DB_STATE/provision.log"
    if [[ "$instance" == *-2 ]]; then
      [[ -f "$FAKE_DB_STATE/${instance%-*}-1.done" ]] || exit 1
    fi
    if [[ "$instance" == "${FAKE_FAILING_ENSURE:-}" || "${FAKE_FAILING_ENSURE:-}" == all ]]; then
      echo "failed $instance" >> "$FAKE_DB_STATE/provision.log"
      touch "$FAKE_DB_STATE/$instance.done"
      exit 1
    fi
    touch "$FAKE_DB_STATE/$instance.ready"
    echo "ready $instance" >> "$FAKE_DB_STATE/provision.log"
    touch "$FAKE_DB_STATE/$instance.done"
    ;;
  run)
    echo "$instance" >> "$FAKE_DB_STATE/run.log"
    [[ "$2" == -- ]] || exit 1
    # Both preparation attempts must be finished, and this instance must
    # be ready. Running a failed instance would implicitly retry it.
    [[ -f "$FAKE_DB_STATE/${instance%-*}-1.done" ]] || exit 1
    [[ -f "$FAKE_DB_STATE/${instance%-*}-2.done" ]] || exit 1
    [[ -f "$FAKE_DB_STATE/$instance.ready" ]] || exit 1
    shift 2
    TEST_DATABASE_URL="database $instance" exec "$@"
    ;;
  *) exit 1 ;;
esac
EOF
  chmod +x "$dir/scripts/test_db.sh"
  extract_step tests.yml "Run Go tests" "$dir/step.sh"
  : > "$dir/log"
  : > "$dir/db-state/run.log"
  (cd "$dir" && PATH="$FAKE_BIN:$PATH" FAKE_GO_MODULE="$MODULE" FAKE_GO_PACKAGES="$PACKAGES" \
    FAKE_GO_TEST_LOG="$dir/log" FAKE_DB_STATE="$dir/db-state" \
    GITHUB_ACTIONS="" GROUP="$1" RUNNER_TEMP="$dir" bash -e "$dir/step.sh")
}

# A shard missing from the workflows would silently drop its tests. The test
# workflow runs the two shards of a group in one job, each with its own
# database and with the flags of its part ahead of the packages.
test_workflows_run_every_shard() {
  local group name packages flags shards="" expected
  for group in $(matrix_names "$REPO_ROOT/.github/workflows/tests.yml" group); do
    run_test_step "$group" >/dev/null || fail "the test step fails for the group $group"
    for name in "$group-1" "$group-2"; do
      shards="$shards$name "
      packages="$(shard "$name" | paste -sd' ' -)"
      flags="$(shard --test-flags "$name" | paste -sd' ' -)"
      expected="$name on database $name: go test -p 1 -count=1 -cover -coverpkg=./... ${flags:+$flags }$packages -args -test.gocoverdir=$TEST_ROOT/step/go-coverage"
      assert_eq "$expected" "$(grep "^$name " "$TEST_ROOT/step/log")" "test run of the shard $name"
    done
    assert_eq 2 "$(wc -l < "$TEST_ROOT/step/log")" "number of test runs for the group $group"
  done
  assert_eq "$TEST_SHARDS" "${shards% }" "shards of tests.yml"
}

# Run the actual workflow step: schema preparation is ordered, while a
# rendezvous in the two go stubs proves that test workers still overlap.
test_step_prepares_databases_before_parallel_tests() {
  FAKE_PARALLEL_BARRIER=1 run_test_step database >/dev/null || fail "ordered preparation and parallel test workers"
  assert_eq "start database-1
ready database-1
start database-2
ready database-2" "$(cat "$TEST_ROOT/step/db-state/provision.log")" "ordered database preparation"
  assert_eq 2 "$(wc -l < "$TEST_ROOT/step/log")" "both parallel workers finished"
}

# A failed schema replay fails the job but the healthy shard still runs.
# The failed instance is not handed to run, which would retry its replay.
test_step_runs_healthy_shard_after_either_prepare_fails() {
  local failing other rc expected
  for failing in database-1 database-2; do
    other="database-$((3 - ${failing##*-}))"
    rc=0
    FAKE_FAILING_ENSURE="$failing" run_test_step database >/dev/null || rc=$?
    [[ "$rc" -ne 0 ]] || fail "the test step passes although $failing preparation failed"
    assert_eq "$other" "$(cat "$TEST_ROOT/step/db-state/run.log")" "only the healthy shard is handed to run"
    assert_eq "$other" "$(cut -d' ' -f1 "$TEST_ROOT/step/log")" "the healthy shard finishes after a failed preparation"
    if [[ "$failing" == database-1 ]]; then
      expected="start database-1
failed database-1
start database-2
ready database-2"
    else
      expected="start database-1
ready database-1
start database-2
failed database-2"
    fi
    assert_eq "$expected" "$(cat "$TEST_ROOT/step/db-state/provision.log")" "both preparations are attempted once in order"
  done
}

test_step_runs_no_shard_when_both_preparations_fail() {
  local rc=0
  FAKE_FAILING_ENSURE=all run_test_step database >/dev/null || rc=$?
  [[ "$rc" -ne 0 ]] || fail "the test step passes although both preparations failed"
  assert_eq 0 "$(wc -l < "$TEST_ROOT/step/db-state/run.log")" "no failed instance is handed to run"
  assert_eq 0 "$(wc -l < "$TEST_ROOT/step/log")" "no tests run with an unprepared database"
  assert_eq "start database-1
failed database-1
start database-2
failed database-2" "$(cat "$TEST_ROOT/step/db-state/provision.log")" "both failed preparations are attempted once"
}

# A failed shard fails the job, whichever of the two it is, and the other one
# still runs to its end.
test_step_fails_with_either_shard() {
  local failing other rc
  for failing in rest-1 rest-2; do
    other="rest-$((3 - ${failing#rest-}))"
    rc=0
    FAKE_FAILING_SHARD="$failing" run_test_step rest >/dev/null || rc=$?
    [[ "$rc" -ne 0 ]] || fail "the test step passes although $failing failed"
    assert_eq "$other" "$(cut -d' ' -f1 "$TEST_ROOT/step/log")" "finished shards after $failing failed"
  done
}

test_workflow_shards_are_known() {
  local name
  for name in $TEST_SHARDS $RACE_SHARDS; do
    shard "$name" >/dev/null || fail "the script rejects the shard $name"
  done
}

tests="$(declare -F | awk '$3 ~ /^test_/ { print $3 }')"
count=0
for t in $tests; do
  "$t"
  count=$((count + 1))
done
echo "go-test-shard: $count tests passed"

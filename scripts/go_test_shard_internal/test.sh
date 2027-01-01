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
TEST_SHARDS="handler-1 handler-2 account-modes-1 database-1 database-2 rest-3 account-modes-2 migrate-1 migrate-2 migrate-3 rest-1-other rest-2 server-takeover"
RACE_SHARDS="handler-1 handler-2 database rest-1 rest-2 rest-3 account-modes server-takeover"

MODULE="example.invalid/api"
PACKAGES="$MODULE/cmd/api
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
    if [[ -n "${FAKE_PARALLEL_BARRIER:-}" ]]; then
      touch "$FAKE_DB_STATE/$SHARD.started"
      for other in $FAKE_PARALLEL_BARRIER; do
        for ((attempt = 0; attempt < 500; attempt++)); do
          [[ ! -f "$FAKE_DB_STATE/$other.started" ]] || break
          sleep 0.01
        done
        [[ -f "$FAKE_DB_STATE/$other.started" ]] || {
          echo "go stub: the test worker of $other never started" >&2
          exit 1
        }
      done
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
  assert_partition "race shards cover every package once" handler-1 database rest-1 rest-2 rest-3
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
  assert_partition "test shards cover every package once" handler-1 database-1 rest-1 rest-2 rest-3
}

# The packages with a run time in the script go first, each to the part with
# less time so far; the others fill up the shorter parts. The packages here
# with a run time are internal/migrate and cmd/api.
test_rest_parts_follow_the_run_times() {
  assert_eq "$MODULE/internal/migrate" "$(shard rest-1)" "rest-1 packages"
  assert_eq "$MODULE/cmd/api" "$(shard rest-2)" "rest-2 packages"
  assert_eq "$MODULE/internal/alpha
$MODULE/internal/bravo
$MODULE/internal/zulu" "$(shard rest-3)" "rest-3 packages"
}

# Entries of the run time table: package and seconds per line.
rest_seconds() {
  sed -n "/^rest_seconds='$/,/^'$/p" "$SCRIPT_UNDER_TEST" | sed '1d;$d'
}

# The small fixture has only the migration package in rest-1. Add the
# weighted package names when exercising both halves of that shard.
weighted_shard_fixture() {
  { printf '%s\n' "$PACKAGES"; rest_seconds | sed -E "s|^([^ ]+) .*|$MODULE/\\1|"; } | sort -u
}

test_migration_shard_partition() {
  local fixture name
  fixture="$(weighted_shard_fixture)"
  local PACKAGES="$fixture"
  for name in migrate-1 migrate-2 migrate-3; do
    assert_eq "$MODULE/internal/migrate" "$(shard "$name")" "$name is one package"
  done
  assert_eq "$(shard rest-1 | sort)" "$(for name in migrate-1 rest-1-other; do shard "$name"; done | sort)" "migration and remaining packages exactly cover rest-1"
  assert_eq "$(shard --test-flags rest-1)" "$(shard --test-flags rest-1-other)" "rest-1-other retains rest-1 test flags"
  assert_partition "split test shards cover every package once" handler-1 database-1 migrate-1 rest-1-other rest-2 rest-3
}

# The three parts of the migration package. The first prefix extends the
# second, so every test name belongs to exactly one part. The parts do not
# skip the tests with a shard of their own, so none of those may be here.
test_flags_of_the_migrate_parts_are_complements() {
  local first second third
  first="$(shard --test-flags migrate-1 | paste -sd' ' -)"
  second="$(shard --test-flags migrate-2 | paste -sd' ' -)"
  third="$(shard --test-flags migrate-3 | paste -sd' ' -)"
  [[ "$first" =~ ^-run\ (\^Test[A-Za-z_]+)$ ]] || fail "migrate-1 does not select one prefix: $first"
  local inner="${BASH_REMATCH[1]}"
  [[ "$third" =~ ^-skip\ (\^Test[A-Za-z_]+)$ ]] || fail "migrate-3 does not skip one prefix: $third"
  local outer="${BASH_REMATCH[1]}"
  [[ "$inner" == "$outer"?* ]] || fail "the prefix of migrate-1 does not extend the one of migrate-3: $inner, $outer"
  assert_eq "-run $outer -skip $inner" "$second" "migrate-2 runs the tests between both prefixes"
  assert_eq "" "$(real_tests migrate | grep -xE "TestAccountModes|TestServerTakeover" || true)" "tests with a shard of their own in internal/migrate"
}

# A package that is new in the middle of the list does not move the packages
# with a run time.
test_new_package_keeps_the_long_packages_in_place() {
  local table name before after
  table="$(rest_seconds | sed -E "s|^([^ ]+) .*|$MODULE/\\1|" | sort)"
  for name in rest-1 rest-2 rest-3; do
    before="$(PACKAGES="$table" shard "$name")"
    after="$(PACKAGES="$(printf '%s\n%s\n' "$table" "$MODULE/internal/dawn" | sort)" shard "$name" | grep -vFx "$MODULE/internal/dawn")"
    [[ -n "$before" ]] || fail "no long packages in $name"
    assert_eq "$before" "$after" "long packages of $name after adding a package"
  done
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
  local out
  out="$(PATH="$FAKE_BIN:$PATH" FAKE_GO_FAIL=1 "$SCRIPT_UNDER_TEST" --test-flags database)"
  assert_eq "" "$out" "database prints no test flags"
}

# The tests with a shard of their own: each shard runs its test alone in the
# package, every rest shard skips exactly these tests, and each expression
# names one test function of the package.
test_single_test_shards_and_rest_are_complements() {
  local name own other names="" package
  for name in account-modes server-takeover; do
    mapfile -t own < <(PATH="$FAKE_BIN:$PATH" FAKE_GO_FAIL=1 "$SCRIPT_UNDER_TEST" --test-flags "$name")
    assert_eq "-run" "${own[0]}" "$name selects with -run"
    [[ "${own[1]}" =~ ^\^(Test[A-Za-z0-9]+)\$$ ]] || fail "the expression of $name does not name one test: ${own[1]}"
    names+="${names:+|}${BASH_REMATCH[1]}"
    package="$(shard "$name")"
    assert_eq "$MODULE/cmd/api" "$package" "$name packages"
    assert_eq 1 "$(cat "$REPO_ROOT/services/api/${package#"$MODULE/"}"/*_test.go | grep -cE "^func ${BASH_REMATCH[1]}\(")" \
      "test functions of $name in services/api/${package#"$MODULE/"}"
  done
  for name in rest-1 rest-2 rest-3; do
    mapfile -t other < <(PATH="$FAKE_BIN:$PATH" FAKE_GO_FAIL=1 "$SCRIPT_UNDER_TEST" --test-flags "$name")
    assert_eq "-skip ^($names)\$" "${other[*]}" "$name skips the tests with a shard of their own"
  done
  [[ "$(for name in rest-1 rest-2 rest-3; do shard "$name"; done | grep -cFx "$package")" -eq 1 ]] \
    || fail "no rest shard runs the other tests of $package"
}

# The two parts of account-modes carry the same expression on the subtests.
test_parts_of_account_modes_are_complements() {
  local expr name
  expr="$(shard --test-flags account-modes | sed -n 2p)"
  assert_eq "-run $expr/^[a-j]" "$(shard --test-flags account-modes-1 | paste -sd' ' -)" "account-modes-1 selects areas"
  assert_eq "-run $expr -skip $expr/^[a-j]" "$(shard --test-flags account-modes-2 | paste -sd' ' -)" "account-modes-2 runs the other areas"
  for name in account-modes-1 account-modes-2; do
    assert_eq "$(shard account-modes)" "$(shard "$name")" "$name packages"
  done
}

test_usage_errors() {
  local args rc
  for args in "" "nope" "handler-3" "migrate" "migrate-4" "rest-1-migrate" "rest-4" "account" "--test-flags" "--test-flags nope" "handler-1 database" \
    "--shards" "--shards nope" "--shards rest-1" "--shards rest database"; do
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

# The parts of the migration package are balanced by run time: a few tests of
# the account rules take as long as all others of a part. Here only an empty
# part is an error, as after renaming these tests.
test_no_migrate_part_is_empty() {
  local names inner outer
  names="$(real_tests migrate)"
  inner="$(shard --test-flags migrate-1 | sed -n 2p)"
  outer="$(shard --test-flags migrate-3 | sed -n 2p)"
  [[ "$(grep -cE "$inner" <<<"$names")" -ge 3 ]] || fail "migrate-1 runs hardly any test"
  [[ "$(grep -E "$outer" <<<"$names" | grep -cvE "$inner")" -ge 3 ]] || fail "migrate-2 runs hardly any test"
  [[ "$(grep -cvE "$outer" <<<"$names")" -ge 3 ]] || fail "migrate-3 runs hardly any test"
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
    # One replay at a time: every earlier attempt is finished.
    for started in "$FAKE_DB_STATE"/*.preparing; do
      [[ ! -e "$started" || -f "${started%.preparing}.done" ]] || exit 1
    done
    touch "$FAKE_DB_STATE/$instance.preparing"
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
    # All preparation attempts must be finished, and this instance must
    # be ready. Running a failed instance would implicitly retry it.
    for name in $FAKE_GROUP_SHARDS; do
      [[ -f "$FAKE_DB_STATE/$name.done" ]] || exit 1
    done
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
    FAKE_GROUP_SHARDS="$(shard --shards "$1" | paste -sd' ' -)" GITHUB_ACTIONS="" GROUP="$1" RUNNER_TEMP="$dir" bash -e "$dir/step.sh")
}

# A shard missing from the workflows would silently drop its tests. The test
# workflow runs the shards of a group in one job, each with its own
# database and with the flags of its part ahead of the packages. Only the
# takeover test has a longer time limit.
test_workflows_run_every_shard() {
  local group name names packages flags limit shards="" expected fixture
  fixture="$(weighted_shard_fixture)"
  local PACKAGES="$fixture"
  for group in $(matrix_names "$REPO_ROOT/.github/workflows/tests.yml" group); do
    run_test_step "$group" >/dev/null || fail "the test step fails for the group $group"
    names="$(shard --shards "$group")"
    for name in $names; do
      shards="$shards$name "
      packages="$(shard "$name" | paste -sd' ' -)"
      flags="$(shard --test-flags "$name" | paste -sd' ' -)"
      limit=""
      if [[ "$name" == server-takeover ]]; then limit="-timeout 18m "; fi
      expected="$name on database $name: go test -p 1 -count=1 $limit-cover -coverpkg=./... ${flags:+$flags }$packages -args -test.gocoverdir=$TEST_ROOT/step/go-coverage"
      assert_eq "$expected" "$(grep "^$name " "$TEST_ROOT/step/log")" "test run of the shard $name"
    done
    assert_eq "$(printf '%s\n' "$names" | wc -l)" "$(wc -l < "$TEST_ROOT/step/log")" "number of test runs for the group $group"
  done
  assert_eq "$TEST_SHARDS" "${shards% }" "shards of tests.yml"
  assert_eq "migrate-1 migrate-2 migrate-3" "$(shard --shards migrate | paste -sd' ' -)" "migrate runner has the migration shards only"
}

# Run the actual workflow step: schema preparation is ordered, while a
# rendezvous in the go stubs proves that all test workers still overlap.
test_step_prepares_databases_before_parallel_tests() {
  FAKE_PARALLEL_BARRIER="database-1 database-2 rest-3 account-modes-2" run_test_step database >/dev/null \
    || fail "ordered preparation and parallel test workers"
  assert_eq "start database-1
ready database-1
start database-2
ready database-2
start rest-3
ready rest-3
start account-modes-2
ready account-modes-2" "$(cat "$TEST_ROOT/step/db-state/provision.log")" "ordered database preparation"
  assert_eq 4 "$(wc -l < "$TEST_ROOT/step/log")" "all parallel workers finished"
}

# A failed schema replay fails the job but the healthy shards still run.
# The failed instance is not handed to run, which would retry its replay.
test_step_runs_healthy_shards_after_one_prepare_fails() {
  local failing name rc others expected
  for failing in database-1 database-2 rest-3 account-modes-2; do
    others=""
    expected=""
    for name in database-1 database-2 rest-3 account-modes-2; do
      if [[ "$name" == "$failing" ]]; then
        expected+="start $name"$'\n'"failed $name"$'\n'
      else
        expected+="start $name"$'\n'"ready $name"$'\n'
        others+="$name"$'\n'
      fi
    done
    others="$(printf '%s' "$others" | sort)"
    rc=0
    FAKE_FAILING_ENSURE="$failing" run_test_step database >/dev/null || rc=$?
    [[ "$rc" -ne 0 ]] || fail "the test step passes although $failing preparation failed"
    assert_eq "$others" "$(sort "$TEST_ROOT/step/db-state/run.log")" "only the healthy shards are handed to run"
    assert_eq "$others" "$(cut -d' ' -f1 "$TEST_ROOT/step/log" | sort)" "the healthy shards finish after a failed preparation"
    assert_eq "${expected%$'\n'}" "$(cat "$TEST_ROOT/step/db-state/provision.log")" "all preparations are attempted once in order"
  done
}

test_step_runs_no_shard_when_all_preparations_fail() {
  local rc=0
  FAKE_FAILING_ENSURE=all run_test_step database >/dev/null || rc=$?
  [[ "$rc" -ne 0 ]] || fail "the test step passes although all preparations failed"
  assert_eq 0 "$(wc -l < "$TEST_ROOT/step/db-state/run.log")" "no failed instance is handed to run"
  assert_eq 0 "$(wc -l < "$TEST_ROOT/step/log")" "no tests run with an unprepared database"
  assert_eq "start database-1
failed database-1
start database-2
failed database-2
start rest-3
failed rest-3
start account-modes-2
failed account-modes-2" "$(cat "$TEST_ROOT/step/db-state/provision.log")" "all failed preparations are attempted once"
}

# A failed shard fails the job, whichever it is, and the others still run to
# their end.
test_step_fails_with_any_shard() {
  local group names failing rc fixture
  fixture="$(weighted_shard_fixture)"
  local PACKAGES="$fixture"
  for group in database migrate rest; do
    names="$(shard --shards "$group")"
    for failing in $names; do
      rc=0
      FAKE_FAILING_SHARD="$failing" run_test_step "$group" >/dev/null || rc=$?
      [[ "$rc" -ne 0 ]] || fail "the test step passes although $failing failed"
      assert_eq "$(printf '%s\n' "$names" | grep -vFx "$failing" | sort)" "$(cut -d' ' -f1 "$TEST_ROOT/step/log" | sort)" \
        "finished shards after $failing failed"
    done
  done
}

# The compile step builds the packages of every shard of the group, and
# stops when the shard script fails.
test_compile_step_covers_every_shard() {
  local dir="$TEST_ROOT/compile" group name expected fixture
  fixture="$(weighted_shard_fixture)"
  local PACKAGES="$fixture"
  mkdir -p "$dir/scripts" "$dir/services/api"
  cp "$SCRIPT_UNDER_TEST" "$dir/scripts/go-test-shard.sh"
  extract_step tests.yml "Compile the test binaries" "$dir/step.sh"
  for group in $(matrix_names "$REPO_ROOT/.github/workflows/tests.yml" group); do
    : > "$dir/log"
    (cd "$dir" && PATH="$FAKE_BIN:$PATH" FAKE_GO_MODULE="$MODULE" FAKE_GO_PACKAGES="$PACKAGES" \
      FAKE_GO_TEST_LOG="$dir/log" SHARD=compile TEST_DATABASE_URL=none GROUP="$group" bash -e "$dir/step.sh") >/dev/null
    expected="$(for name in $(shard --shards "$group"); do shard "$name"; done | sort -u | paste -sd' ' -)"
    assert_eq "compile on none: go test -exec /bin/true -cover -coverpkg=./... $expected" "$(cat "$dir/log")" "compiled packages of the group $group"
  done

  # Only the shard script fails here, go would work.
  local failing
  for failing in shards packages; do
    cat > "$dir/scripts/go-test-shard.sh" <<EOF
#!/usr/bin/env bash
[[ "\$1" == --shards ]] && part=shards || part=packages
[[ "\$part" == "$failing" ]] && exit 3
[[ "\$part" == shards ]] && echo rest-1 || echo "$MODULE/internal/alpha"
EOF
    : > "$dir/log"
    if (cd "$dir" && PATH="$FAKE_BIN:$PATH" FAKE_GO_TEST_LOG="$dir/log" SHARD=compile TEST_DATABASE_URL=none \
      GROUP=rest bash -e "$dir/step.sh") >/dev/null 2>&1; then
      fail "the compile step goes on after the shard script failed to print the $failing"
    fi
    assert_eq "" "$(cat "$dir/log")" "compile run without the $failing"
  done
}

# A condition on a group that no job has would silently drop the check.
test_restart_check_runs_in_one_group() {
  local file="$REPO_ROOT/.github/workflows/tests.yml" group
  group="$(awk '
    /^      - / { inside = ($0 == "      - name: Verify account reads across a normal API restart") }
    inside && /^        if: / { print }
  ' "$file" | sed -nE "s/^ +if: \\$\\{\\{ matrix\\.group == '([a-z]+)' \\}\\}$/\\1/p")"
  [[ -n "$group" ]] || fail "the API restart check is not tied to one group"
  [[ " $(matrix_names "$file" group) " == *" $group "* ]] || fail "the API restart check names the unknown group $group"
}

# Jobs that run a rest shard install the tools of the map import tests and
# make a missing tool an error: the packages move between these shards.
test_rest_shards_have_the_osm_tools() {
  local group file="$REPO_ROOT/.github/workflows/tests.yml" has
  assert_eq 1 "$(grep -cF "if: \${{ matrix.group != 'handler' }}" "$file")" "condition of the tool installation"
  assert_eq 1 "$(grep -cF "SKADIA_REQUIRE_OSM_TOOLS: \${{ matrix.group != 'handler' && '1' || '0' }}" "$file")" "condition of the required tools"
  for group in $(matrix_names "$file" group); do
    has="$(shard --shards "$group" | grep -c '^rest-' || true)"
    if [[ "$group" == handler ]]; then
      assert_eq 0 "$has" "rest shards in the group without the tools"
    fi
  done
}

test_workflow_shards_are_known() {
  local name fixture
  fixture="$(weighted_shard_fixture)"
  local PACKAGES="$fixture"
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

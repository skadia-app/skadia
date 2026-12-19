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
RACE_SHARDS="handler database rest-1 rest-2"

MODULE="example.invalid/api"
PACKAGES="$MODULE/cmd/server
$MODULE/internal/alpha
$MODULE/internal/bravo
$MODULE/internal/database
$MODULE/internal/handler
$MODULE/internal/migrate
$MODULE/internal/migrate/migrations
$MODULE/internal/zulu"

# go stub: answers the two calls of the script, fails on request or on any
# other call.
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
  assert_eq "$MODULE/internal/handler" "$(shard handler)" "handler packages"
  assert_eq "$MODULE/internal/database" "$(shard database)" "database packages"
  assert_partition "race shards cover every package once" handler database rest-1 rest-2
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

test_rest_halves_alternate() {
  assert_eq "$MODULE/cmd/server
$MODULE/internal/bravo
$MODULE/internal/zulu" "$(shard rest-1)" "rest-1 packages"
  assert_eq "$MODULE/internal/alpha
$MODULE/internal/migrate" "$(shard rest-2)" "rest-2 packages"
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
  for name in handler database rest-1 rest-2; do
    out="$(PATH="$FAKE_BIN:$PATH" FAKE_GO_FAIL=1 "$SCRIPT_UNDER_TEST" --test-flags "$name")"
    assert_eq "" "$out" "$name prints no test flags"
  done
}

test_usage_errors() {
  local args rc
  for args in "" "nope" "handler-3" "--test-flags" "--test-flags nope" "handler database"; do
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

# The test workflow hands the flags of the part to the run of the tests,
# ahead of the packages; the race detector runs whole packages.
# shellcheck disable=SC2016 # the patterns are the literal text of the workflow
test_workflows_pass_the_selection() {
  local tests="$REPO_ROOT/.github/workflows/tests.yml" race="$REPO_ROOT/.github/workflows/go-race.yml"
  grep -qF 'flags="$(scripts/go-test-shard.sh --test-flags "$SHARD")"' "$tests" \
    || fail "tests.yml does not read the test flags of the shard"
  grep -qF 'mapfile -t select <<<"$flags"' "$tests" || fail "tests.yml does not keep the test flags"
  grep -qE '^ +go test -p 1 -count=1 "\$\{cover\[@\]\}" "\$\{select\[@\]\}" "\$\{pkgs\[@\]\}" -args ' "$tests" \
    || fail "tests.yml does not pass the test flags to the test run"
  [[ "$(grep -c 'go test -p 1 ' "$tests")" -eq 1 ]] || fail "tests.yml has more than one shard test run"
  if grep -qF -- '--test-flags' "$race"; then
    fail "go-race.yml must run whole packages"
  fi
}

# The shard list of a matrix in a workflow file, space separated.
matrix_shards() {
  local file="$1" line
  line="$(grep -E '^[[:space:]]+shard: \[[a-z]' "$file")" || fail "no shard matrix in $file"
  [[ "$(printf '%s\n' "$line" | wc -l)" -eq 1 ]] || fail "more than one shard matrix in $file"
  printf '%s\n' "$line" | sed -E 's/^[^[]*\[([^]]*)\].*$/\1/; s/,[[:space:]]*/ /g'
}

# A part missing from the matrix would silently drop its tests.
test_workflows_run_every_shard() {
  assert_eq "$TEST_SHARDS" "$(matrix_shards "$REPO_ROOT/.github/workflows/tests.yml")" \
    "shards of tests.yml"
  assert_eq "$RACE_SHARDS" "$(matrix_shards "$REPO_ROOT/.github/workflows/go-race.yml")" \
    "shards of go-race.yml"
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

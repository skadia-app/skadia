#!/usr/bin/env bash
# Checks with the Go toolchain on PATH that the two parts of a split package
# (scripts/go-test-shard.sh --test-flags) run every test exactly once between
# them, and so do the shard of a single test and the shard with the rest of
# its package. Builds a throwaway package whose test names cover every first
# letter and runs it once per part with the flags the script prints. Needs
# Go and no database.
set -euo pipefail

# sort and comm must agree on the order, whatever the locale is.
export LC_ALL=C

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd -P)"
SCRIPT_UNDER_TEST="${SCRIPT_UNDER_TEST:-$REPO_ROOT/scripts/go-test-shard.sh}"
TEST_ROOT="$(mktemp -d)"
trap 'rm -rf -- "$TEST_ROOT"' EXIT

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

single="$("$SCRIPT_UNDER_TEST" --test-flags account-modes | sed -n 2p)"
single="${single#^}"
single="${single%\$}"
[[ "$single" =~ ^Test[A-Za-z0-9]+$ ]] || fail "account-modes names no single test: $single"

cat > "$TEST_ROOT/go.mod" <<'MOD'
module example.invalid/selection

go 1.21
MOD

{
  cat <<'GO'
package selection

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

// Subtests named like tests of the other part: they run with their parent.
func TestAaSubtests(t *testing.T) { t.Run("TestZulu", func(t *testing.T) {}) }
func TestZzSubtests(t *testing.T) { t.Run("TestAlpha", func(t *testing.T) {}) }

func Test_underscore(t *testing.T) {}
func Test9digit(t *testing.T)      {}

func Example() {
	fmt.Println("x")
	// Output: x
}

func FuzzSeed(f *testing.F) {
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) {})
}
GO
  for letter in {A..Z}; do
    printf 'func Test%sletter(t *testing.T) {}\n' "$letter"
  done
  # The test with a shard of its own, and one whose name only starts like it.
  printf 'func %s(t *testing.T) {}\nfunc %sMore(t *testing.T) {}\n' "$single" "$single"
} > "$TEST_ROOT/selection_test.go"

# Names of everything a run started, subtests included, sorted.
started() {
  (cd "$TEST_ROOT" && go test -count=1 -v "$@" .) | sed -nE 's/^=== RUN +([^ ]+)$/\1/p' | sort
}

all="$(started)"
[[ "$(printf '%s\n' "$all" | wc -l)" -ge 35 ]] || fail "the sample package ran too few tests: $all"

for pkg in handler database single; do
  parts=("$pkg-1" "$pkg-2")
  if [[ "$pkg" == single ]]; then parts=(account-modes rest-1); fi
  mapfile -t first < <("$SCRIPT_UNDER_TEST" --test-flags "${parts[0]}")
  mapfile -t second < <("$SCRIPT_UNDER_TEST" --test-flags "${parts[1]}")
  [[ "${#first[@]}" -eq 2 && "${#second[@]}" -eq 2 ]] || fail "$pkg: each part needs two flags"
  part1="$(started "${first[@]}")"
  part2="$(started "${second[@]}")"
  [[ -n "$part1" ]] || fail "${parts[0]} ran nothing (${first[*]})"
  [[ -n "$part2" ]] || fail "${parts[1]} ran nothing (${second[*]})"
  both="$(comm -12 <(printf '%s\n' "$part1") <(printf '%s\n' "$part2"))"
  [[ -z "$both" ]] || fail "$pkg: ran in both parts: $both"
  union="$(printf '%s\n%s\n' "$part1" "$part2" | sort)"
  if [[ "$union" != "$all" ]]; then
    diff <(printf '%s\n' "$all") <(printf '%s\n' "$union") >&2 || true
    fail "$pkg: the two parts together do not run every test once (${first[*]} / ${second[*]})"
  fi
  if [[ "$pkg" == single ]]; then
    [[ "$part1" == "$single" ]] || fail "account-modes ran something else than $single: $part1"
  else
    # A subtest follows its parent, whatever its own name.
    grep -qxF "TestAaSubtests/TestZulu" <<<"$part1" || fail "$pkg-1 did not run the subtest of its test"
    grep -qxF "TestZzSubtests/TestAlpha" <<<"$part2" || fail "$pkg-2 did not run the subtest of its test"
  fi
  echo "$pkg: $(printf '%s\n' "$part1" | wc -l) + $(printf '%s\n' "$part2" | wc -l) of $(printf '%s\n' "$all" | wc -l) started names"
done
echo "go-test-shard selection: passed"

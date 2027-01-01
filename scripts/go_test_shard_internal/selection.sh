#!/usr/bin/env bash
# Checks with the Go toolchain on PATH that the parts of a split package
# (scripts/go-test-shard.sh --test-flags) run every test exactly once between
# them, and so do the shards of a single test and the shard with the rest of
# their package. The two parts of account-modes share its subtests. Builds a
# throwaway package whose test names cover every first letter and runs it once
# per part with the flags the script prints. Needs Go and no database.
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

singles=()
for shard in account-modes server-takeover; do
  single="$("$SCRIPT_UNDER_TEST" --test-flags "$shard" | sed -n 2p)"
  single="${single#^}"
  single="${single%\$}"
  [[ "$single" =~ ^Test[A-Za-z0-9]+$ ]] || fail "$shard names no single test: $single"
  singles+=("$single")
done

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

// Names around the prefixes that split the migration package.
func TestMigration(t *testing.T)                     {}
func TestMigration_Other(t *testing.T)               { t.Run("TestMigration_AccountRules", func(t *testing.T) {}) }
func TestMigration_AccountRule(t *testing.T)         {}
func TestMigration_AccountRules(t *testing.T)        { t.Run("TestZulu", func(t *testing.T) {}) }
func TestMigration_AccountRules_Upgrade(t *testing.T) {}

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
  # The tests with a shard of their own, and one each whose name only starts like it.
  # Their subtests start with every letter and have subtests of their own.
  for single in "${singles[@]}"; do
    cat <<GO
func ${single}More(t *testing.T) {}
func ${single}(t *testing.T) {
	for area := 'a'; area <= 'z'; area++ {
		t.Run(string(area)+"rea", func(t *testing.T) {
			t.Run("zulu", func(t *testing.T) {})
			t.Run("alpha", func(t *testing.T) {})
		})
	}
}
GO
  done
} > "$TEST_ROOT/selection_test.go"

# Names of everything a run started, subtests included, sorted.
started() {
  (cd "$TEST_ROOT" && go test -count=1 -v "$@" .) | sed -nE 's/^=== RUN +([^ ]+)$/\1/p' | sort
}

all="$(started)"
[[ "$(printf '%s\n' "$all" | wc -l)" -ge 35 ]] || fail "the sample package ran too few tests: $all"

for pkg in handler database migrate single; do
  parts=("$pkg-1" "$pkg-2")
  if [[ "$pkg" == migrate ]]; then parts+=("$pkg-3"); fi
  if [[ "$pkg" == single ]]; then parts=(account-modes server-takeover rest-1); fi
  union="" counts=""
  for i in "${!parts[@]}"; do
    mapfile -t flags < <("$SCRIPT_UNDER_TEST" --test-flags "${parts[i]}")
    wanted=2
    if [[ "${parts[i]}" == migrate-2 ]]; then wanted=4; fi
    [[ "${#flags[@]}" -eq "$wanted" ]] || fail "${parts[i]}: needs $wanted arguments"
    part="$(started "${flags[@]}")"
    [[ -n "$part" ]] || fail "${parts[i]} ran nothing (${flags[*]})"
    if [[ "$pkg" == single && -n "${singles[i]:-}" ]]; then
      ! grep -qvE "^${singles[i]}(/|$)" <<<"$part" || fail "${parts[i]} ran something else than ${singles[i]}: $part"
    fi
    # A subtest follows its parent, whatever its own name.
    case "${parts[i]}" in
      handler-1 | database-1) grep -qxF "TestAaSubtests/TestZulu" <<<"$part" || fail "${parts[i]} did not run the subtest of its test" ;;
      migrate-1) grep -qxF "TestMigration_AccountRules/TestZulu" <<<"$part" || fail "${parts[i]} did not run the subtest of its test" ;;
      migrate-2) grep -qxF "TestMigration_Other/TestMigration_AccountRules" <<<"$part" || fail "${parts[i]} did not run the subtest of its test" ;;
      handler-2 | database-2) grep -qxF "TestZzSubtests/TestAlpha" <<<"$part" || fail "${parts[i]} did not run the subtest of its test" ;;
    esac
    union+="$part"$'\n'
    counts+="${counts:+ + }$(wc -l <<<"$part")"
  done
  # A name that ran in two parts is twice in the union.
  union="$(printf '%s' "$union" | sort)"
  if [[ "$union" != "$all" ]]; then
    diff <(printf '%s\n' "$all") <(printf '%s\n' "$union") >&2 || true
    fail "$pkg: the parts together do not run every test once"
  fi
  echo "$pkg: $counts of $(wc -l <<<"$all") started names"
done

# The test itself starts in both of its parts, each subtest in one of them.
areas=""
for part in account-modes-1 account-modes-2; do
  mapfile -t flags < <("$SCRIPT_UNDER_TEST" --test-flags "$part")
  names="$(started "${flags[@]}" | grep -vxF "${singles[0]}")" || fail "$part ran no subtest of ${singles[0]}"
  areas+="$names"$'\n'
done
[[ "$(printf '%s' "$areas" | sort)" == "$(grep "^${singles[0]}/" <<<"$all")" ]] || fail "the parts of account-modes do not run every subtest once"
echo "go-test-shard selection: passed"

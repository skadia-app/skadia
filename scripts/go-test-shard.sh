#!/usr/bin/env bash
#
# Prints the Go packages of one CI test shard, one per line, or with
# --test-flags the go test flags that select the shard's tests within those
# packages, one argument per line (nothing for a shard that runs all tests
# of its packages).
#
# Usage: scripts/go-test-shard.sh [--test-flags] <shard>
#
# Shards of the test workflow, two in each job:
#   handler-1 handler-2 database-1 database-2 rest-1 rest-2
# Shards of the race detector workflow:
#   handler database rest-1 rest-2
#
# handler and database are the two longest packages. The race detector
# runs each as one shard. The test workflow runs each in two parts, split
# by one regular expression on the test name: part 1 runs the tests that
# match it (-run), part 2 those that do not (-skip). A test matches or it
# does not, so every test runs in exactly one part, also one added later,
# and it changes its part only when it is renamed.
#
# The other packages are split in two halves by their position in
# `go list`. The migrations package is left out: it has its own job.
# Every package of services/api except that one lands in exactly one shard
# of each workflow.

set -euo pipefail

# Tests of the package matching the expression run in part 1. The
# handler expression halves the run time of the package, whose slowest
# tests start with V; the database expression halves the number of tests.
# Change them when the run times of the two parts drift apart.
handler_split='^Test[A-FV]'
database_split='^Test[A-K]'

usage() {
    echo "usage: $0 [--test-flags] <handler[-1|-2]|database[-1|-2]|rest-1|rest-2>" >&2
    exit 2
}

test_flags=0
if [ "${1:-}" = "--test-flags" ]; then
    test_flags=1
    shift
fi
[ "$#" -eq 1 ] || usage
shard="$1"

select=()
case "$shard" in
    handler | database | rest-1 | rest-2) packages="$shard" ;;
    handler-1)
        packages=handler
        select=(-run "$handler_split")
        ;;
    handler-2)
        packages=handler
        select=(-skip "$handler_split")
        ;;
    database-1)
        packages=database
        select=(-run "$database_split")
        ;;
    database-2)
        packages=database
        select=(-skip "$database_split")
        ;;
    *) usage ;;
esac

if [ "$test_flags" -eq 1 ]; then
    if [ "${#select[@]}" -gt 0 ]; then
        printf '%s\n' "${select[@]}"
    fi
    exit 0
fi

cd "$(dirname "$0")/../services/api"
internal="$(go list -m)/internal"
# Assigned first, so a failing `go list` stops the script.
list="$(go list ./...)"

rest=0
count=0
while IFS= read -r pkg; do
    case "$pkg" in
        "$internal/migrate/migrations") continue ;;
        "$internal/handler") group=handler ;;
        "$internal/database") group=database ;;
        *)
            group="rest-$((rest % 2 + 1))"
            rest=$((rest + 1))
            ;;
    esac
    if [ "$group" = "$packages" ]; then
        printf '%s\n' "$pkg"
        count=$((count + 1))
    fi
done <<<"$list"

if [ "$count" -eq 0 ]; then
    if [ -n "${GITHUB_ACTIONS:-}" ]; then
        echo "::error::go-test-shard: no packages for shard $shard"
    fi
    echo "go-test-shard: no packages for shard $shard" >&2
    exit 1
fi

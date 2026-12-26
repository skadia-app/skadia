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
# The other packages are split in two halves of about the same run time:
# the packages listed in rest_seconds first, longest first, then all others,
# each to the half with less time so far. A new or removed package without an
# entry moves only packages that take no time worth mentioning. The
# migrations package is left out: it has its own job.
# Every package of services/api except that one lands in exactly one shard
# of each workflow.

set -euo pipefail

# Tests of the package matching the expression run in part 1. The
# handler expression halves the run time of the package, whose slowest
# tests start with F and S; the database expression halves the number of
# tests.
# Change them when the run times of the two parts drift apart.
handler_split='^Test[A-FTV]'
database_split='^Test[A-K]'

# Seconds in the test workflow of the other packages that take five or more,
# longest first. A package without an entry counts as one second. Update the
# numbers when the run times of the two halves drift apart.
rest_seconds='
internal/importer 155
internal/strava 67
internal/dataimport 42
cmd/api 40
internal/garmin 36
internal/osm 34
internal/agent/eval 33
internal/auth 21
internal/agent/tools 20
internal/enrichment 19
internal/migrate 18
internal/geodata 17
internal/agent/llmstate 16
internal/shadowfs 16
internal/enrichment/geocoding 15
internal/tasks 15
internal/workshop 15
internal/valuecheck 8
internal/automation 7
'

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
module="$(go list -m)"
# Assigned first, so a failing `go list` stops the script.
list="$(go list ./...)"

rest=()
selected=()
while IFS= read -r pkg; do
    case "$pkg" in
        "$module/internal/migrate/migrations") ;;
        "$module/internal/handler")
            if [ "$packages" = handler ]; then selected+=("$pkg"); fi
            ;;
        "$module/internal/database")
            if [ "$packages" = database ]; then selected+=("$pkg"); fi
            ;;
        *) rest+=("$pkg") ;;
    esac
done <<<"$list"

# Sets half[<package>] to 1 or 2 for every package in rest.
declare -A half=()
split_rest() {
    local pkg name seconds total1=0 total2=0
    local -A present=()
    for pkg in "${rest[@]}"; do present["$pkg"]=1; done
    assign() {
        if [ "$total1" -le "$total2" ]; then
            half["$1"]=1
            total1=$((total1 + $2))
        else
            half["$1"]=2
            total2=$((total2 + $2))
        fi
    }
    while read -r name seconds; do
        if [ -n "$name" ] && [ -n "${present["$module/$name"]:-}" ]; then
            assign "$module/$name" "$seconds"
        fi
    done <<<"$rest_seconds"
    for pkg in "${rest[@]}"; do
        if [ -z "${half["$pkg"]:-}" ]; then assign "$pkg" 1; fi
    done
}

case "$packages" in
    rest-*)
        split_rest
        for pkg in "${rest[@]}"; do
            if [ "rest-${half["$pkg"]}" = "$packages" ]; then selected+=("$pkg"); fi
        done
        ;;
esac

if [ "${#selected[@]}" -eq 0 ]; then
    if [ -n "${GITHUB_ACTIONS:-}" ]; then
        echo "::error::go-test-shard: no packages for shard $shard"
    fi
    echo "go-test-shard: no packages for shard $shard" >&2
    exit 1
fi
printf '%s\n' "${selected[@]}"

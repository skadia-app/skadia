#!/usr/bin/env bash
#
# Prints the Go packages of one CI test shard, one per line, or with
# --test-flags the go test flags that select the shard's tests within those
# packages, one argument per line (nothing for a shard that runs all tests
# of its packages).
#
# Usage: scripts/go-test-shard.sh [--test-flags] <shard>
#        scripts/go-test-shard.sh --shards <group>
#
# --shards prints the shards that one job of the test workflow runs side by
# side, one per line. The groups and their shards:
#   handler   handler-1 handler-2 account-modes-1
#   database  database-1 database-2 rest-3 account-modes-2
#   migrate   migrate-1 migrate-2 migrate-3
#   rest      rest-1-other rest-2 server-takeover
# Shards of the race detector workflow, one in each job:
#   handler-1 handler-2 database rest-1 rest-2 rest-3 account-modes
#   server-takeover
#
# Both workflows split handler. Only the test workflow splits database,
# internal/migrate and account-modes.
# Each split uses one expression on the test name: part 1 runs the tests that
# match it (-run), part 2 those that do not (-skip). A test matches or it
# does not, so every test runs in exactly one part, also one added later,
# and it changes its part only when it is renamed. internal/migrate has three
# parts: the tests with the longer prefix, the others with the shorter one,
# and the rest.
#
# The other packages are split in three parts of about the same run time:
# the packages listed in rest_seconds first, longest first, then all others,
# each to the part with less time so far. A new or removed package without an
# entry moves only packages that take no time worth mentioning. The
# migrations package is left out: it has its own job. The test workflow
# runs internal/migrate separately from the other packages of rest-1,
# while the race workflow keeps rest-1 intact. The tests of that package keep
# one processor each busy for minutes, so its parts run side by side.
#
# account-modes and server-takeover each run one test of cmd/api alone: the
# comparison of the account modes and the takeover between two servers. Both
# start several servers and take minutes. The rest shards skip these tests in
# their packages. The two parts of account-modes share the areas, which are
# the subtests of its test, by their first letter, and a new area falls into
# one of them. Only the undivided run notices a mask that no area uses.
# Every test in services/api outside the migrations package lands in exactly
# one shard of each workflow.

set -euo pipefail

# Tests of the package matching the expression run in part 1. The
# handler expression balances the test workflow, whose slowest handler
# tests start with F and S; the database expression halves the number of
# tests.
# Change them when the run times of the two parts drift apart.
handler_split='^Test[A-FTV]'
database_split='^Test[A-K]'
# Three parts of similar length: the tests of the account rules, the other
# tests named TestMigration_, and all others.
migrate_rules='^TestMigration_AccountRules'
migrate_tests='^TestMigration_'

# The tests with a shard of their own and their package.
modes_test=TestAccountModes
takeover_test=TestServerTakeover
single_package=cmd/api
modes_split="^$modes_test\$/^[a-j]"

# Seconds in the test workflow of the other packages that take five or more,
# longest first. A package without an entry counts as one second. Update the
# numbers when the run times of the three parts drift apart.
rest_seconds='
internal/migrate 163
internal/osm 160
internal/importer 120
cmd/api 110
internal/strava 50
internal/shadowfs 44
internal/agent/eval 38
internal/geodata 34
internal/dataimport 29
internal/garmin 28
internal/agent/tools 26
internal/auth 20
internal/agent/llmstate 15
internal/enrichment 15
internal/enrichment/geocoding 15
internal/tasks 13
internal/workshop 13
internal/komoot 7
internal/automation 6
internal/valuecheck 6
'

usage() {
    echo "usage: $0 [--test-flags] <handler-1|handler-2|database[-1|-2]|migrate-1|migrate-2|migrate-3|rest-1|rest-1-other|rest-2|rest-3|account-modes[-1|-2]|server-takeover>" >&2
    echo "       $0 --shards <handler|database|migrate|rest>" >&2
    exit 2
}

if [ "${1:-}" = "--shards" ]; then
    [ "$#" -eq 2 ] || usage
    case "$2" in
        # The two jobs with the shortest tests also share account-modes.
        handler) printf '%s\n' handler-1 handler-2 account-modes-1 ;;
        # The database tests are short enough for a third shard next to them.
        database) printf '%s\n' database-1 database-2 rest-3 account-modes-2 ;;
        # Keep the slow migration package on its own runner.
        migrate) printf '%s\n' migrate-1 migrate-2 migrate-3 ;;
        rest) printf '%s\n' rest-1-other rest-2 server-takeover ;;
        *) usage ;;
    esac
    exit 0
fi

test_flags=0
if [ "${1:-}" = "--test-flags" ]; then
    test_flags=1
    shift
fi
[ "$#" -eq 1 ] || usage
shard="$1"

select=()
case "$shard" in
    database) packages=database ;;
    rest-1 | rest-1-other | rest-2 | rest-3)
        packages="$shard"
        if [ "$shard" = rest-1-other ]; then packages="rest-1"; fi
        select=(-skip "^($modes_test|$takeover_test)\$")
        ;;
    account-modes)
        packages=single
        select=(-run "^$modes_test\$")
        ;;
    account-modes-1)
        packages=single
        select=(-run "$modes_split")
        ;;
    account-modes-2)
        packages=single
        select=(-run "^$modes_test\$" -skip "$modes_split")
        ;;
    server-takeover)
        packages=single
        select=(-run "^$takeover_test\$")
        ;;
    migrate-1)
        packages=migrate
        select=(-run "$migrate_rules")
        ;;
    migrate-2)
        packages=migrate
        select=(-run "$migrate_tests" -skip "$migrate_rules")
        ;;
    migrate-3)
        packages=migrate
        select=(-skip "$migrate_tests")
        ;;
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
        *)
            rest+=("$pkg")
            if [ "$packages" = single ] && [ "$pkg" = "$module/$single_package" ]; then selected+=("$pkg"); fi
            if [ "$packages" = migrate ] && [ "$pkg" = "$module/internal/migrate" ]; then selected+=("$pkg"); fi
            ;;
    esac
done <<<"$list"

# Sets part[<package>] to 1, 2 or 3 for every package in rest.
declare -A part=()
split_rest() {
    local pkg name seconds
    local -a total=(0 0 0)
    local -A present=()
    for pkg in "${rest[@]}"; do present["$pkg"]=1; done
    assign() {
        local i least=0
        for i in 1 2; do
            if [ "${total[i]}" -lt "${total[least]}" ]; then least="$i"; fi
        done
        part["$1"]=$((least + 1))
        total[least]=$((total[least] + $2))
    }
    while read -r name seconds; do
        if [ -n "$name" ] && [ -n "${present["$module/$name"]:-}" ]; then
            assign "$module/$name" "$seconds"
        fi
    done <<<"$rest_seconds"
    for pkg in "${rest[@]}"; do
        if [ -z "${part["$pkg"]:-}" ]; then assign "$pkg" 1; fi
    done
}

case "$packages" in
    rest-*)
        split_rest
        for pkg in "${rest[@]}"; do
            if [ "rest-${part["$pkg"]}" = "$packages" ]; then
                if [ "$shard" = rest-1-other ] && [ "$pkg" = "$module/internal/migrate" ]; then continue; fi
                selected+=("$pkg")
            fi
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

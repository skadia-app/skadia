#!/usr/bin/env bash
#
# Prints the Go packages of one CI test shard, one per line.
#
# Usage: scripts/go-test-shard.sh <handler|database|rest-1|rest-2>
#
# handler and database are the two longest packages and get a shard each;
# the other packages are split in two halves by their position in
# `go list`. The migrations package is left out: it has its own job.
# Every package of services/api except that one lands in exactly one shard.

set -euo pipefail

shard="${1:-}"
case "$shard" in
    handler | database | rest-1 | rest-2) ;;
    *)
        echo "usage: $0 <handler|database|rest-1|rest-2>" >&2
        exit 2
        ;;
esac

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
    if [ "$group" = "$shard" ]; then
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

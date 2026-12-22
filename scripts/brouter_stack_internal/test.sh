#!/usr/bin/env bash
# Smoke test of the BRouter stack with the real images: the segment builder
# of the API image and the router image of docker-compose.yml work together
# on the shipped lookups.dat and profiles.
#
# A segment of the matching format must give a route. With a segment of
# another format the port check of the container stays green while the route
# fails: only a route or a look at the files finds that mismatch.
#
# Usage: test.sh API_IMAGE WORK_DIR
#
# WORK_DIR must be empty; it keeps the segments and answers for inspection.
# CONTAINER_RUNTIME selects docker (default) or podman. Needs go, curl and jq.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
API_IMAGE="${1:?usage: test.sh API_IMAGE WORK_DIR}"
WORK="${2:?usage: test.sh API_IMAGE WORK_DIR}"
RUNTIME="${CONTAINER_RUNTIME:-docker}"
PROFILE=hiking-mountain

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

mkdir -p "$WORK"
WORK="$(cd "$WORK" && pwd -P)"
[ -z "$(ls -A "$WORK")" ] || fail "$WORK is not empty"

# ── One BRouter version everywhere ───────────────────────────────────────────
mapfile -t images < <(grep -hoE 'ghcr\.io/abrensch/brouter:[^[:space:]]+' \
    "$ROOT/docker-compose.yml" "$ROOT/services/api/Dockerfile" | sort -u)
[ "${#images[@]}" -eq 1 ] || fail "router, profile init and segment builder use different images: ${images[*]}"
BROUTER_IMAGE="${images[0]}"
java_opts="$(sed -n 's/^ *- JAVA_OPTS=//p' "$ROOT/docker-compose.yml")"
[ -n "$java_opts" ] || fail "no JAVA_OPTS for brouter in docker-compose.yml"

# ── Segments, built by the API image ─────────────────────────────────────────
sh "$ROOT/config/brouter/install-profiles.sh" "$ROOT/config/brouter/profiles" "$WORK/profiles"
(cd "$ROOT/services/api" && CGO_ENABLED=0 go test -c -o "$WORK/osm.test" ./internal/osm)

# The files must belong to the caller: rootless podman maps root to it.
user="$(id -u):$(id -g)"
[ "$RUNTIME" != podman ] || user=0:0
"$RUNTIME" run --rm --user "$user" --memory 3g --volume "$WORK:/work:z" \
    --env SKADIA_BROUTER_STACK_DIR=/work --env BROUTER_JAVA_OPTS=-Xmx1g --env TMPDIR=/tmp \
    --workdir /tmp --entrypoint /work/osm.test "$API_IMAGE" \
    -test.run '^TestBRouterStackSegments$' -test.v > "$WORK/build.log" 2>&1 \
    || { cat "$WORK/build.log" >&2; fail "building the segments"; }
grep -q -- '--- PASS: TestBRouterStackSegments' "$WORK/build.log" \
    || { cat "$WORK/build.log" >&2; fail "the segment build did not run"; }

# ── The router with each of them ─────────────────────────────────────────────
container=""
stop_router() {
    [ -z "$container" ] || "$RUNTIME" stop --time 2 "$container" >/dev/null 2>&1 || true
    container=""
}
trap stop_router EXIT

start_router() {
    container="$("$RUNTIME" run --detach --rm --publish 127.0.0.1::17777 \
        --volume "$WORK/$1:/segments4:ro,z" --volume "$WORK/profiles:/profiles2:ro,z" \
        --env "JAVA_OPTS=$java_opts" "$BROUTER_IMAGE")"
    address="$("$RUNTIME" port "$container" 17777/tcp | head -n 1)"
    local try
    for ((try = 0; try < 30; try++)); do
        # The healthcheck of the brouter service.
        if "$RUNTIME" exec "$container" /bin/bash -c "timeout 2 bash -c ': < /dev/tcp/127.0.0.1/17777'" 2>/dev/null; then
            return 0
        fi
        sleep 1
    done
    "$RUNTIME" logs "$container" >&2 || true
    fail "$1: the router does not open its port"
}

# Prints the HTTP status; the answer goes to $WORK/$1.answer.
request_route() {
    curl --silent --show-error --max-time 60 --output "$WORK/$1.answer" --write-out '%{http_code}' \
        "http://$address/brouter?lonlats=2.5,2.5%7C2.51,2.51&profile=$PROFILE&alternativeidx=0&format=geojson"
}

start_router segments-match
# The image starts Java as its main process; it must take the options over.
java_command="$("$RUNTIME" exec "$container" /bin/bash -c "tr '\\0' ' ' < /proc/1/cmdline")"
[[ "$java_command" == *" $java_opts "* ]] || fail "JAVA_OPTS not applied: $java_command"
status="$(request_route segments-match)"
[ "$status" = 200 ] || fail "matching segment: HTTP $status: $(head -c 300 "$WORK/segments-match.answer")"
# Five blocks north and five east on the grid: about 2.2 km.
jq --exit-status '.features[0]
    | .geometry.type == "LineString" and (.geometry.coordinates | length) >= 2
      and ((.properties["track-length"] | tonumber) as $m | $m > 2000 and $m < 2500)' \
    "$WORK/segments-match.answer" >/dev/null \
    || fail "matching segment: unexpected route: $(head -c 300 "$WORK/segments-match.answer")"
stop_router
echo "matching segment: port open, route found"

start_router segments-mismatch
status="$(request_route segments-mismatch)"
[ "$status" != 200 ] || fail "segment of another format: the router answered with a route"
grep -q 'lookup version mismatch' "$WORK/segments-mismatch.answer" \
    || fail "segment of another format: HTTP $status without the expected cause: $(head -c 300 "$WORK/segments-mismatch.answer")"
stop_router
echo "segment of another format: port open, route refused"

echo "BRouter stack test passed ($BROUTER_IMAGE)"

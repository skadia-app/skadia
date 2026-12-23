#!/bin/bash
# brouter-build-segments.sh — Builds BRouter rd5 segments from PBF file
# Usage: ./brouter-build-segments.sh <pbf-file> [srtm-dir] [srtm-fallback-dir]
#
# Prerequisites:
#   - Java 17+ on PATH
#   - BRouter JAR in data/brouter/brouter-server-all.jar
#   - BRouter profiles in data/brouter/profiles/
#
# Output:
#   - rd5 segment files in data/brouter/segments/ (existing ones of the same
#     name are overwritten without a copy). Each move takes the lock file
#     .<tile>.rd5.lock that the API takes to change a segment, when flock(1)
#     is installed and the file system can lock files.
set -euo pipefail

PBF_FILE="${1:?Usage: $0 <pbf-file> [srtm-dir] [srtm-fallback-dir]}"
SRTM_PATH="${2:-}"
SRTM_FALLBACK="${3:-}"

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROJECT_DIR="$(dirname "$SCRIPT_DIR")"
SEGMENTS_DIR="${PROJECT_DIR}/data/brouter/segments"
PROFILES_DIR="${PROJECT_DIR}/data/brouter/profiles"
BROUTER_JAR="${PROJECT_DIR}/data/brouter/brouter-server-all.jar"
WORK_DIR=$(mktemp -d)

# Cleanup on exit
TMP_SEGMENT=""
trap 'rm -rf "$WORK_DIR"; [ -z "$TMP_SEGMENT" ] || rm -f "$TMP_SEGMENT"' EXIT

# Check prerequisites
if [ ! -f "$BROUTER_JAR" ]; then
    echo "ERROR: BRouter JAR not found at $BROUTER_JAR"
    # The builder must be the release of the router that reads the segments.
    BROUTER_IMAGE="$(awk '$1 == "image:" && $2 ~ /abrensch\/brouter:/ { print $2; exit }' "$PROJECT_DIR/docker-compose.yml")"
    echo "Extract from Docker: docker run --rm --user 0:0 --entrypoint cp -v ${PROJECT_DIR}/data/brouter:/out:z ${BROUTER_IMAGE} /app/brouter.jar /out/brouter-server-all.jar"
    exit 1
fi

if [ ! -f "$PROFILES_DIR/lookups.dat" ]; then
    echo "ERROR: lookups.dat not found in $PROFILES_DIR"
    echo "Run: sh $PROJECT_DIR/config/brouter/install-profiles.sh $PROJECT_DIR/config/brouter/profiles $PROFILES_DIR $SEGMENTS_DIR"
    exit 1
fi

if [ ! -f "$PBF_FILE" ]; then
    echo "ERROR: PBF file not found: $PBF_FILE"
    exit 1
fi

JAVA="${JAVA_HOME:+$JAVA_HOME/bin/java}"
JAVA="${JAVA:-java}"
JAVA_OPTS="-Xmx2600m -Xms2600m -Xmn32m"

echo "=== BRouter Segment Build ==="
echo "PBF:      $PBF_FILE"
echo "SRTM:     ${SRTM_PATH:-none}"
echo "Profiles: $PROFILES_DIR"
echo "Output:   $SEGMENTS_DIR"
echo "Workdir:  $WORK_DIR"
echo ""

cd "$WORK_DIR"

# Phase 1: OsmCutter — extracts nodes relevant for routing profiles
echo "[1/7] OsmCutter..."
mkdir nodetiles
$JAVA $JAVA_OPTS -cp "$BROUTER_JAR" -DavoidMapPolling=true \
    btools.mapcreator.OsmCutter \
    "${PROFILES_DIR}/lookups.dat" nodetiles ways.dat relations.dat restrictions.dat \
    "${PROFILES_DIR}/all.brf" "$PBF_FILE"

# Phase 2: NodeFilter — removes irrelevant nodes
echo "[2/7] NodeFilter..."
mkdir ftiles
$JAVA $JAVA_OPTS -cp "$BROUTER_JAR" -Ddeletetmpfiles=true -DuseDenseMaps=true \
    btools.mapcreator.NodeFilter nodetiles ways.dat ftiles

# Phase 3: RelationMerger — merges route relations into ways
echo "[3/7] RelationMerger..."
$JAVA $JAVA_OPTS -cp "$BROUTER_JAR" -Ddeletetmpfiles=true -DuseDenseMaps=true \
    btools.mapcreator.RelationMerger ways.dat ways2.dat relations.dat \
    "${PROFILES_DIR}/lookups.dat" "${PROFILES_DIR}/trekking.brf" "${PROFILES_DIR}/softaccess.brf"

# Phase 4: WayCutter — cuts ways at node intersections
echo "[4/7] WayCutter..."
mkdir waytiles
$JAVA $JAVA_OPTS -cp "$BROUTER_JAR" -Ddeletetmpfiles=true -DuseDenseMaps=true \
    btools.mapcreator.WayCutter ftiles ways2.dat waytiles

# Phase 5: WayCutter5 — creates 5-degree tiles
echo "[5/7] WayCutter5..."
mkdir waytiles55
$JAVA $JAVA_OPTS -cp "$BROUTER_JAR" -Ddeletetmpfiles=true -DuseDenseMaps=true \
    btools.mapcreator.WayCutter5 ftiles waytiles waytiles55 bordernids.dat

# Phase 6: NodeCutter + PosUnifier — with optional SRTM elevation
echo "[6/7] NodeCutter + PosUnifier..."
mkdir nodes55 unodes55
$JAVA $JAVA_OPTS -cp "$BROUTER_JAR" -Ddeletetmpfiles=true -DuseDenseMaps=true \
    btools.mapcreator.NodeCutter ftiles nodes55

SRTM_ARGS=()
if [ -n "$SRTM_PATH" ]; then
    SRTM_ARGS+=("$SRTM_PATH")
    [ -n "$SRTM_FALLBACK" ] && SRTM_ARGS+=("$SRTM_FALLBACK")
fi
$JAVA $JAVA_OPTS -cp "$BROUTER_JAR" -Ddeletetmpfiles=true -DuseDenseMaps=true \
    btools.mapcreator.PosUnifier nodes55 unodes55 bordernids.dat bordernodes.dat "${SRTM_ARGS[@]+"${SRTM_ARGS[@]}"}"

# Phase 7: WayLinker — creates final rd5 segment files
echo "[7/7] WayLinker → rd5..."
mkdir segments
$JAVA $JAVA_OPTS -cp "$BROUTER_JAR" -DuseDenseMaps=true \
    btools.mapcreator.WayLinker unodes55 waytiles55 bordernodes.dat restrictions.dat \
    "${PROFILES_DIR}/lookups.dat" "${PROFILES_DIR}/all.brf" segments rd5

# Move rd5 files to target directory
echo ""
echo "Moving segments to $SEGMENTS_DIR..."
mkdir -p "$SEGMENTS_DIR"
for segment in segments/*.rd5; do
    # The working directory may be on another file system, where a move is a
    # copy: only a complete segment gets its final name.
    tile="$(basename "$segment" .rd5)"
    TMP_SEGMENT="$(mktemp "$SEGMENTS_DIR/$tile.XXXXXX.rd5.tmp")"
    cp "$segment" "$TMP_SEGMENT"
    chmod 0644 "$TMP_SEGMENT"
    # The lock keeps the move out of the check and change of a segment by the
    # API (services/api/internal/osm/segment_lock.go), which runs as another
    # user: a new lock file must stay readable for it. Without flock(1), or
    # when locking fails, the segment moves without it.
    if ! { command -v flock >/dev/null 2>&1 &&
        (umask 022 && flock "$SEGMENTS_DIR/.$tile.rd5.lock" mv -f "$TMP_SEGMENT" "$SEGMENTS_DIR/$tile.rd5"); }; then
        [ ! -e "$TMP_SEGMENT" ] || mv -f "$TMP_SEGMENT" "$SEGMENTS_DIR/$tile.rd5"
    fi
    TMP_SEGMENT=""
    rm -f "$segment"
done

RD5_COUNT=$(ls "$SEGMENTS_DIR"/*.rd5 2>/dev/null | wc -l)
echo ""
echo "=== Done: ${RD5_COUNT} rd5 files in $SEGMENTS_DIR ==="

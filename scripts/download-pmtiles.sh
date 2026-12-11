#!/usr/bin/env bash
# Download a Protomaps PMTiles region extract for the self-hosted offline basemap.
#
# Usage:
#   ./scripts/download-pmtiles.sh [--yes] <minLon,minLat,maxLon,maxLat> <maxZoom> [output]
#
# Example (Luxembourg, zoom 0-15, ~102 MB):
#   ./scripts/download-pmtiles.sh 5.73,49.44,6.53,50.19 15
#
# Requires pmtiles or go-pmtiles CLI:
#   go install github.com/protomaps/go-pmtiles@latest
#
# Note: an offline map managed under Settings > Admin > Daten (area function
# "Offline-Karte") takes precedence over the file written here as soon as an
# area with that function has been built. The file then only serves as a
# fallback, used again when no offline-map area is left.
set -euo pipefail

usage() {
    cat >&2 <<'EOF'
Usage: ./scripts/download-pmtiles.sh [--yes] <minLon,minLat,maxLon,maxLat> <maxZoom> [output]

Arguments:
  bbox      Required bounding box: minLon,minLat,maxLon,maxLat (e.g. 5.73,49.44,6.53,50.19)
  maxZoom   Required maximum zoom level (integer 0..15, e.g. 14 or 15)
  output    Optional destination path (default: data/tiles/basemap.pmtiles)

Options:
  -y, --yes Skip the confirmation prompt after the size preview.
EOF
}

AUTO_YES=false
POSITIONAL=()
while [ $# -gt 0 ]; do
    case "$1" in
        -y|--yes)
            AUTO_YES=true
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        --)
            shift
            while [ $# -gt 0 ]; do
                POSITIONAL+=("$1")
                shift
            done
            ;;
        -*)
            echo "Error: unknown option: $1" >&2
            usage
            exit 2
            ;;
        *)
            POSITIONAL+=("$1")
            shift
            ;;
    esac
done

if [ "${#POSITIONAL[@]}" -lt 2 ] || [ "${#POSITIONAL[@]}" -gt 3 ]; then
    echo "Error: bbox and maxZoom are required arguments." >&2
    usage
    exit 2
fi

# Resolve default output directory from .env (TILES_HOST_PATH / SKADIA_DATA_ROOT)
# when no explicit output path is passed on the command line.
resolve_default_output() {
    local env_file=".env"
    local tiles_path=""
    local data_root=""
    if [ -f "$env_file" ]; then
        tiles_path="$(grep -E '^TILES_HOST_PATH=' "$env_file" | tail -n 1 | cut -d= -f2- | tr -d '"'\''\r')"
        data_root="$(grep -E '^SKADIA_DATA_ROOT=' "$env_file" | tail -n 1 | cut -d= -f2- | tr -d '"'\''\r')"
    fi
    if [ -n "$tiles_path" ]; then
        printf '%s/basemap.pmtiles\n' "${tiles_path%/}"
    elif [ -n "$data_root" ]; then
        printf '%s/tiles/basemap.pmtiles\n' "${data_root%/}"
    else
        printf 'data/tiles/basemap.pmtiles\n'
    fi
}

BBOX="${POSITIONAL[0]}"
MAX_ZOOM="${POSITIONAL[1]}"
OUTPUT="${POSITIONAL[2]:-$(resolve_default_output)}"

if ! [[ "$BBOX" =~ ^-?[0-9]+(\.[0-9]+)?,-?[0-9]+(\.[0-9]+)?,-?[0-9]+(\.[0-9]+)?,-?[0-9]+(\.[0-9]+)?$ ]]; then
    echo "Error: invalid bbox '$BBOX' (expected minLon,minLat,maxLon,maxLat)." >&2
    exit 2
fi

if ! [[ "$MAX_ZOOM" =~ ^[0-9]+$ ]] || [ "$MAX_ZOOM" -lt 0 ] || [ "$MAX_ZOOM" -gt 15 ]; then
    echo "Error: maxZoom must be an integer between 0 and 15 (got '$MAX_ZOOM')." >&2
    exit 2
fi

PMTILES_BIN=""
if command -v pmtiles >/dev/null 2>&1; then
    PMTILES_BIN="pmtiles"
elif command -v go-pmtiles >/dev/null 2>&1; then
    PMTILES_BIN="go-pmtiles"
else
    echo "Error: neither 'pmtiles' nor 'go-pmtiles' CLI found in PATH." >&2
    echo "Install with: go install github.com/protomaps/go-pmtiles@latest" >&2
    exit 1
fi

if ! command -v curl >/dev/null 2>&1; then
    echo "Error: 'curl' is required to resolve the latest Protomaps build." >&2
    exit 1
fi

# Resolve the newest available daily build (walking backwards up to 14 days so
# running before today's UTC build finishes never 404s).
resolve_latest_build() {
    local offset day candidate
    for offset in $(seq 0 14); do
        if date -u -d "-${offset} days" +%Y%m%d >/dev/null 2>&1; then
            day="$(date -u -d "-${offset} days" +%Y%m%d)"
        else
            day="$(date -u -v-"${offset}"d +%Y%m%d)"
        fi
        candidate="https://build.protomaps.com/${day}.pmtiles"
        if curl -fsI --max-time 10 "$candidate" >/dev/null 2>&1; then
            printf '%s\n' "$candidate"
            return 0
        fi
    done
    return 1
}

echo "Note: an offline map managed in the admin tab 'Daten' takes precedence over this file" >&2
echo "      once an area with the function 'Offline-Karte' is built. The file is then only a" >&2
echo "      fallback, used when no offline-map area is left." >&2
echo "" >&2

echo "Resolving latest Protomaps daily build..."
if ! SOURCE="$(resolve_latest_build)"; then
    echo "Error: could not find an available Protomaps build in the last 14 days." >&2
    exit 1
fi

OUTPUT_DIR="$(dirname "$OUTPUT")"
mkdir -p "$OUTPUT_DIR"

echo "Source:   $SOURCE"
echo "BBox:     $BBOX"
echo "Max zoom: $MAX_ZOOM"
echo "Output:   $OUTPUT"
echo ""
echo "Estimating extract size (--dry-run)..."
DRY_RUN_OUT="$("$PMTILES_BIN" extract "$SOURCE" "$OUTPUT" \
    --bbox="$BBOX" \
    --maxzoom="$MAX_ZOOM" \
    --dry-run 2>&1)"
printf '%s\n' "$DRY_RUN_OUT"

# Check available disk space in OUTPUT_DIR against the estimated archive size.
AVAIL_KB="$(df -Pk "$OUTPUT_DIR" | awk 'NR==2 {print $4}')"
if [ -n "$AVAIL_KB" ] && [[ "$AVAIL_KB" =~ ^[0-9]+$ ]]; then
    AVAIL_MB="$((AVAIL_KB / 1024))"
    echo "Free space in '$OUTPUT_DIR': ${AVAIL_MB} MB"
    EST_BYTES="$(printf '%s\n' "$DRY_RUN_OUT" | sed -nE 's/.*archive size of ([0-9]+(\.[0-9]+)?) ?(kB|KB|MB|GB|B).*/\1 \3/p' | tail -n 1)"
    if [ -n "$EST_BYTES" ]; then
        EST_MB="$(awk -v raw="$EST_BYTES" 'BEGIN {
            split(raw, a, " ");
            v = a[1] + 0; u = a[2];
            if (u == "GB") printf "%d", (v * 1024) + 1;
            else if (u == "MB") printf "%d", v + 1;
            else if (u == "kB" || u == "KB") printf "%d", (v / 1024) + 1;
            else printf "%d", 1;
        }')"
        # Require archive size + 10% safety headroom for atomic rename alongside old archive.
        REQ_MB="$((EST_MB + (EST_MB / 10) + 16))"
        if [ "$AVAIL_MB" -lt "$REQ_MB" ]; then
            echo "Error: insufficient disk space in '$OUTPUT_DIR' (${AVAIL_MB} MB free, ~${REQ_MB} MB recommended)." >&2
            exit 1
        fi
    fi
fi

echo ""
if [ "$AUTO_YES" != "true" ]; then
    read -r -p "Proceed with download to '$OUTPUT'? [y/N] " answer
    case "$answer" in
        [yY]|[yY][eE][sS]) ;;
        *)
            echo "Aborted."
            exit 0
            ;;
    esac
fi

TMP_FILE="$(mktemp "${OUTPUT_DIR}/.$(basename "$OUTPUT").tmp.XXXXXX")"
cleanup() {
    rm -f "$TMP_FILE"
}
trap cleanup EXIT

"$PMTILES_BIN" extract "$SOURCE" "$TMP_FILE" \
    --bbox="$BBOX" \
    --maxzoom="$MAX_ZOOM" \
    --download-threads=4

# Make the extracted archive world-readable so non-root containers (api, martin)
# can read it even though mktemp creates files with mode 0600.
chmod 0644 "$TMP_FILE"
mv "$TMP_FILE" "$OUTPUT"
trap - EXIT

echo ""
echo "Done. File size: $(du -h "$OUTPUT" | cut -f1)"
echo "Saved to $OUTPUT. Martin detects basemap.pmtiles in data/tiles/ automatically."

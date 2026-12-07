#!/usr/bin/env bash
# Usage: bash scripts/import-osm.sh [--region bavaria|dach|europe]
# Downloads PBF from GeoFabrik and imports into PostGIS via osm2pgsql Flex.

set -euo pipefail

REGION="${1:-dach}"
shift 2>/dev/null || true

case "$REGION" in
  --region) REGION="$1" ;;
esac

case "$REGION" in
  bavaria|bayern)
    URL="https://download.geofabrik.de/europe/germany/bavaria-latest.osm.pbf"
    FILE="bavaria-latest.osm.pbf"
    ;;
  dach)
    URL="https://download.geofabrik.de/europe/dach-latest.osm.pbf"
    FILE="dach-latest.osm.pbf"
    ;;
  europe)
    URL="https://download.geofabrik.de/europe-latest.osm.pbf"
    FILE="europe-latest.osm.pbf"
    ;;
  *)
    echo "Unknown region: $REGION. Use: bavaria, dach, europe" >&2
    exit 1
    ;;
esac

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
ENV_FILE="${SKADIA_ENV_FILE:-$ROOT_DIR/.env}"

env_get_file() {
  local key="$1"
  [ -f "$ENV_FILE" ] || return 1
  awk -F= -v key="$key" '$1 == key { sub(/^[^=]*=/, ""); print; found=1 } END { exit found ? 0 : 1 }' "$ENV_FILE"
}

for cmd in curl osm2pgsql psql; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "Error: '$cmd' is required on the host for CLI OSM imports. You can also import OSM regions from the Skadia Admin UI (Settings -> Maps & Tiles)." >&2
    exit 127
  fi
done

DB_URL="${DATABASE_URL:-}"
if [ -z "$DB_URL" ]; then
  DB_URL="$(env_get_file DATABASE_URL 2>/dev/null || true)"
fi
if [ -z "$DB_URL" ]; then
  PG_PW="$(env_get_file POSTGRES_PASSWORD 2>/dev/null || true)"
  if [ -n "$PG_PW" ]; then
    DB_URL="postgresql://skadia:${PG_PW}@127.0.0.1:5432/skadia?sslmode=disable"
  else
    DB_URL="skadia"
  fi
fi

DATA_ROOT="${SKADIA_DATA_ROOT:-$(env_get_file SKADIA_DATA_ROOT 2>/dev/null || printf '%s' "$ROOT_DIR/data")}"
DATA_DIR="${OSM_DATA_DIR:-$DATA_ROOT/osm}"
mkdir -p "$DATA_DIR"
PBF="$DATA_DIR/$FILE"

echo "→ Downloading $REGION PBF from GeoFabrik..."
curl -fSL --progress-bar -o "$PBF" "$URL"

# Index maintenance lock. A running Skadia API rebuilds missing indexes of the
# osm_* tables in the background; it must not do so while osm2pgsql replaces
# the tables, and this script builds the indexes itself afterwards. Hold the
# API's maintenance advisory lock (osm.OSMRequiredIndexesLockKey in
# services/api/internal/osm/required_indexes.go) in a psql session of its own
# from here until the script exits; the API skips its runs while the lock is
# held and tries again later. The script's own index step runs in that same
# session, so it never waits for its own lock. The session ends, and the lock
# with it, when the script exits for any reason (EXIT trap, or end of input
# when the script dies).
OSM_INDEX_LOCK_KEY=7379557490577399617

REQUIRED_INDEXES_SQL="$ROOT_DIR/services/api/internal/osm/required_indexes.sql"
coproc INDEX_LOCK { psql "$DB_URL" -X -q -At -v ON_ERROR_STOP=1 -v required_indexes_sql="$REQUIRED_INDEXES_SQL" 2>&1; }
INDEX_LOCK_SESSION_PID="$INDEX_LOCK_PID"
# Own copies of the session's pipes: bash drops the coproc variables when the
# session ends, the copies stay valid. A write to an ended session must fail
# with an error instead of killing the script with SIGPIPE.
trap '' PIPE
exec {INDEX_LOCK_IN}>&"${INDEX_LOCK[1]}" {INDEX_LOCK_OUT}<&"${INDEX_LOCK[0]}"
eval "exec ${INDEX_LOCK[1]}>&-"
release_index_lock() {
  exec {INDEX_LOCK_IN}>&- 2>/dev/null || true
  wait "$INDEX_LOCK_SESSION_PID" 2>/dev/null || true
}
trap release_index_lock EXIT

# index_lock_session SQL: runs SQL (psql input) in the lock session and waits
# until it has finished, passing its output through. Fails when the session
# ended (connection lost or an SQL error under ON_ERROR_STOP).
index_lock_session() {
  local marker="__skadia_index_lock_done_${RANDOM}${RANDOM}" line
  if ! kill -0 "$INDEX_LOCK_SESSION_PID" 2>/dev/null; then
    echo "Error: the database session holding the index maintenance lock has ended" >&2
    return 1
  fi
  printf '%s\n\\echo %s\n' "$1" "$marker" >&"$INDEX_LOCK_IN" || true
  while IFS= read -r line <&"$INDEX_LOCK_OUT"; do
    if [ "$line" = "$marker" ]; then
      return 0
    fi
    printf '%s\n' "$line" >&2
  done
  echo "Error: the database session holding the index maintenance lock ended unexpectedly" >&2
  return 1
}

echo "→ Taking the OSM index maintenance lock (waits for a running API index build)..."
index_lock_session "DO \$\$ BEGIN PERFORM pg_advisory_lock(${OSM_INDEX_LOCK_KEY}); END \$\$;"

echo "→ Importing into PostGIS via osm2pgsql..."
osm2pgsql \
  --database "$DB_URL" \
  --output=flex \
  --style "$ROOT_DIR/services/api/internal/osm/skadia-osm.lua" \
  --slim --drop \
  "$PBF"

# osm2pgsql recreates the tables, which drops their indexes. Build the
# required ones from the list the API maintains (generated from
# services/api/internal/osm/required_indexes.go), in the session that holds
# the maintenance lock.
echo "→ Creating required indexes on osm_* tables..."
index_lock_session '\i :required_indexes_sql'
psql "$DB_URL" -v ON_ERROR_STOP=1 <<'SQL'
ANALYZE osm_pois; ANALYZE osm_ways; ANALYZE osm_waterways; ANALYZE osm_waters;
ANALYZE osm_lifts; ANALYZE osm_forests; ANALYZE osm_pistes; ANALYZE osm_routes;
ANALYZE osm_boundaries;
SQL

# osm2pgsql recreates the tables, which drops their grants. Restore read access
# for the SQL agent role and the tile server role (osm_pois is a tile source).
echo "→ Restoring read grants on osm_* tables..."
psql "$DB_URL" -v ON_ERROR_STOP=1 <<'SQL'
DO $$
DECLARE
  t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['osm_pois', 'osm_ways', 'osm_waterways', 'osm_waters', 'osm_lifts',
                           'osm_forests', 'osm_pistes', 'osm_routes', 'osm_boundaries'] LOOP
    IF to_regclass(t) IS NOT NULL AND EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
      EXECUTE format('GRANT SELECT ON %I TO skadia_readonly', t);
    END IF;
  END LOOP;
  IF to_regclass('osm_pois') IS NOT NULL AND EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_tiles') THEN
    GRANT SELECT ON osm_pois TO skadia_tiles;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_sql_agent') THEN
    FOREACH t IN ARRAY ARRAY['osm_pois', 'osm_ways', 'osm_pistes', 'osm_glaciers',
                             'osm_wetlands', 'osm_routes', 'osm_import_regions'] LOOP
      IF to_regclass(t) IS NOT NULL THEN
        EXECUTE format('GRANT SELECT ON %I TO skadia_sql_agent', t);
      END IF;
    END LOOP;
  END IF;
END
$$;
SQL

echo "→ Done. Imported $REGION OSM data (slim tables dropped automatically)."

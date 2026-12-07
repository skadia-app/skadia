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

echo "→ Importing into PostGIS via osm2pgsql..."
osm2pgsql \
  --database "$DB_URL" \
  --output=flex \
  --style "$ROOT_DIR/services/api/internal/osm/skadia-osm.lua" \
  --slim --drop \
  "$PBF"

echo "→ Creating spatial indexes on osm_* tables..."
psql "$DB_URL" -v ON_ERROR_STOP=1 <<'SQL'
CREATE INDEX IF NOT EXISTS idx_osm_pois_geom       ON osm_pois       USING gist (geom);
CREATE INDEX IF NOT EXISTS idx_osm_pois_category   ON osm_pois       (category);
CREATE INDEX IF NOT EXISTS idx_osm_pois_osm_id     ON osm_pois       (osm_id);
CREATE INDEX IF NOT EXISTS idx_osm_pois_summit     ON osm_pois       USING gist (geom) WHERE category = 'summit';
CREATE INDEX IF NOT EXISTS idx_osm_pois_pass       ON osm_pois       USING gist (geom) WHERE category = 'pass';
CREATE INDEX IF NOT EXISTS idx_osm_pois_settlement ON osm_pois       USING gist (geom) WHERE category = 'settlement';
CREATE INDEX IF NOT EXISTS osm_waterways_geog_idx  ON osm_waterways  USING gist ((geom::geography));
CREATE INDEX IF NOT EXISTS osm_waters_geog_idx     ON osm_waters     USING gist ((geom::geography));
CREATE INDEX IF NOT EXISTS osm_lifts_geog_idx      ON osm_lifts      USING gist ((geom::geography));
CREATE INDEX IF NOT EXISTS osm_forests_geog_idx    ON osm_forests    USING gist (geom);
CREATE INDEX IF NOT EXISTS osm_pistes_geog_idx     ON osm_pistes     USING gist ((geom::geography));
CREATE INDEX IF NOT EXISTS osm_routes_geog_idx     ON osm_routes     USING gist ((geom::geography));
CREATE INDEX IF NOT EXISTS osm_boundaries_geog_idx ON osm_boundaries USING gist ((geom::geography));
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
END
$$;
SQL

echo "→ Done. Imported $REGION OSM data (slim tables dropped automatically)."

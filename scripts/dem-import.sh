#!/usr/bin/env bash
# scripts/dem-import.sh
# Importiert GeoTIFF DEM-Dateien in PostGIS Raster (dem.raster_tiles)
#
# Usage:   ./dem-import.sh <source_name> <geotiff_dir> <resolution_m>
# Example: ./dem-import.sh eea10       ./data/dem/eea10/        10
#          ./dem-import.sh copernicus30 ./data/dem/copernicus30/ 30
#          ./dem-import.sh lidar_at     ./data/dem/lidar_at/     1
#
# Voraussetzungen:
#   - raster2pgsql (PostGIS-Tooling) muss im PATH sein
#   - psql muss im PATH sein
#   - DATABASE_URL muss gesetzt sein (oder Default-Wert passt)
#   - Die Migration 000130 muss bereits gelaufen sein (CREATE SCHEMA dem; CREATE TABLE dem.raster_tiles;)
#
# Tile-Größe 256x256 ist ein bewährter Kompromiss für ST_Value-Abfragen.
# -C: fügt constraints hinzu, -I: erstellt GiST-Index nach dem Import.
# Der Index wird pro Datei erstellt (append mode -a); am Ende ANALYZE laufen lassen.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
ENV_FILE="${SKADIA_ENV_FILE:-$ROOT_DIR/.env}"

env_get_file() {
  local key="$1"
  [ -f "$ENV_FILE" ] || return 1
  awk -F= -v key="$key" '$1 == key { sub(/^[^=]*=/, ""); print; found=1 } END { exit found ? 0 : 1 }' "$ENV_FILE"
}

for cmd in raster2pgsql psql; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "Error: '$cmd' is required on the host for CLI DEM imports. You can also download DEM data from the Skadia Admin UI (Settings -> Maps & Tiles)." >&2
    exit 127
  fi
done

SOURCE="${1:?Usage: $0 <source_name> <geotiff_dir> <resolution_m>}"
DIR="${2:?Usage: $0 <source_name> <geotiff_dir> <resolution_m>}"
RESOLUTION="${3:?Usage: $0 <source_name> <geotiff_dir> <resolution_m>  (e.g. 30, 10, 1)}"
if ! [[ "$RESOLUTION" =~ ^[0-9]+([.][0-9]+)?$ ]]; then
  echo "Error: resolution_m must be numeric, got '$RESOLUTION'" >&2
  exit 1
fi

DB_URL="${DATABASE_URL:-}"
if [ -z "$DB_URL" ]; then
  DB_URL="$(env_get_file DATABASE_URL 2>/dev/null || true)"
fi
if [ -z "$DB_URL" ]; then
  PG_PW="$(env_get_file POSTGRES_PASSWORD 2>/dev/null || true)"
  if [ -n "$PG_PW" ]; then
    DB_URL="postgresql://skadia:${PG_PW}@127.0.0.1:5432/skadia?sslmode=disable"
  else
    echo "Error: set DATABASE_URL or configure POSTGRES_PASSWORD in .env" >&2
    exit 1
  fi
fi

if [ ! -d "$DIR" ]; then
  echo "Error: directory '$DIR' not found" >&2
  exit 1
fi

COUNT=0

for f in "$DIR"/*.tif "$DIR"/*.tiff "$DIR"/*.TIF "$DIR"/*.TIFF; do
  [ -f "$f" ] || continue

  echo "→ Importing $(basename "$f") (source=$SOURCE)..."
  raster2pgsql \
    -s 4326 \
    -t 256x256 \
    -I \
    -C \
    -a \
    "$f" \
    dem.raster_tiles \
    | PGAPPNAME=dem_import psql "$DB_URL" -q

  # Set source and resolution_m (raster2pgsql cannot populate custom columns)
  psql "$DB_URL" -v ON_ERROR_STOP=1 -v source="$SOURCE" -v resolution="$RESOLUTION" -q \
    -c "UPDATE dem.raster_tiles SET source = :'source', resolution_m = :resolution WHERE source IS NULL;"

  COUNT=$((COUNT + 1))
  echo "  Done: $(basename "$f")"
done

if [ "$COUNT" -eq 0 ]; then
  echo "Warning: no .tif/.tiff files found in '$DIR'" >&2
  exit 0
fi

echo "→ $COUNT file(s) imported. Running ANALYZE on dem.raster_tiles..."
psql "$DB_URL" -c "ANALYZE dem.raster_tiles;" -q

echo "→ Done. Imported $COUNT GeoTIFF file(s) from source '$SOURCE' into dem.raster_tiles."
echo "   Next: POST /api/v1/admin/dem/import (admin) to trigger the background analyze job via the API."

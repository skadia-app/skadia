#!/bin/bash
# scripts/brouter-download-segments.sh
# Downloads the BRouter segments of a region for installations without geodata
# areas. The API image does the work, so a segment is stored only when its
# format matches lookups.dat; one the router cannot read is replaced.
# Usage: ./brouter-download-segments.sh [alps|dach|europe]

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
COMPOSE="$ROOT_DIR/scripts/compose.sh"
REGION="${1:-alps}"

case "$REGION" in
  alps|dach|europe) ;;
  *)
    echo "Usage: $0 [alps|dach|europe]" >&2
    exit 1
    ;;
esac

# A second API container would take over the private SELinux labels of the
# data directories, so a running one is used.
if "$COMPOSE" exec -T api true >/dev/null 2>&1; then
  exec "$COMPOSE" exec -T api /api brouter-segments "$REGION"
fi

# Installs lookups.dat and the profiles, as every start of the stack does.
"$COMPOSE" run --rm --no-deps brouter-profile-init
exec "$COMPOSE" run --rm --no-deps -T api /api brouter-segments "$REGION"

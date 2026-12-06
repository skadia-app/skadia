#!/usr/bin/env bash
# Compact diagnostics for import debugging.
# Prints only the essentials, no log flooding.
# Usage: bash scripts/dev/import-debug-snapshot.sh
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
cd "$ROOT_DIR" || exit 1

COMPOSE=(./scripts/compose.sh)

PYTHON="$(command -v python3 || command -v python || true)"
if [ -z "$PYTHON" ]; then
    echo "ERROR: python3 (or python) is required to group the error log." >&2
    exit 1
fi

echo "=== DB COUNTERS ==="
"${COMPOSE[@]}" exec -T postgres psql -U skadia -d skadia -c "
SELECT
  (SELECT COUNT(*) FROM activities)                  AS activities,
  (SELECT status          FROM garmin_import_jobs ORDER BY created_at DESC LIMIT 1) AS job_status,
  (SELECT completed_modules FROM garmin_import_jobs ORDER BY created_at DESC LIMIT 1) AS completed,
  (SELECT total_modules   FROM garmin_import_jobs ORDER BY created_at DESC LIMIT 1) AS total,
  (SELECT current_module  FROM garmin_import_jobs ORDER BY created_at DESC LIMIT 1) AS current_module;
"

echo ""
echo "=== ERRORS (grouped, top 5 types) ==="
"${COMPOSE[@]}" logs --no-color --no-log-prefix api 2>&1 \
  | grep -E '"level":"(WARN|ERROR)"' \
  | "$PYTHON" -c "
import sys, json, collections
errors = collections.Counter()
for line in sys.stdin:
    try:
        d = json.loads(line)
        errors[(d.get('msg','?'), str(d.get('error',''))[:100])] += 1
    except Exception:
        pass
for (msg, err), n in errors.most_common(5):
    print(f'  {n:5}x  {msg}' + (f': {err}' if err else ''))
" || true

echo ""
echo "=== LAST 3 ERROR LINES ==="
"${COMPOSE[@]}" logs --no-color --no-log-prefix api 2>&1 \
  | grep -E '"level":"ERROR"|panic' | tail -3 || echo "  (none)"

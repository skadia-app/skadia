#!/usr/bin/env bash
# Backfill readiness invalidation messages for recently active users.
#
# Runs through ./scripts/compose.sh, so it works with every supported container
# runtime. Set COMPOSE_PROJECT_NAME (and SKADIA_ENV_FILE if needed) to target a
# non-default Compose project, for example a worktree stack:
#   COMPOSE_PROJECT_NAME=skadia-readiness bash scripts/dev/backfill-readiness.sh
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
cd "$ROOT_DIR"

COMPOSE=(./scripts/compose.sh)

# nats:2-alpine does not ship the nats CLI, so a one-shot nats-box service is
# defined through an extra Compose file on stdin. It joins the project's default
# network, where the broker is reachable as "nats".
nats_box_override() {
  printf 'services:\n  nats-box:\n    image: synadia/nats-box\n'
}

"${COMPOSE[@]}" exec -T postgres \
  psql -U skadia -d skadia -At -c "
    SELECT user_id::text FROM activities
     WHERE started_at > NOW() - interval '30 days'
     GROUP BY user_id" | while read -r uid; do
  # Use if-guard instead of [ ] && continue: the latter exits under set -e when
  # the read produces an empty line (e.g. trailing newline from psql -At output).
  if [ -z "$uid" ]; then continue; fi
  nats_box_override | "${COMPOSE[@]}" -f docker-compose.yml -f - \
    run --rm --no-deps -T nats-box \
    nats --server "nats://nats:4222" \
    pub skadia.analytics.invalidate "{\"user_id\":\"$uid\"}"
  echo "triggered $uid"
done

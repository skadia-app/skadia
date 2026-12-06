#!/usr/bin/env bash
# Backfill readiness invalidation messages for recently active users.
#
# Runs through ./scripts/compose.sh, so it works with every supported container
# runtime. compose.sh does not pass --env-file: the Compose project name and
# file list come from the environment of this shell or from the repository
# ".env" that Compose reads on its own. To target a non-default project, export
# COMPOSE_PROJECT_NAME before running, for example:
#   COMPOSE_PROJECT_NAME=skadia-readiness bash scripts/dev/backfill-readiness.sh
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
cd "$ROOT_DIR"

COMPOSE=(./scripts/compose.sh)

user_ids="$("${COMPOSE[@]}" exec -T postgres \
  psql -U skadia -d skadia -At -c "
    SELECT user_id::text FROM activities
     WHERE started_at > NOW() - interval '30 days'
     GROUP BY user_id")"

if [ -z "$user_ids" ]; then
  echo "no recently active users"
  exit 0
fi

# Publish all invalidations from a single one-shot nats-box container (tools
# profile) instead of starting one container per user. User IDs are UUIDs from
# the database, passed as positional arguments.
# shellcheck disable=SC2016 # the script body is expanded by the container shell
publish='
for uid in "$@"; do
  nats --server nats://nats:4222 pub skadia.analytics.invalidate "{\"user_id\":\"$uid\"}" >/dev/null
  echo "triggered $uid"
done'

# Word splitting is intended: one argument per user ID.
# shellcheck disable=SC2086
"${COMPOSE[@]}" --profile tools run --rm --no-deps -T nats-box \
  sh -c "$publish" sh $user_ids

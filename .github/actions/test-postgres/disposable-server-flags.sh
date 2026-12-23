#!/usr/bin/env bash
# Settings of a PostgreSQL server that holds test databases only. Sourced by
# test-postgres.sh for the container of a test job and by
# scripts/test_db_internal/server.sh for the test server of a developer
# machine, so both run their tests under the same settings.
#
# The image enables the TimescaleDB usage report; a test database sends
# none. Such a server never has to recover its data, so it does not wait for
# the disk (fsync, synchronous_commit) and writes no page images to its log
# (full_page_writes). As server settings they hold from the first start.
# shellcheck disable=SC2034  # used by the scripts that source this file
TEST_POSTGRES_DISPOSABLE_FLAGS=(
  -c timescaledb.telemetry_level=off
  -c fsync=off -c synchronous_commit=off -c full_page_writes=off
)

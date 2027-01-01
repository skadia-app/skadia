#!/usr/bin/env bash
# Settings of a PostgreSQL server that holds test databases only. Sourced by
# test-postgres.sh for the container of a test job and by
# scripts/test_db_internal/server.sh for the test server of a developer
# machine, so both share these settings. The container of a test job also
# switches autovacuum off, see test-postgres.sh.
#
# The image enables the TimescaleDB usage report; a test database sends
# none. Such a server never has to recover its data, so it does not wait for
# the disk (fsync, synchronous_commit) and writes no page images to its log
# (full_page_writes).
#
# Vacuum does not cut empty pages off the end of a table (vacuum_truncate,
# PostgreSQL 18 or later). To do that it would wait up to 5 s until nobody
# uses the table and keep its own lock meanwhile. A test that has changed the
# table in its open transaction blocks that wait, and the migration it runs
# next hits its lock_timeout.
#
# The number of connections is that of the development database
# (max_connections): several tests that start whole servers run at once.
#
# All of these are server settings, so they hold from the first start.
# shellcheck disable=SC2034  # used by the scripts that source this file
TEST_POSTGRES_DISPOSABLE_FLAGS=(
  -c timescaledb.telemetry_level=off
  -c fsync=off -c synchronous_commit=off -c full_page_writes=off
  -c vacuum_truncate=off
  -c max_connections=200
)

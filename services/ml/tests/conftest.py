"""Shared fixtures for ml service tests.

Most tests use the `conn` fixture: it opens an asyncpg connection, starts a
transaction, yields the connection, and rolls back at the end — every test
sees pristine DB state. TEST_DATABASE_URL names a migrated test database,
see scripts/test_db.sh (no migrations inside tests).

Concurrency tests need two real connections that both see committed rows;
they use `concurrent_pool` and clean up explicitly.

On these connections the service has the rights of its own login, and the
tests have those of the owner, see service_login.py.
"""

from __future__ import annotations

import asyncio
import os
import uuid
from urllib.parse import urlsplit, urlunsplit

import asyncpg
import pytest
import pytest_asyncio

from tests.service_login import SETTINGS, ServiceConnection


def _dsn() -> str | None:
    return os.environ.get("TEST_DATABASE_URL")


async def _as_owner(*statements: str) -> str | None:
    """Run statements as the owner of the database and return the last value."""
    owner = await asyncpg.connect(_dsn())
    try:
        for statement in statements:
            value = await owner.fetchval(statement)
        return value
    finally:
        await owner.close()


@pytest.fixture(scope="session")
def service_url():
    """Address of the login of the service. Logins the tests create go at the end."""
    if not _dsn():
        pytest.skip("TEST_DATABASE_URL not set")
    created = asyncio.run(
        _as_owner(
            "SELECT string_agg(quote_ident(dbrole), ', ') FROM skadia_rules.logins WHERE to_regrole(dbrole) IS NULL"
        )
    )
    login = asyncio.run(
        _as_owner("SELECT skadia_rules.install_logins()", "SELECT quote_ident(skadia_db_role('skadia_ml'))")
    )
    password = uuid.uuid4().hex
    asyncio.run(_as_owner(f"ALTER ROLE {login} PASSWORD '{password}'"))
    url = urlsplit(_dsn())
    yield urlunsplit(url._replace(netloc=f"{login}:{password}@{url.netloc.rpartition('@')[2]}"))
    if created:
        asyncio.run(
            _as_owner(
                f"REASSIGN OWNED BY {created} TO CURRENT_USER", f"DROP OWNED BY {created}", f"DROP ROLE {created}"
            )
        )


@pytest_asyncio.fixture
async def conn(service_url):
    c = await asyncpg.connect(_dsn(), connection_class=ServiceConnection, server_settings=SETTINGS)
    tx = c.transaction()
    await tx.start()
    try:
        yield c
    finally:
        try:
            await tx.rollback()
        finally:
            await c.close()


@pytest_asyncio.fixture
async def concurrent_pool(service_url):
    """Real pool that COMMITS rows. Tests using this must clean up themselves."""
    pool = await asyncpg.create_pool(
        _dsn(), min_size=2, max_size=4, connection_class=ServiceConnection, server_settings=SETTINGS
    )
    try:
        yield pool
    finally:
        await pool.close()


async def seed_user(conn) -> str:
    """Insert a fresh users row, return UUID."""
    uid = str(uuid.uuid4())
    await conn.execute(
        """
        INSERT INTO users (id, username, units, locale)
        VALUES ($1::uuid, $2, 'metric', 'de')
        """,
        uid,
        f"test_{uid[:8]}",
    )
    return uid


async def seed_hrv_today(conn, uid: str, rmssd: float = 60.0) -> None:
    """Insert an HRV measurement of the user's current day, two hours old if possible.

    The readiness inputs begin at midnight in the user's timezone. Shortly after
    midnight, two hours ago is still yesterday; the measurement is then younger.
    """
    inserted = await conn.fetchval(
        """
        INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type)
        SELECT id,
               GREATEST(NOW() - INTERVAL '2 hours', date_trunc('day', NOW(), timezone)),
               $2::float,
               'garmin_fit'
          FROM users
         WHERE id = $1::uuid
        RETURNING 1
        """,
        uid,
        rmssd,
    )
    assert inserted == 1, f"no user {uid}"


def pytest_collection_modifyitems(items) -> None:
    """Compare the rights of the service last, when all its statements have run."""
    items.sort(key=lambda item: item.name == "test_rights_are_what_the_service_uses")

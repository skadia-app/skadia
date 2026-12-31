"""The rights of the login of the service, compared with what the service does."""

from __future__ import annotations

import ast
import json
from datetime import UTC, datetime, timedelta
from types import SimpleNamespace
from unittest.mock import AsyncMock

import asyncpg
import pytest

import nats_document
import nats_runtime
from analytics.clustering import cluster_activities
from analytics.feature_store import compute_activity_features
from analytics.hrv_extended import compute_hrv_extended
from enrichment import document_vlm
from tests import service_login
from tests.conftest import seed_user


class OneConnection:
    """Stands in for the pool where the service asks for one."""

    def __init__(self, conn: asyncpg.Connection) -> None:
        self.conn = conn
        self.fetch = conn.fetch

    def acquire(self) -> OneConnection:
        return self

    async def __aenter__(self) -> asyncpg.Connection:
        return self.conn

    async def __aexit__(self, *exc: object) -> None:
        pass


async def test_activity_analyses_store_their_results(conn):
    user = await seed_user(conn)
    start = datetime(2026, 1, 2, 8, tzinfo=UTC)
    activity = await conn.fetchval(
        """INSERT INTO activities (user_id, sport_type, source, started_at, ended_at, elapsed_time_s)
           VALUES ($1, 'cycling', 'upload', $2, $3, 600) RETURNING id""",
        user,
        start,
        start + timedelta(minutes=10),
    )
    await conn.execute(
        """INSERT INTO activity_streams (activity_id, time, heart_rate, speed_ms)
           SELECT $1, $2::timestamptz + make_interval(secs => s), 120 + s % 20, 5 + s % 3 FROM generate_series(0, 119) s""",
        activity,
        start,
    )
    await conn.execute(
        """INSERT INTO activity_rr_intervals (activity_id, seq, rr_ms)
           SELECT $1, s, 800 + (s * 37) % 90 FROM generate_series(1, 400) s""",
        activity,
    )
    pool = OneConnection(conn)
    assert await compute_activity_features(pool, user, activity, start.date())
    assert await compute_hrv_extended(pool, user, activity, start.date())
    stored = await conn.fetch(
        "SELECT DISTINCT split_part(feature_key, '.', 1) AS kind FROM user_daily_features WHERE activity_id = $1",
        activity,
    )
    assert {row["kind"] for row in stored} == {"tsfel", "hrv"}


async def test_clusters_count_each_recording_once(conn):
    user = await seed_user(conn)
    await conn.execute(
        """INSERT INTO activities (user_id, sport_type, started_at, elapsed_time_s, avg_heart_rate, exclude_from_totals)
           SELECT $1, 'cycling', now() - make_interval(days => d), 1800 * (1 + d % 5), 110 + 5 * (d % 9), d = 1
           FROM generate_series(1, 13) d""",
        user,
    )
    clusters = await cluster_activities(conn, user)
    assert sum(len(cluster["activity_ids"]) for cluster in clusters) == 12


async def test_document_suggests_gear_and_closes_its_import(conn, monkeypatch):
    user = await seed_user(conn)
    gear = await conn.fetchval(
        "INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic gear', 'bike', 'bike') RETURNING id", user
    )
    file = await conn.fetchval(
        """INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
           VALUES ($1, 'document', 'local', 'synthetic document', 'application/pdf', 'synthetic document', 4) RETURNING id""",
        user,
    )
    document = await conn.fetchval(
        """INSERT INTO gear_documents (user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes, file_id)
           VALUES ($1, $2, 'invoice', 'synthetic document', 'application/pdf', 4, $3) RETURNING id""",
        user,
        gear,
        file,
    )
    log = """INSERT INTO import_log (user_id, import_type, filename, source_platform, status, metadata)
             VALUES ($1, $2, 'synthetic document', 'upload', 'processing', $3::jsonb) RETURNING id"""
    target = json.dumps({"target_id": str(document), "file_id": str(file)})
    imports = [await conn.fetchval(log, user, kind, target) for kind in ("document", "gear")]

    async def broker(*args: object, **kwargs: object) -> str:
        return json.dumps({"products": [{"name": "Synthetic saddle", "type": "saddle", "price": 10}]})

    monkeypatch.setattr(document_vlm, "_chat_via_broker", broker)
    pool = OneConnection(conn)
    details = ("local", "synthetic document", "document", "application/pdf")
    for _ in range(2):
        assert await document_vlm.process_document(
            pool, str(document), None, None, user, True, "Synthetic saddle 10", str(file), *details
        )
    await nats_document._update_document_processing_status(pool, "processed", str(document), user)
    await nats_document._complete_document_import_log(pool, str(document), user, str(file), True)

    assert await conn.fetchval("SELECT count(*) FROM gear WHERE source_document_id = $1", document) == 1
    assert await conn.fetchval("SELECT processing_status FROM gear_documents WHERE id = $1", document) == "processed"
    states = [await conn.fetchval("SELECT status FROM import_log WHERE id = $1", entry) for entry in imports]
    assert states[0] != "processing" and states[1] == "processing"


async def test_shutdown_during_the_last_delivery_fails_the_document(conn):
    user = await seed_user(conn)
    file = await conn.fetchval(
        """INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
           VALUES ($1, 'document', 'local', 'synthetic document', 'application/pdf', 'synthetic document', 4) RETURNING id""",
        user,
    )
    document = await conn.fetchval(
        """INSERT INTO gear_documents (user_id, doc_type, original_filename, content_type, file_size_bytes, file_id, processing_status)
           VALUES ($1, 'invoice', 'synthetic document', 'application/pdf', 4, $2, 'pending') RETURNING id""",
        user,
        file,
    )
    ids = {"file_id": str(file)}
    entry = await conn.fetchval(
        """INSERT INTO import_log (user_id, import_type, filename, source_platform, status, metadata)
           VALUES ($1, 'document', 'synthetic document', 'upload', 'processing', $2::jsonb) RETURNING id""",
        user,
        json.dumps({"target_id": str(document), **ids}),
    )
    msg = SimpleNamespace(
        data=json.dumps({"doc_id": str(document), "user_id": str(user), **ids}).encode(),
        metadata=SimpleNamespace(num_delivered=nats_runtime.MAX_RETRIES),
        ack=AsyncMock(),
        nak=AsyncMock(),
    )

    await nats_document._return_document_message(msg, get_pool=AsyncMock(return_value=OneConnection(conn)))

    msg.ack.assert_awaited_once_with()
    msg.nak.assert_not_awaited()
    assert await conn.fetchval("SELECT processing_status FROM gear_documents WHERE id = $1", document) == "failed"
    assert await conn.fetchval("SELECT status FROM import_log WHERE id = $1", entry) == "error"


async def test_login_sees_only_its_part(concurrent_pool, service_url):
    async with concurrent_pool.acquire() as conn:
        user = await seed_user(conn)
        await conn.execute("INSERT INTO background_jobs (user_id, job_type) VALUES ($1, 'synthetic_job')", user)
        await conn.execute("INSERT INTO background_jobs (user_id, job_type) VALUES ($1, 'photo_clip_embed')", user)
        await conn.execute(
            """INSERT INTO analytics_cache (user_id, cache_key, data)
               SELECT $1, unnest(ARRAY['clusters', 'readiness', 'changepoints.hrv', 'synthetic']), '[]'""",
            user,
        )
    service = await asyncpg.connect(service_url)
    try:
        jobs = await service.fetch("SELECT job_type FROM background_jobs WHERE user_id = $1", user)
        assert [job["job_type"] for job in jobs] == ["photo_clip_embed"]
        assert (
            await service.execute("UPDATE background_jobs SET progress_total = 1 WHERE user_id = $1", user)
            == "UPDATE 1"
        )
        results = await service.fetch("SELECT cache_key FROM analytics_cache WHERE user_id = $1", user)
        assert {result["cache_key"] for result in results} == {"clusters", "readiness", "changepoints.hrv"}
        # The login finds a time series under its plain name.
        await service.fetch("SELECT heart_rate FROM activity_streams LIMIT 1")
        for statement in (
            "SELECT password_hash FROM users",
            "SELECT * FROM oauth_connections",
            "SELECT * FROM server_settings",
            "SELECT * FROM user_privacy_zones",
            f"INSERT INTO background_jobs (user_id, job_type) VALUES ('{user}', 'synthetic_job')",
            f"INSERT INTO analytics_cache (user_id, cache_key, data) VALUES ('{user}', 'synthetic', '[]')",
            "UPDATE activities SET source = 'synthetic'",
            "UPDATE user_files SET id = id",
            "UPDATE users SET locale = 'de'",
            "DELETE FROM background_jobs",
            "CREATE TABLE synthetic (id int)",
            "CREATE ROLE synthetic",
        ):
            with pytest.raises(asyncpg.InsufficientPrivilegeError):
                await service.execute(statement)
    finally:
        await service.close()
        await concurrent_pool.execute("DELETE FROM background_jobs WHERE user_id = $1", user)
        await concurrent_pool.execute("DELETE FROM users WHERE id = $1", user)


def _calls() -> set[tuple[str, int]]:
    """Return the lines of the service that send a statement."""
    found = set()
    for path in service_login.SERVICE.rglob("*.py"):
        if path.is_relative_to(service_login.TESTS):
            continue
        for node in ast.walk(ast.parse(path.read_text())):
            if not isinstance(node, ast.Call) or not isinstance(node.func, ast.Attribute):
                continue
            line = (str(path.relative_to(service_login.SERVICE)), node.func.end_lineno)
            method = node.func.attr
            assert method not in ("prepare", "cursor") and not method.startswith("copy_"), (
                f"ServiceConnection does not switch to the login of the service for {method}: {line}"
            )
            if (
                method in ("execute", "executemany", "fetch", "fetchmany", "fetchrow", "fetchval")
                and ast.unparse(node.func) != "sub.fetch"
            ):
                found.add(line)
    return found


# Runs last, see pytest_collection_modifyitems: it needs the other tests.
async def test_rights_are_what_the_service_uses(request, conn):
    if request.config.args_source is not pytest.Config.ArgsSource.TESTPATHS or request.config.option.keyword:
        pytest.skip("needs the whole suite")
    missed = _calls() - service_login.reached
    assert not missed, f"No test runs these statements against the database: {sorted(missed)}"

    # A right on all columns counts as one on each of them.
    held = {
        tuple(row)
        for row in await conn.fetch(
            """SELECT c.oid::regclass::text, kind, a.attname::text
               FROM (SELECT skadia_db_role('sk_task_ml')::regrole::oid AS role) r, pg_class c
               JOIN pg_attribute a ON a.attrelid = c.oid AND NOT a.attisdropped
               CROSS JOIN unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE']) kind
               WHERE c.relnamespace IN ('public'::regnamespace, 'skadia_task'::regnamespace)
                 AND EXISTS (SELECT FROM aclexplode(c.relacl) e WHERE e.grantee = r.role AND e.privilege_type = kind AND a.attnum > 0
                             UNION ALL SELECT FROM aclexplode(a.attacl) e WHERE e.grantee = r.role AND e.privilege_type = kind)"""
        )
    }
    views = {row[0] for row in await conn.fetch("SELECT rel FROM skadia_rules.existing_view")}
    own_rights = {row[0] for row in await conn.fetch("SELECT proname::text FROM pg_proc WHERE prosecdef")}
    used = {
        tuple(row)
        for relation, right, number, functions in service_login.needed
        if not own_rights.intersection(functions)
        for row in await conn.fetch(
            """SELECT c.oid::regclass::text, $2::text, a.attname::text FROM pg_class c
               LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = $3
               WHERE c.oid = $1 AND c.relnamespace <> 'pg_catalog'::regnamespace""",
            relation,
            right,
            number,
        )
    }
    # Views come as a whole, and any column allows a lock or a count of rows.
    held = {(relation, right, None if relation in views else column) for relation, right, column in held}
    used = {(relation, right, None if relation in views else column) for relation, right, column in used}
    for relation, right, _ in {entry for entry in used if entry[2] is None and entry[0] not in views}:
        used.discard((relation, right, None))
        if not any(entry[:2] == (relation, right) for entry in used):
            columns = sorted(entry for entry in held if entry[:2] == (relation, right))
            used.update(columns[:1] or [(relation, right, None)])
    change = "change the purpose 'ml' in skadia_rules.purpose with a migration"
    assert not used - held, f"The service needs further rights, {change}: {sorted(used - held, key=str)}"
    assert not held - used, f"The service has rights it does not use, {change}: {sorted(held - used, key=str)}"

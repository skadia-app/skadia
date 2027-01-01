"""Daily series behind the changepoint detection."""

import pytest

from analytics.changepoints import detect_changepoints
from tests.conftest import seed_user


async def test_resting_hr_changepoints_read_the_daily_value(conn):
    """50 to 52 until 40 days ago, 64 to 66 since then."""
    uid = await seed_user(conn)
    await conn.execute(
        """
        INSERT INTO health_daily_summary (user_id, calendar_date, resting_heart_rate, source_type)
        SELECT $1::uuid, (NOW() AT TIME ZONE 'UTC')::date - d, CASE WHEN d < 40 THEN 64 ELSE 50 END + d % 3, 'garmin'
          FROM generate_series(1, 90) d
        """,
        uid,
    )

    found = await detect_changepoints(conn, uid, "resting_hr")

    assert len(found) == 1


async def test_training_load_changepoints_cover_all_sports(conn):
    """The load over all sports is steady; the rows of single sports are not part of the series."""
    uid = await seed_user(conn)
    await conn.execute(
        """
        INSERT INTO pmc_daily (user_id, date, ctl, sport_group)
        SELECT $1::uuid, (NOW() AT TIME ZONE 'UTC')::date - d, ctl, sport
          FROM generate_series(1, 90) d
          CROSS JOIN LATERAL (VALUES (50 + d % 3, '__combined__'),
                                     (CASE WHEN d < 40 THEN 45 ELSE 5 END, 'cycling')) r(ctl, sport)
        """,
        uid,
    )

    assert await detect_changepoints(conn, uid, "ctl") == []


@pytest.mark.parametrize("zone", ["Pacific/Kiritimati", "Pacific/Pago_Pago"])
async def test_training_load_changepoints_end_today(conn, zone):
    """The stored curve goes on without training after the account's current day."""
    uid = await seed_user(conn)
    await conn.execute("UPDATE users SET timezone = $2 WHERE id = $1::uuid", uid, zone)
    await conn.execute(
        """
        INSERT INTO pmc_daily (user_id, date, ctl, sport_group)
        SELECT $1::uuid, (NOW() AT TIME ZONE $2)::date + d, CASE WHEN d > 0 THEN 5 ELSE 50 END + abs(d) % 3, '__combined__'
          FROM generate_series(-90, 90) d
        """,
        uid,
        zone,
    )

    assert await detect_changepoints(conn, uid, "ctl") == []


async def test_hrv_changepoints_read_the_value_of_the_day(conn):
    uid = await seed_user(conn)
    await conn.execute(
        """
        INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type)
        SELECT $1::uuid, ((NOW() AT TIME ZONE 'UTC')::date - d)::timestamp AT TIME ZONE 'UTC' + INTERVAL '6 hours',
               CASE WHEN d < 40 THEN 64 ELSE 50 END + d % 3, 'garmin_fit'
          FROM generate_series(1, 90) d
        """,
        uid,
    )

    assert len(await detect_changepoints(conn, uid, "hrv_rmssd")) == 1

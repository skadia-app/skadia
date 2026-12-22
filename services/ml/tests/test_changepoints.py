"""Daily series behind the changepoint detection."""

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

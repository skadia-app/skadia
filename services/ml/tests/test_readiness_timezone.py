"""The account time zone must not depend on the zone files of the host."""

import zoneinfo

import pytest

from analytics import readiness_loaders


class _Connection:
    def __init__(self, zone: str | None) -> None:
        self.zone = zone

    async def fetchrow(self, _query: str, _user_id: str) -> dict:
        return {"timezone": self.zone}


@pytest.fixture
def no_host_zones():
    # Slim images ship no zone files, or only the current names.
    path = zoneinfo.TZPATH
    zoneinfo.reset_tzpath(to=())
    zoneinfo.ZoneInfo.clear_cache()
    yield
    zoneinfo.reset_tzpath(to=path)
    zoneinfo.ZoneInfo.clear_cache()


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("stored", "want"),
    [
        ("Europe/Berlin", "Europe/Berlin"),
        # Browsers still report these older names.
        ("Asia/Calcutta", "Asia/Calcutta"),
        ("Europe/Kiev", "Europe/Kiev"),
        ("America/Buenos_Aires", "America/Buenos_Aires"),
        ("Mars/Base", "UTC"),
        (None, "UTC"),
    ],
)
async def test_account_time_zone_without_host_zone_files(no_host_zones, stored, want):
    assert await readiness_loaders._load_user_timezone(_Connection(stored), "user") == want

import os

import asyncpg

# Queries using this condition alias the file registry as uf.
ACTIVE_FILE_SQL = "uf.status = 'active' AND uf.user_id NOT IN (SELECT id FROM users WHERE purge_started_at IS NOT NULL)"

_pool: asyncpg.Pool | None = None


async def get_pool() -> asyncpg.Pool:
    global _pool
    if _pool is None:
        _pool = await asyncpg.create_pool(os.environ["DATABASE_URL"], min_size=2, max_size=10)
    return _pool


async def is_superuser() -> bool:
    """Report whether the service works with the login of a database superuser."""
    async with (await get_pool()).acquire() as conn:
        return conn.get_settings().is_superuser == "on"


async def close_pool() -> None:
    global _pool
    pool, _pool = _pool, None
    if pool:
        await pool.close()

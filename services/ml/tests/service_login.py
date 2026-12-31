"""Runs the statements of the service with the rights of its own database login."""

from __future__ import annotations

import re
import sys
from collections.abc import Coroutine
from pathlib import Path
from typing import Any

import asyncpg

SERVICE = Path(__file__).resolve().parent.parent
TESTS = SERVICE / "tests"
DRIVER = Path(asyncpg.__file__).parent

# Settings of a connection of the tests. The database reports each statement with
# the columns it needs, and these reports would fill the log of the server.
SETTINGS = {"log_min_messages": "fatal"}

# The columns the statements of the service needed: relation, right, number of
# the column (None for any) and the functions the statement ran in.
needed: set[tuple[int, str, int | None, tuple[str, ...]]] = set()
# The lines of the service that sent a statement.
reached: set[tuple[str, int]] = set()

_PERMISSION = re.compile(
    r"\{RTEPERMISSIONINFO :relid (\d+) :inh \w+ :requiredPerms (\d+) :checkAsUser 0 "
    r":selectedCols \(b([ \d]*)\) :insertedCols \(b([ \d]*)\) :updatedCols \(b([ \d]*)\)"
)


def _caller() -> tuple[Path, int] | None:
    """Return the line that sends a statement, or None for one of the driver itself."""
    frame = sys._getframe(2)
    path = Path(frame.f_code.co_filename)
    if path.parent == DRIVER and path.name != "pool.py":
        return None
    while Path(frame.f_code.co_filename).parent == DRIVER:
        frame = frame.f_back
    return Path(frame.f_code.co_filename), frame.f_lineno


class ServiceConnection(asyncpg.Connection):
    """Works as the login of the service for the service and as the owner for tests.

    Both share connections and open transactions, so the file that sends a
    statement decides. This is set before each one: a rollback also takes back
    earlier settings.
    """

    def _process_log_message(self, fields: dict[str, str], last_query: str) -> None:
        if fields.get("M", "").startswith("rewritten parse tree"):
            context, tree = fields.get("W", ""), " ".join(fields.get("D", "").split())
            # The database checks foreign keys as the owner of the table.
            if "SELECT 1 FROM ONLY" not in context:
                functions = tuple(re.findall(r"function (\w+)\(", context))
                for relation, rights, *columns in _PERMISSION.findall(tree):
                    for bit, right, numbers in zip((2, 1, 4), ("SELECT", "INSERT", "UPDATE"), columns, strict=True):
                        if int(rights) & bit:
                            # Column numbers are stored with an offset, for the system columns.
                            for number in [int(n) - 7 for n in numbers.split()] or [None]:
                                needed.add((int(relation), right, number, functions))
                    if int(rights) & 8:
                        needed.add((int(relation), "DELETE", None, functions))
        super()._process_log_message(fields, last_query)

    async def _run(self, method: Any, caller: tuple[Path, int] | None, args: tuple, kwargs: dict) -> Any:
        if caller is not None:
            path, line = caller
            if path.is_relative_to(SERVICE) and not path.is_relative_to(TESTS):
                reached.add((str(path.relative_to(SERVICE)), line))
                if not hasattr(self, "_login"):
                    self._login = await super().fetchval("SELECT quote_ident(skadia_db_role('skadia_ml'))")
                await super().execute(
                    f"SET SESSION AUTHORIZATION {self._login}; SET search_path = skadia_task, public; "
                    "SET debug_print_rewritten = on; SET client_min_messages = log"
                )
            else:
                await super().execute(
                    "RESET debug_print_rewritten; RESET client_min_messages; "
                    "RESET SESSION AUTHORIZATION; RESET search_path"
                )
        return await method(self, *args, **kwargs)


def _with_rights_of_caller(name: str) -> Any:
    method = getattr(asyncpg.Connection, name)

    def run(self: ServiceConnection, *args: Any, **kwargs: Any) -> Coroutine:
        return self._run(method, _caller(), args, kwargs)

    return run


for _name in ("execute", "executemany", "fetch", "fetchmany", "fetchrow", "fetchval"):
    setattr(ServiceConnection, _name, _with_rights_of_caller(_name))

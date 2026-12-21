"""Shared input for the module inventory and version watch."""

from pathlib import PurePosixPath

COPIED_SOURCES = "legal/copied-sources.tsv"


def parse_copied_sources(text: str) -> list[tuple[str, str, str]]:
    lines = text.splitlines()
    if not lines or lines[0] != "module\tversion\tdirectory":
        raise ValueError(f"{COPIED_SOURCES}: invalid header")
    if len(lines) == 1:
        raise ValueError(f"{COPIED_SOURCES}: no copied sources")
    pins = []
    directories = set()
    for number, line in enumerate(lines[1:], 2):
        fields = line.split("\t")
        where = f"{COPIED_SOURCES}:{number}"
        if len(fields) != 3 or any(not f or f.strip() != f for f in fields):
            raise ValueError(f"{where}: expected module, version and directory")
        module, version, directory = fields
        path = PurePosixPath(directory)
        if (
            path.is_absolute()
            or not path.parts
            or ".." in path.parts
            or str(path) != directory
            or "\\" in directory
        ):
            raise ValueError(f"{where}: invalid repository directory {directory}")
        if directory in directories:
            raise ValueError(f"{where}: duplicate directory {directory}")
        directories.add(directory)
        pins.append((module, version, directory))
    return pins

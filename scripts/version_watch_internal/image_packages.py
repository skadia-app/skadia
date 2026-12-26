"""Debian candidates in the weekly builds and separate upstream codec series."""

import re
import subprocess
import sys

from .policy import Item, WatchError, newest, older, require_release

SERVICES = ("api", "ml")
VERSION = r"[0-9][a-zA-Z0-9.+:~-]{0,99}"
POLICY = re.compile(
    rf"^([a-z0-9][a-z0-9.+-]*):\n  Installed: ({VERSION})\n  Candidate: ({VERSION})$",
    re.MULTILINE,
)
# Keep room for the rest of the issue, including its embedded state.
MAX_ROWS = 30


def parse(text):
    if not text.endswith("\nEND\n"):
        raise WatchError("incomplete image package inventory")
    count, _, body = text.partition("\n")
    rows = POLICY.findall(body)
    packages = {name: (current, candidate) for name, current, candidate in rows}
    if not packages or str(len(packages)) != count or len(rows) != len(packages):
        raise WatchError("incomplete or invalid image package inventory")
    return packages


def inventory(root, service):
    if root is None:
        raise WatchError("image package inventories required for issue updates")
    return parse((root / f"{service}.txt").read_text())


def updates(root, service):
    rows = []
    for name, (current, candidate) in sorted(inventory(root, service).items()):
        if current == candidate:
            continue
        # The epoch, Debian revision and tilde all affect the ordering.
        command = ["dpkg", "--compare-versions", current, "lt", candidate]
        result = subprocess.run(command, check=False)
        if result.returncode == 1:
            continue
        result.check_returncode()
        rows.append(
            Item(
                f"deb-{service}-{name}",
                f"{service} / {name}",
                current,
                candidate,
                [f"{service} image"],
                "Newer Debian package at build time",
                candidate,
            )
        )
    if len(rows) <= MAX_ROWS:
        return rows
    for row in rows:
        print(f"{row.component}: {row.current} -> {row.available}", file=sys.stderr)
    # Preserve individual candidates when packages cross the display limit.
    return rows[:MAX_ROWS] + [
        Item(
            f"deb-overflow-{service}",
            f"{service} / additional updates",
            "—",
            str(len(rows) - MAX_ROWS),
            [f"{service} image"],
            "See the full list in the version watch log",
            {row.key: row.available for row in rows[MAX_ROWS:]},
        )
    ]


def latest_ffmpeg(listing):
    return newest(re.findall(r'href="ffmpeg-(\d+(?:\.\d+)+)\.tar\.xz"', listing), "FFmpeg")


def release_line(version):
    numbers = require_release(version, "codec")
    if len(numbers) < 2:
        raise WatchError("missing codec minor version")
    return f"{numbers[0]}.{numbers[1]}"


def series(root, codec, latest):
    pattern = r"libjxl\d+(?:\.\d+)*" if codec == "libjxl" else "ffmpeg"
    found = {}
    for service in SERVICES:
        versions = [
            current
            for name, (current, _) in inventory(root, service).items()
            if re.fullmatch(pattern, name)
        ]
        if len(versions) != 1:
            raise WatchError(f"{service}: expected one {codec} runtime package")
        match = re.match(r"^(?:\d+:)?(\d+\.\d+)(?:[.+~-]|$)", versions[0])
        if not match:
            raise WatchError(f"{service}: unknown {codec} version format")
        found.setdefault(match[1], []).append(f"{service} image")
    line = release_line(latest)
    rows = older(
        found,
        line,
        f"upstream-{codec}",
        f"{'FFmpeg' if codec == 'ffmpeg' else codec} upstream series",
        "Informational only. Debian updates are tracked separately.",
    )
    for row in rows:
        row.signal = line
    return rows


def checks(root):
    return [
        ("API Debian packages", lambda repo, net: updates(root, "api")),
        ("ML Debian packages", lambda repo, net: updates(root, "ml")),
        (
            "FFmpeg series",
            lambda repo, net: series(
                root, "ffmpeg", latest_ffmpeg(net.text("https://ffmpeg.org/releases/"))
            ),
        ),
        (
            "libjxl series",
            lambda repo, net: series(
                root,
                "libjxl",
                net.github("repos/libjxl/libjxl/releases/latest")["tag_name"],
            ),
        ),
    ]

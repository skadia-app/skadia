"""Compare two source trees with the same tools. Only tool failures exit nonzero."""

import json
import os
import subprocess
import sys
from collections import Counter
from dataclasses import dataclass
from difflib import SequenceMatcher
from functools import cache
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import quote

TOOLS = Path(__file__).resolve().parent
BIN = TOOLS / "node_modules/.bin"
FRONTEND = Path("frontend")
BIOME = Path.cwd() / FRONTEND / "node_modules/.bin/biome"
LIMIT = 10


@dataclass(frozen=True)
class Hint:
    rule: str
    path: str
    line: int
    message: str
    identity: str = ""
    other: tuple[str, int] | None = None


def run(root, *args, env=None):
    return subprocess.check_output(args, cwd=root, text=True, env=env)


def changed_lines(base, head, name):
    """One-based head lines outside the unchanged blocks in this file."""
    original = base / name
    before = original.read_bytes().splitlines() if original.is_file() else []
    after = (head / name).read_bytes().splitlines()
    if before == after:
        return set()
    changed = set(range(1, len(after) + 1))
    for block in SequenceMatcher(None, before, after, autojunk=False).get_matching_blocks():
        changed.difference_update(range(block.b + 1, block.b + block.size + 1))
    return changed


def clones(base, head, changed):
    # Compare against all files, including unchanged sources of a new copy.
    with TemporaryDirectory() as output:
        args = [
            BIN / "jscpd",
            "--format",
            "go,python,typescript,tsx",
            "--min-lines",
            "12",
            "--min-tokens",
            "100",
            "--fail-on-empty",
            "--ignore",
            "**/*_test.go,**/*.test.*,**/__tests__/**,**/tests/**,**/*generated*",
            "--baseline",
            Path(output) / "baseline.json",
            "--output",
            output,
            "--reporters",
            "json",
            "services/api",
            "frontend/src",
            "services/ml",
        ]
        run(base, *args, "--update-baseline")
        run(head, *args)
        pairs = json.loads((Path(output) / "jscpd-report.json").read_text())["duplicates"]
        # The baseline counts fingerprints. With a third copy the new flag
        # can land on an old pair, so assign it to the changed occurrence.
        new = Counter(pair["fragment"] for pair in pairs if pair["isNew"])
        for pair in pairs:
            fragment = pair["fragment"]
            if not new[fragment]:
                continue
            first, second = pair["firstFile"], pair["secondFile"]
            for side in (first, second):
                if not changed(side["name"]).isdisjoint(range(side["start"], side["end"] + 1)):
                    break
            else:
                continue
            if side is second:
                first, second = second, first
            new[fragment] -= 1
            other = second["name"], second["start"]
            yield Hint(
                "Duplicate",
                first["name"],
                first["start"],
                f"{pair['lines']} lines also at {other[0]}:{other[1]}. Consider sharing the logic.",
                other=other,
            )


def go(root):
    for tool, metric, limit in (("gocognit", "cognitive", 20), ("gocyclo", "cyclomatic", 15)):
        binary = run(TOOLS.parent / "tools", "go", "tool", "-n", tool).strip()
        scores = run(root, binary, "-ignore", r"(_test|_generated)\.go$", "services/api")
        for record in scores.splitlines():
            score, _, function, position = record.split(" ", 3)
            if int(score) > limit:
                path, line, _ = position.rsplit(":", 2)
                yield Hint(
                    tool,
                    path,
                    int(line),
                    f"{function} has {metric} complexity {score} (limit {limit}).",
                    function,
                )


def frontend(root):
    cwd = root / FRONTEND
    result = json.loads(
        run(
            cwd,
            BIOME,
            "lint",
            "--reporter=json",
            "--max-diagnostics=none",
            "--only=complexity/noExcessiveCognitiveComplexity",
            "--only=complexity/noUselessTernary",
            "--only=complexity/useOptionalChain",
            "--only=complexity/noUselessUndefinedInitialization",
            "src",
        )
    )
    for issue in result["diagnostics"]:
        loc = issue["location"]
        yield Hint(
            issue["category"].split("/")[-1],
            str(FRONTEND / loc["path"]),
            loc["start"]["line"],
            issue["message"],
        )

    kinds = {
        "files": "file",
        "exports": "export",
        "types": "type",
        "dependencies": "dependency",
        "devDependencies": "development dependency",
    }
    result = json.loads(
        run(
            cwd,
            BIN / "knip",
            "--tsConfig",
            "tsconfig.app.json",
            "--reporter",
            "json",
            "--no-config-hints",
            "--no-exit-code",
            "--include",
            ",".join(kinds),
            # Select the pinned portable parser even on CPUs without AVX2.
            env={**os.environ, "NAPI_RS_FORCE_WASI": "true"},
        )
    )
    for issue in result["issues"]:
        for kind, label in kinds.items():
            for item in issue[kind]:
                yield Hint(
                    f"Unused {label}",
                    str(FRONTEND / issue["file"]),
                    item.get("line", 1),
                    f"Check whether {item['name']} is still needed.",
                    item["name"],
                )


def python(root):
    issues = json.loads(
        run(
            root,
            "ruff",
            "check",
            "--select",
            "SIM,C901",
            "--output-format=json",
            "--exit-zero",
            "--no-cache",
            "services/ml",
        )
    )
    for issue in issues:
        path = Path(issue["filename"]).relative_to(root)
        # C901 describes the function as `name`, even when parameters change.
        identity = (
            issue["message"].partition("`")[2].partition("`")[0] if issue["code"] == "C901" else ""
        )
        yield Hint(issue["code"], str(path), issue["location"]["row"], issue["message"], identity)


def findings(root):
    for scan in (go, frontend, python):
        for hint in scan(root):
            path = Path(hint.path)
            if (
                "generated" in path.name
                or "tests" in path.parts
                or "__tests__" in path.parts
                or ".test." in path.name
            ):
                continue
            yield hint


def new_findings(base, head):
    # Line numbers move. Match symbols by name and local lint findings by the
    # offending line. Count repeats so a second identical issue is still new.
    def key(root, hint):
        identity = (
            hint.identity or (root / hint.path).read_text().splitlines()[hint.line - 1].strip()
        )
        return hint.rule, hint.path, identity

    @cache
    def changed(path):
        return changed_lines(base, head, path)

    old = Counter(key(base, hint) for hint in findings(base))
    # Reserve the baseline for unchanged occurrences before looking at newly
    # inserted ones, even when the insertion comes first in the file.
    for hint in sorted(findings(head), key=lambda h: h.line in changed(h.path)):
        match = key(head, hint)
        if old[match]:
            old[match] -= 1
        else:
            yield hint
    yield from clones(base, head, changed)


def escape(value):
    return value.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


def report(hints):
    url = f"{os.getenv('GITHUB_SERVER_URL')}/{os.getenv('GITHUB_REPOSITORY')}/blob/{os.getenv('GITHUB_SHA')}"
    label = "finding" if len(hints) == 1 else "findings"
    summary = [f"### Maintainability — {len(hints)} new {label}", ""]
    for hint in hints[:LIMIT]:
        path = escape(hint.path).replace(":", "%3A").replace(",", "%2C")
        print(
            f"::warning file={path},line={hint.line},title={escape(hint.rule)}::{escape(hint.message)}"
        )
        locations = [(hint.path, hint.line)]
        if hint.other:
            locations.append(hint.other)
        links = []
        for name, line in locations:
            safe = quote(name)
            links.append(f"[{safe}:{line}]({url}/{safe}#L{line})")
        summary.append(f"- {hint.rule} — " + " and ".join(links))
    if len(hints) > LIMIT:
        summary.append(f"\nShowing the first {LIMIT} findings.")
    if "GITHUB_STEP_SUMMARY" in os.environ:
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as out:
            print(*summary, sep="\n", file=out)


if __name__ == "__main__":
    report(
        sorted(
            new_findings(Path(sys.argv[1]).resolve(), Path.cwd()),
            key=lambda h: (h.path, h.line, h.rule),
        )
    )

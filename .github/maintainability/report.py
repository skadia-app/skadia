"""Compare the working tree with its branch point, or with an extracted base tree."""

import argparse
import json
import os
import re
import subprocess
import sys
import tarfile
from collections import Counter, defaultdict
from dataclasses import dataclass, replace
from difflib import SequenceMatcher
from functools import cache
from pathlib import Path
from tempfile import TemporaryDirectory, TemporaryFile
from urllib.parse import quote

TOOLS = Path(__file__).resolve().parent
BIN = TOOLS / "node_modules/.bin"
FRONTEND = Path("frontend")
BIOME = Path.cwd() / FRONTEND / "node_modules/.bin/biome"
LIMIT = 10
GROWTH = 5


@dataclass(frozen=True)
class Hint:
    rule: str
    path: str
    line: int
    message: str
    identity: str = ""
    other: tuple[str, int] | None = None
    score: int = 0


def run(root, *args, env=None):
    return subprocess.check_output(args, cwd=root, text=True, env=env, timeout=180)


def changes(base, head, name):
    """Changed head lines and their old counterparts for one-to-one edits."""
    original = base / name
    before = original.read_bytes().splitlines() if original.is_file() else []
    after = (head / name).read_bytes().splitlines()
    if before == after:
        return set(), {}
    changed, positions = set(), {}
    for tag, a, b, c, d in SequenceMatcher(None, before, after, autojunk=False).get_opcodes():
        if tag != "equal":
            changed.update(range(c + 1, d + 1))
        if tag == "equal" or (tag == "replace" and b - a == d - c == 1):
            positions.update(zip(range(c + 1, d + 1), range(a + 1, b + 1)))
    return changed, positions


def clones(base, head, changed):
    # Compare against all files, including unchanged sources of a new copy.
    with TemporaryDirectory() as output:
        args = [
            BIN / "jscpd",
            "--format",
            "go,python,typescript,tsx",
            "--min-lines",
            "8",
            "--min-tokens",
            "70",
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
        locations = defaultdict(dict)
        for pair in pairs:
            fragment = pair["fragment"]
            if new[fragment]:
                for side in (pair["firstFile"], pair["secondFile"]):
                    locations[fragment][side["name"], side["start"], side["end"]] = pair["lines"]

        for fragment, copies in locations.items():

            def touched(location):
                path, start, end = location
                return not changed(path)[0].isdisjoint(range(start, end + 1))

            # Prefer an unchanged reference. Each added location can be the
            # subject of at most one warning, even in a star of clone pairs.
            source = min(copies, key=touched)
            for location in copies:
                if location == source or not touched(location):
                    continue
                path, start, _ = location
                yield Hint(
                    "Duplicate",
                    path,
                    start,
                    f"{copies[location]} lines also at {source[0]}:{source[1]}. Consider sharing the logic.",
                    other=source[:2],
                )
                new[fragment] -= 1
                if not new[fragment]:
                    break


def go(root):
    binary = run(TOOLS.parent / "tools", "go", "tool", "-n", "gocognit").strip()
    scores = run(root, binary, "-json", "-ignore", r"(_test|_generated)\.go$", "services/api")
    for item in json.loads(scores) or []:
        score, name, pos = item["Complexity"], item["FuncName"], item["Pos"]
        if score > 20:
            yield Hint(
                "gocognit",
                pos["Filename"],
                pos["Line"],
                f"{name} has cognitive complexity {score} (limit 20).",
                f"{item['PkgName']}.{name}",
                score=score,
            )


def frontend_symbol(path, location):
    # The diagnostic spans the name for declarations and methods, but the
    # arrow for a lambda. Only identify arrows assigned to a named binding.
    lines = path.read_text().splitlines()
    start, end = location["start"], location["end"]
    line = start["line"] - 1
    token = lines[line][start["column"] - 1 : end["column"] - 1].strip()
    if re.fullmatch(r"[\w$]+", token) and token != "function":
        return token
    if token == "=>":
        prefix = "\n".join([*lines[:line], lines[line][: start["column"] - 1]])
        match = re.search(
            r"\b(?:const|let|var)\s+([\w$]+)\s*=\s*(?:async\s+)?(?:\([^()]*\)|[\w$]+)\s*$",
            prefix,
        )
        if match:
            return match[1]
    return ""


def biome(root):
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
        rule = issue["category"].split("/")[-1]
        line, message = loc["start"]["line"], issue["message"]
        score, name = 0, ""
        if rule == "noExcessiveCognitiveComplexity":
            score = int(re.search(r"complexity of (\d+)", message)[1])
            name = frontend_symbol(cwd / loc["path"], loc)
        yield Hint(rule, str(FRONTEND / loc["path"]), line, message, name, score=score)


def knip(root):
    kinds = {
        "files": "file",
        "exports": "export",
        "types": "type",
        "dependencies": "dependency",
        "devDependencies": "development dependency",
    }
    result = json.loads(
        run(
            root / FRONTEND,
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
                    (
                        f"Check whether {item['name']} needs to be exported."
                        if kind in {"exports", "types"}
                        else f"Check whether {item['name']} is still needed."
                    ),
                    item["name"],
                )


def ruff(root):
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
        message, rule = issue["message"], issue["code"]
        score, name = 0, ""
        if rule == "C901":
            name, number = re.search(r"`([^`]+)`.*\((\d+) >", message).groups()
            score = int(number)
        yield Hint(rule, str(path), issue["location"]["row"], message, name, score=score)


def findings(scan, root):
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


def unchanged_renames(base, head, before, after, scope):
    # Extracted trees have no rename metadata. Only pair unique removed and
    # added files with identical bytes; copies and ambiguous moves stay new.
    def missing_files(root, other, hints):
        contents = defaultdict(list)
        for name in sorted({hint.path for hint in hints}):
            source, counterpart = root / name, other / name
            if (
                source.is_file()
                and not source.is_symlink()
                and not counterpart.exists()
                and not counterpart.is_symlink()
            ):
                contents[source.read_bytes()].append(name)
        return contents

    try:
        removed = missing_files(base, head, before)
        added = missing_files(head, base, after)
    except OSError:
        return {}
    candidates = {
        content: (removed[content][0], destinations[0])
        for content, destinations in added.items()
        if len(destinations) == len(removed.get(content, ())) == 1
    }
    if not candidates:
        return {}
    sizes = {len(content) for content in candidates}
    ignored = {
        ".git",
        ".mypy_cache",
        ".pytest_cache",
        ".ruff_cache",
        ".venv",
        "__pycache__",
        "node_modules",
    }

    def fail(error):
        raise error

    def count_contents(root):
        counts = Counter()
        for folder, directories, filenames in (root / scope).walk(on_error=fail):
            directories[:] = [name for name in directories if name not in ignored]
            for name in filenames:
                path = folder / name
                if not path.is_symlink() and path.is_file() and path.stat().st_size in sizes:
                    content = path.read_bytes()
                    if content in candidates:
                        counts[content] += 1
        return counts

    # Clean files are candidates too. An unreadable subtree cannot prove
    # uniqueness, so fall back to the ordinary diagnostic comparison.
    try:
        old_counts, new_counts = count_contents(base), count_contents(head)
    except OSError:
        return {}
    return {
        destination: source
        for content, (source, destination) in candidates.items()
        if old_counts[content] == new_counts[content] == 1
    }


def compare(scan, base, head, changed, *, rename_scope=None):
    # Anchor local lint findings to corresponding lines, including a single
    # edited line. Named symbols can move independently of line alignment.
    before, after = list(findings(scan, base)), list(findings(scan, head))
    renames = unchanged_renames(base, head, before, after, rename_scope) if rename_scope else {}
    old = defaultdict(list)
    for hint in before:
        old[hint.rule, hint.path, hint.identity or hint.line].append(hint)
    pending = []
    for hint in sorted(after, key=lambda h: h.line in changed(h.path)[0]):
        touched, positions = changed(hint.path)
        path = renames.get(hint.path, hint.path)
        line = (
            hint.line
            if hint.path in renames
            else positions.get(hint.line, None if hint.line in touched else hint.line)
        )
        matches = old[hint.rule, path, hint.identity or line]
        if matches:
            previous = min(matches, key=lambda h: abs(h.line - (line or hint.line)))
            matches.remove(previous)
            yield from growth(previous, hint)
        else:
            pending.append(hint)

    # Only match unambiguous moves after resolving same-file names.
    removed = defaultdict(list)
    for group in old.values():
        for hint in group:
            if hint.score and hint.identity:
                removed[hint.rule, hint.identity].append(hint)
    counts = Counter((h.rule, h.identity) for h in pending)
    for hint in pending:
        symbol = hint.rule, hint.identity
        candidates = removed[symbol]
        if len(candidates) == counts[symbol] == 1:
            yield from growth(candidates[0], hint)
        else:
            yield hint


def growth(previous, current):
    if current.score - previous.score >= GROWTH:
        yield replace(current, message=f"{current.message} Previously {previous.score}.")


def analyze(base, head):
    @cache
    def changed(path):
        return changes(base, head, path)

    # Unused-code diagnostics depend on references throughout the project.
    # Byte equality is enough to compare local lint findings, not usage.
    rename_scopes = {go: "services/api", biome: "frontend/src", ruff: "services/ml"}
    hints, failures = [], []
    for scan in (clones, go, biome, knip, ruff):
        try:
            results = (
                clones(base, head, changed)
                if scan is clones
                else compare(scan, base, head, changed, rename_scope=rename_scopes.get(scan))
            )
            # Publish a tool's results only after both trees were processed.
            completed = list(results)
        except (
            OSError,
            subprocess.SubprocessError,
            ValueError,
            LookupError,
            TypeError,
            AttributeError,
        ) as exc:
            failures.append(f"{scan.__name__} failed: {exc}")
        else:
            hints.extend(completed)
    hints.sort(key=lambda h: (h.other is None, -h.score, h.path, h.line, h.rule))
    return hints, failures


def escape(value):
    return value.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


def report(hints, failures):
    if "GITHUB_STEP_SUMMARY" not in os.environ:
        for failure in failures:
            print(f"WARNING: {failure}", file=sys.stderr)
        for hint in hints:
            print(f"{hint.path}:{hint.line} [{hint.rule}] {hint.message}")
        print(f"{len(hints)} new findings, {len(failures)} failed checks")
        return

    if failures:
        print(
            f"::warning title=Incomplete maintainability analysis::{escape(' | '.join(failures))}"
        )
    url = f"{os.getenv('GITHUB_SERVER_URL')}/{os.getenv('GITHUB_REPOSITORY')}/blob/{os.getenv('GITHUB_SHA')}"
    label = "finding" if len(hints) == 1 else "findings"
    summary = [f"### Maintainability — {len(hints)} new {label}", ""]
    if failures:
        summary.append(f"**Incomplete analysis** — {len(failures)} failed checks. See warnings.")
    for i, hint in enumerate(hints):
        path = escape(hint.path).replace(":", "%3A").replace(",", "%2C")
        if i < LIMIT - bool(failures):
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
        metric = f" ({hint.score})" if hint.score else ""
        summary.append(f"- {hint.rule}{metric} — " + " and ".join(links))
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as out:
        print(*summary, sep="\n", file=out)


def main():
    parser = argparse.ArgumentParser(
        description=__doc__,
        epilog=(
            "Run from the repository root with Go, Ruff and Node available. "
            "Install dependencies with npm ci --ignore-scripts in frontend and .github/maintainability."
        ),
    )
    base = parser.add_mutually_exclusive_group()
    base.add_argument("directory", nargs="?", type=Path, help="already extracted base tree")
    base.add_argument(
        "--base", default="origin/main", help="branch or commit (default: origin/main)"
    )
    args = parser.parse_args()
    head = Path.cwd()
    if args.directory:
        report(*analyze(args.directory.resolve(), head))
        return
    revision = run(head, "git", "merge-base", "HEAD", args.base).strip()
    with TemporaryDirectory() as tmp:
        base = Path(tmp)
        paths = [".gitignore", "services/api", "services/ml", "frontend"]
        with TemporaryFile() as archive:
            subprocess.run(
                ["git", "archive", revision, *paths], stdout=archive, check=True, timeout=180
            )
            archive.seek(0)
            with tarfile.open(fileobj=archive) as source:
                source.extractall(base, filter="data")
        modules = head / "frontend/node_modules"
        if modules.is_dir():
            (base / "frontend/node_modules").symlink_to(modules)
        report(*analyze(base, head))


if __name__ == "__main__":
    main()

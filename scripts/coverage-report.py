#!/usr/bin/env python3
"""Merge Cobertura coverage reports and summarise them for a CI job.

Usage:
    coverage-report.py --out-dir DIR [--diff-base REV] LANGUAGE=FILE[,FILE...] ...

Each LANGUAGE=FILE argument names the Cobertura XML reports of one language,
for example ``Go=go.xml`` or ``TypeScript=shard-1.xml,shard-2.xml``. Reports
of one language are added up line by line (the hits of a line are summed),
so the reports of test shards that each list every source file merge into
one. File names are rewritten relative to the repository root (the current
directory), using the report's <source> entries.

For every language the script writes DIR/<language>.xml, a Cobertura report
with repository-relative file names, and prints a Markdown summary: the line
coverage per language and, with --diff-base, the coverage of the lines that
were added or changed since that revision. A line counts when the report
lists it, that is when it holds code; it is covered when its hits are above
zero. The figures are a report, not a gate: the script fails on unreadable
input or on a report file that is not in the repository; a failing git diff
leaves out only the changed lines.
"""

from __future__ import annotations

import argparse
import os
import re
import subprocess
import sys
import xml.etree.ElementTree as ET
from collections import defaultdict
from pathlib import Path

# File -> line number -> hits.
Lines = dict[str, dict[int, int]]

HUNK = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")


def repo_relative(filename: str, sources: list[str], root: Path) -> str:
    """Return filename relative to root, resolved against the report's sources.

    The first source under which the file exists in the repository wins; a
    report without sources names files relative to the root.
    """
    for base in sources or [str(root)]:
        candidate = Path(base) / filename
        if not candidate.is_absolute():
            candidate = root / candidate
        rel = os.path.relpath(candidate, root)
        if rel != ".." and not rel.startswith("../") and (root / rel).is_file():
            return Path(rel).as_posix()
    raise ValueError(
        f"{filename}: no such file in the repository for sources {sources}"
    )


def read_cobertura(path: Path, root: Path, lines: Lines) -> None:
    """Add the line hits of one Cobertura report to lines."""
    tree = ET.parse(path)
    sources = [s.text.strip() for s in tree.iter("source") if s.text and s.text.strip()]
    for cls in tree.iter("class"):
        name = repo_relative(cls.get("filename", ""), sources, root)
        file_lines = lines.setdefault(name, {})
        # Only the class's own <lines>; method entries repeat them.
        for line in cls.findall("./lines/line"):
            number = int(line.get("number", "0"))
            hits = int(float(line.get("hits", "0")))
            file_lines[number] = file_lines.get(number, 0) + hits


def write_cobertura(lines: Lines, path: Path) -> None:
    """Write lines as a Cobertura report with one package per directory."""
    valid, covered = totals(lines)
    coverage = ET.Element(
        "coverage",
        {
            "line-rate": rate(covered, valid),
            "branch-rate": "0",
            "lines-covered": str(covered),
            "lines-valid": str(valid),
            "branches-covered": "0",
            "branches-valid": "0",
            "complexity": "0",
            "version": "",
            "timestamp": "0",
        },
    )
    ET.SubElement(ET.SubElement(coverage, "sources"), "source").text = "."
    packages = ET.SubElement(coverage, "packages")
    by_dir: dict[str, list[str]] = defaultdict(list)
    for name in lines:
        by_dir[Path(name).parent.as_posix()].append(name)
    for directory in sorted(by_dir):
        files = {name: lines[name] for name in by_dir[directory]}
        v, c = totals(files)
        package = ET.SubElement(
            packages,
            "package",
            {
                "name": directory,
                "line-rate": rate(c, v),
                "branch-rate": "0",
                "complexity": "0",
            },
        )
        classes = ET.SubElement(package, "classes")
        for name in sorted(files):
            v, c = totals({name: files[name]})
            cls = ET.SubElement(
                classes,
                "class",
                {
                    "name": name,
                    "filename": name,
                    "line-rate": rate(c, v),
                    "branch-rate": "0",
                    "complexity": "0",
                },
            )
            ET.SubElement(cls, "methods")
            line_list = ET.SubElement(cls, "lines")
            for number in sorted(files[name]):
                ET.SubElement(
                    line_list,
                    "line",
                    {
                        "number": str(number),
                        "hits": str(files[name][number]),
                        "branch": "false",
                    },
                )
    ET.ElementTree(coverage).write(path, encoding="utf-8", xml_declaration=True)


def totals(lines: Lines) -> tuple[int, int]:
    valid = sum(len(file_lines) for file_lines in lines.values())
    covered = sum(
        1 for file_lines in lines.values() for hits in file_lines.values() if hits > 0
    )
    return valid, covered


def rate(covered: int, valid: int) -> str:
    return f"{covered / valid:.4f}" if valid else "0"


def percent(covered: int, valid: int) -> str:
    return f"{100 * covered / valid:.1f} %" if valid else "–"


def changed_lines(base: str) -> dict[str, set[int]]:
    """Return the lines added or changed since base, per repository file."""
    diff = subprocess.run(
        [
            "git",
            "-c",
            "core.quotePath=false",
            "diff",
            "--unified=0",
            "--no-color",
            "--no-ext-diff",
            "--no-renames",
            "--diff-filter=AM",
            base,
            "HEAD",
        ],
        check=True,
        capture_output=True,
        text=True,
        # The diff holds the bytes of the files, which need not be UTF-8.
        encoding="utf-8",
        errors="surrogateescape",
    ).stdout
    changed: dict[str, set[int]] = defaultdict(set)
    current = None
    in_header = False
    for line in diff.splitlines():
        if line.startswith("diff --git "):
            current, in_header = None, True
        elif in_header and line.startswith("+++ "):
            # Git ends a file name that holds a space with a tab.
            name = line[4:].rstrip("\t")
            current = name[2:] if name.startswith("b/") else None
        elif m := HUNK.match(line):
            in_header = False
            if current:
                start, count = int(m.group(1)), int(m.group(2) or "1")
                changed[current].update(range(start, start + count))
    return changed


def cell(text: str) -> str:
    """Return text as a Markdown table cell in code style."""
    return "`" + text.replace("`", "'").replace("|", "\\|") + "`"


def line_ranges(numbers: list[int]) -> str:
    """Render sorted line numbers as compact ranges, e.g. 3-5, 9."""
    parts = []
    start = prev = numbers[0]
    for n in numbers[1:] + [None]:
        if n is not None and n == prev + 1:
            prev = n
            continue
        parts.append(f"{start}" if start == prev else f"{start}-{prev}")
        if n is not None:
            start = prev = n
    return ", ".join(parts)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--out-dir", required=True, type=Path)
    parser.add_argument(
        "--diff-base", help="revision to compute the coverage of changed lines against"
    )
    parser.add_argument("reports", nargs="+", metavar="LANGUAGE=FILE[,FILE...]")
    args = parser.parse_args()

    root = Path.cwd()
    args.out_dir.mkdir(parents=True, exist_ok=True)
    merged: dict[str, Lines] = {}
    for spec in args.reports:
        language, sep, files = spec.partition("=")
        if not sep or not language or not files:
            parser.error(f"expected LANGUAGE=FILE[,FILE...], got {spec!r}")
        lines: Lines = {}
        for name in files.split(","):
            read_cobertura(Path(name), root, lines)
        merged[language] = lines
        write_cobertura(lines, args.out_dir / f"{language.lower()}.xml")

    out = [
        "## Coverage",
        "",
        "| Language | Lines | Covered | Coverage |",
        "|---|---:|---:|---:|",
    ]
    for language, lines in merged.items():
        valid, covered = totals(lines)
        out.append(f"| {language} | {valid} | {covered} | {percent(covered, valid)} |")

    changed = None
    if args.diff_base:
        try:
            changed = changed_lines(args.diff_base)
        except subprocess.CalledProcessError as err:
            out += [
                "",
                f"Changed lines not computed: git diff failed ({err.stderr.strip()}).",
            ]
    if changed is not None:
        out += [
            "",
            "### Changed lines",
            "",
            "Added or changed lines that hold code.",
            "",
            "| Language | Lines | Covered | Coverage |",
            "|---|---:|---:|---:|",
        ]
        uncovered: list[tuple[str, list[int]]] = []
        for language, lines in merged.items():
            valid = covered = 0
            for name, numbers in changed.items():
                file_lines = lines.get(name, {})
                hit = [n for n in sorted(numbers) if n in file_lines]
                valid += len(hit)
                missed = [n for n in hit if file_lines[n] == 0]
                covered += len(hit) - len(missed)
                if missed:
                    uncovered.append((name, missed))
            out.append(
                f"| {language} | {valid} | {covered} | {percent(covered, valid)} |"
            )
        if uncovered:
            out += [
                "",
                "<details><summary>Changed lines without coverage</summary>",
                "",
            ]
            for name, missed in sorted(uncovered):
                out.append(f"- {cell(name)}: {line_ranges(missed)}")
            out += ["", "</details>"]

    for language, lines in merged.items():
        by_dir: dict[str, Lines] = defaultdict(dict)
        for name, file_lines in lines.items():
            by_dir[Path(name).parent.as_posix()][name] = file_lines
        out += [
            "",
            f"<details><summary>{language} by directory</summary>",
            "",
            "| Directory | Lines | Coverage |",
            "|---|---:|---:|",
        ]
        for directory in sorted(by_dir):
            valid, covered = totals(by_dir[directory])
            out.append(f"| {cell(directory)} | {valid} | {percent(covered, valid)} |")
        out += ["", "</details>"]

    print("\n".join(out))
    return 0


if __name__ == "__main__":
    sys.exit(main())

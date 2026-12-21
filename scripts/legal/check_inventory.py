"""Report empty inventories and missing npm metadata, including on partial runs."""

import os
import sys
from pathlib import Path


def check(directory: Path, names: list[str]) -> int:
    summary = ["### Third-party inventory", "", "| File | Rows | Missing metadata |", "|---|---:|---:|"]
    errors = []
    for name in names:
        path = directory / name
        rows = path.read_text().splitlines()[1:] if path.is_file() else []
        if not rows:
            errors.append(f"{name}: no data rows")
        missing = 0
        for line in rows:
            fields = line.split("\t")
            if name == "npm-frontend.tsv" and fields[2] == "UNKNOWN":
                missing += 1
                errors.append(f"{name}: unknown license for {fields[0]}@{fields[1]}")
            elif name == "go-api-modules.tsv" and fields[3] == "-":
                missing += 1
            elif name == "python-ml-direct.tsv" and not fields[3].strip():
                missing += 1
        label = {
            "npm-frontend.tsv": "unknown license",
            "go-api-modules.tsv": "no notice file",
            "python-ml-direct.tsv": "no license metadata",
        }.get(name)
        detail = f"{missing} ({label})" if label else "—"
        summary.append(f"| {name} | {len(rows)} | {detail} |")
    if target := os.getenv("GITHUB_STEP_SUMMARY"):
        with Path(target).open("a") as output:
            print(*summary, sep="\n", file=output)
    for error in errors:
        if os.getenv("GITHUB_ACTIONS") == "true":
            error = "::error::" + error.replace("%", "%25")
        print(error, file=sys.stderr)
    return int(bool(errors))


if __name__ == "__main__":
    sys.exit(check(Path(sys.argv[1]), sys.argv[2:]))

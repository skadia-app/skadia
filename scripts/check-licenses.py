#!/usr/bin/env python3
"""Check dependency licences against the allow list and the exceptions.

Usage:
  check-licenses.py --sbom <sbom.json>     SPDX SBOM of the dependency graph
  check-licenses.py --packages <file.tsv>  lines "<package URL>\t<expression>"

Options:
  --allowed <file>      default .github/licenses/allowed.txt
  --exceptions <file>   default .github/licenses/exceptions.txt
  --summary <file>      append a Markdown report (e.g. $GITHUB_STEP_SUMMARY)

A licence expression passes when it can be satisfied with the allowed
SPDX identifiers (case-insensitive; "X+" means "X-or-later"): "A OR B"
needs one side, "A AND B" both. "A WITH X" counts as A: a licence
exception only adds permissions. A package listed in the exceptions passes whatever its
licence. GitHub Actions and Python packages in an SBOM are skipped: the
former run only in CI, the latter are checked from the built ML image
(--packages). Exit status 1 when a package fails, 2 on bad input.
"""

import argparse
import json
import re
import sys

SKIPPED_SBOM_TYPES = ("pkg:githubactions/", "pkg:pypi/")
NO_LICENCE = {"", "NONE", "NOASSERTION"}


def read_list(path):
    with open(path, encoding="utf-8") as f:
        return [
            line.strip()
            for line in f
            if line.strip() and not line.lstrip().startswith("#")
        ]


def purl_base(purl):
    """Package URL without version, qualifiers and subpath."""
    return re.split(r"[@?#]", purl, maxsplit=1)[0]


def is_excepted(purl, exceptions):
    for entry in exceptions:
        if "@" in entry:
            if re.split(r"[?#]", purl, maxsplit=1)[0] == entry:
                return True
        elif purl_base(purl) == entry:
            return True
    return False


def licence_allowed(identifier, allowed):
    """Case-insensitive match; "X+" is the old form of "X-or-later"."""
    folded = {entry.lower() for entry in allowed}
    name = identifier.lower()
    if name.endswith("+"):
        name = name[:-1] + "-or-later"
    return name in folded


def tokenize(expression):
    return re.findall(r"\(|\)|[^\s()]+", expression)


def satisfiable(expression, allowed):
    """Evaluate an SPDX expression; AND binds tighter than OR."""
    tokens = tokenize(expression)
    pos = 0

    def peek():
        return tokens[pos] if pos < len(tokens) else None

    def take():
        nonlocal pos
        token = peek()
        pos += 1
        return token

    def primary():
        token = take()
        if token is None:
            raise ValueError("unexpected end")
        if token == "(":
            value = disjunction()
            if take() != ")":
                raise ValueError("missing )")
            return value
        if token.upper() in ("AND", "OR", "WITH", ")"):
            raise ValueError(f"unexpected {token}")
        if peek() is not None and peek().upper() == "WITH":
            take()
            exception = take()
            if exception is None or exception in ("(", ")"):
                raise ValueError("WITH without an exception")
        return licence_allowed(token, allowed)

    def conjunction():
        value = primary()
        while peek() is not None and peek().upper() == "AND":
            take()
            value = primary() and value
        return value

    def disjunction():
        value = conjunction()
        while peek() is not None and peek().upper() == "OR":
            take()
            value = conjunction() or value
        return value

    result = disjunction()
    if peek() is not None:
        raise ValueError(f"unexpected {peek()}")
    return result


def packages_from_sbom(path):
    with open(path, encoding="utf-8") as f:
        data = json.load(f)
    for package in data.get("sbom", data).get("packages", []):
        purls = [
            ref.get("referenceLocator", "")
            for ref in package.get("externalRefs", [])
            if ref.get("referenceType") == "purl"
        ]
        if not purls:
            continue  # the repository itself
        expression = package.get("licenseConcluded") or ""
        if expression.strip() in NO_LICENCE:
            expression = package.get("licenseDeclared") or ""
        if purls[0].startswith(SKIPPED_SBOM_TYPES):
            continue
        yield purls[0], expression


def packages_from_tsv(path):
    with open(path, encoding="utf-8") as f:
        for number, line in enumerate(f, 1):
            line = line.rstrip("\n")
            if not line:
                continue
            fields = line.split("\t")
            if len(fields) < 2:
                raise ValueError(f"{path}:{number}: expected two fields")
            yield fields[0], fields[1]


def main():
    parser = argparse.ArgumentParser()
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--sbom")
    source.add_argument("--packages")
    parser.add_argument("--allowed", default=".github/licenses/allowed.txt")
    parser.add_argument("--exceptions",
                        default=".github/licenses/exceptions.txt")
    parser.add_argument("--summary")
    args = parser.parse_args()

    allowed = set(read_list(args.allowed))
    exceptions = [line.split()[0] for line in read_list(args.exceptions)]

    try:
        packages = list(packages_from_sbom(args.sbom) if args.sbom
                        else packages_from_tsv(args.packages))
    except (OSError, ValueError, json.JSONDecodeError) as err:
        print(f"check-licenses: {err}", file=sys.stderr)
        return 2

    failures = []
    excepted = 0
    for purl, expression in packages:
        if is_excepted(purl, exceptions):
            excepted += 1
            continue
        if expression.strip() in NO_LICENCE:
            failures.append((purl, expression or "none", "no licence"))
            continue
        try:
            if not satisfiable(expression, allowed):
                failures.append((purl, expression, "not allowed"))
        except ValueError as err:
            failures.append((purl, expression, f"unreadable ({err})"))

    print(f"{len(packages)} packages, {excepted} excepted, "
          f"{len(failures)} failing")
    for purl, expression, reason in failures:
        print(f"::error::{purl}: {reason}: {expression}")

    if args.summary:
        with open(args.summary, "a", encoding="utf-8") as out:
            out.write(f"### Licence check\n\n{len(packages)} packages, "
                      f"{excepted} excepted, {len(failures)} failing.\n\n")
            if failures:
                out.write("| Package | Licence | Problem |\n|---|---|---|\n")
                for purl, expression, reason in failures:
                    cell = expression.replace("|", "\\|")
                    out.write(f"| `{purl}` | {cell} | {reason} |\n")
                out.write("\nAdd an allowed licence or an exception with "
                          "its reason under `.github/licenses/`.\n")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())

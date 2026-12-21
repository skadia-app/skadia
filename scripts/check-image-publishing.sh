#!/usr/bin/env bash
# Detect publishing changes while images are only built and tested locally.
set -euo pipefail
cd "$(dirname "$0")/.."
python3 - "$@" <<'PY'
import re
import subprocess
import sys
from pathlib import Path

signals = re.compile(r"""
    \bpackages['"]?\s*:\s*['"]?write\b
  | \bpermissions['"]?\s*:\s*['"]?write-all\b
  | (?:^|[{,])\s*['"]?push['"]?\s*:\s*(?!['"]?false['"]?\s*(?:$|[,}#]))[^\s#]
  | \b(?:docker|podman|buildah|nerdctl)\s+(?:(?:image\s+)?push|login)\b
  | \b(?:docker|podman)\s+compose\s+(?:[^;&|#\n]*?\s+)?push\b
  | \b(?:imagetools\s+create|manifest\s+push)\b
  | \bskopeo\s+(?:copy|sync)\b
  | \bcrane\s+(?:push|copy|append|mutate)\b
  | \boras\s+(?:push|copy|attach)\b
  | \bko\s+(?:build|publish|resolve|apply)\b
  | (?P<flag>--push)\b
  | \b(?:type\s*=\s*registry|push\s*=\s*true)\b
  | \buses['"]?\s*:\s*\S*(?:login|push|publish)\S*@
""", re.I | re.X)
build = re.compile(r"\b(?:build|bud|bake)\b", re.I)
folded_run = re.compile(r"""^(\s*(?:-\s+)?)['"]?run['"]?\s*:\s*>[+\d-]*\s*(?:#.*)?$""")
exception = re.compile(r"(?:#|//)\s*image-publishing-check: not-image\s+\w.*$")


def commands(source):
    """Join shell continuations and folded run blocks, keeping the first source line."""
    start, pending, indent = 0, "", None
    for number, line in enumerate(source.splitlines(), 1):
        content = line.lstrip()
        if content.startswith(("#", "//")):
            continue
        if indent is not None and content and len(line) - len(content) <= indent:
            indent = None
        if re.fullmatch(r'''\s*['"]?(?:push|packages|permissions)['"]?\s*:\s*''',pending) and re.match(r'''(?:['"]?(?:true|write|write-all)\b|\$\{\{)''',content,re.I):
            pending += " " + content
            continue
        if pending and not pending.endswith("\\") and (indent is None or not content):
            yield start, pending
            pending = ""
        if match := folded_run.match(line):
            indent = match.end(1)
            continue
        if not pending:
            start = number
        elif pending.endswith("\\"):
            pending = pending[:-1]
        else:
            pending += " "
        pending += line.rstrip()
    if pending:
        yield start, pending


def violations(source):
    for start, command in commands(source):
        matches = [
            match for match in signals.finditer(command)
            if not match["flag"] or build.search(command, 0, match.start())
        ]
        # A trailing reason can only identify a single, unambiguous signal.
        if matches and (len(matches) > 1 or not exception.search(command, matches[0].end())):
            yield start


def self_test():
    blocked = [
        "docker image push example:latest", "docker compose -f config.yml push",
        "permissions:\n  packages:\n    write",
        "with:\n  push:\n    true", "- 'uses': example/push-action@main",
        "packages: 'write'", "permissions: write-all", "push: True",
        "push: $" + "{{ inputs.push }}", "with: {push: true}", "docker buildx imagetools create",
        "podman manifest push", "docker compose push", "buildah bud --push",
        "docker buildx bake --push", "type=registry", "push=true",
        "docker build \\\n  . \\\n  --push", "docker push x # image-publishing-check: not-image ",
        "docker push x\n# scripts/legal/check-image-notices.sh",
        "scripts/legal/check-image-notices.sh\ndocker push x",
        "docker push x\n# image-publishing-check: not-image example",
        "  - run: >-\n      docker buildx build .\n      --push",
        "run: >\n  docker\n  push x",
        "run: >-\n  docker push x\n  # image-publishing-check: not-image example",
        "docker push x; podman push y # image-publishing-check: not-image example",
        "docker build --push && docker build --push # image-publishing-check: not-image example",
        "with: {push: true, outputs: type=registry} # image-publishing-check: not-image example",
    ]
    for command, verbs in [
        ("docker", "login push"), ("podman", "login push"), ("buildah", "login push"),
        ("nerdctl", "login push"), ("skopeo", "copy sync"), ("crane", "push copy append mutate"),
        ("oras", "push copy attach"), ("ko", "build publish resolve apply"),
    ]:
        blocked.extend(f"{command} {verb}" for verb in verbs.split())
    blocked.extend(f"uses: example/{name}-action@v1" for name in ["login", "build-push", "publish"])
    allowed = [
        "git push --force-with-lease", "gh repo create x --push", "on:\n  push: # event",
        "push: false", "with: {push: 'false'}", "// docker push", "# docker push",
        "docker push x # image-publishing-check: not-image command example",
        "  - run: >-\n      docker build .\n  - run: gh repo create x --push",
    ]
    for cases, expected in [(blocked, True), (allowed, False)]:
        for case in cases:
            if bool(list(violations(case))) != expected:
                sys.exit(f"unexpected publishing check result for {case!r}")


if sys.argv[1:] == ["--self-test"]:
    self_test()
else:
    files = subprocess.check_output([
        "git", "ls-files", "-z", ".github/workflows/*.y*ml", ".github/actions/**/action.y*ml", "scripts/",
    ]).decode().split("\0")
    failed = False
    for name in files:
        if not name or name == "scripts/check-image-publishing.sh":
            continue
        for line in violations(Path(name).read_text(errors="replace")):
            failed = True
            print(f"::error file={name},line={line}::Image publishing requires verified license notices.")
    sys.exit(int(failed))
PY

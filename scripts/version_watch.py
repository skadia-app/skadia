#!/usr/bin/env python3
"""Report version pins that Dependabot does not update or deliberately holds.

Current versions are read from the tracked repository files; this script holds
no second list of them. Without --update-issue it only prints the report. A pin
that can no longer be found, or a lookup that fails, makes the run exit
non-zero; it is never reported as "up to date".

The tracking issue is found by its marker and by its creator, github-actions[bot].
A run with a personal token therefore creates a separate issue next to the one
of the scheduled workflow.
"""

import argparse
import functools
import hashlib
import itertools
import json
import operator
import os
import re
import subprocess
import sys
import time
import tomllib
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from pathlib import Path
from typing import NamedTuple

ISSUE_TITLE = "Version watch: pins that need a manual update"
ISSUE_LABELS = ["dependencies", "chore", "ci"]
ISSUE_AUTHOR = "github-actions[bot]"
MARKER = "<!-- version-watch -->"
STATE_RE = re.compile(r"<!-- version-watch-state: (\{.*\}) -->")

API_DOCKERFILE = "services/api/Dockerfile"
GO_INVENTORY = "legal/dependency-inventory/go-api-modules.tsv"
VISUALIZER = "services/api/cmd/lift_detect_viz/main.go"
API_GO_MOD = "services/api/go.mod"
ML_DOCKERFILE = "services/ml/Dockerfile"
ML_REQUIREMENTS = "services/ml/requirements.txt"
COMPOSE_FILE = "docker-compose.yml"
ENV_EXAMPLE = ".env.example"
DEPENDABOT_FILE = ".github/dependabot.yml"
NVMRC = "frontend/.nvmrc"
BASEMAP_MANIFEST = "frontend/basemap-assets.manifest.json"
WORKFLOWS = r"^\.github/workflows/[^/]+\.ya?ml$"
DOCKERFILES = r"(^|/)Dockerfile[^/]*$"
GO_MODS = r"(^|/)go\.mod$"
# Share of the job's 20 minutes that lookups may use; the issue sync needs the rest.
LOOKUP_BUDGET_SECONDS = 12 * 60
REQUEST_TIMEOUT_SECONDS = 30
# A server that asks to wait longer than this for a retry is not waited for.
RETRY_AFTER_CAP_SECONDS = 60
# GitHub rejects issue bodies and comments above this many characters.
BODY_LIMIT = 65536
COMMENT_ROWS = 50
RUNNER_IMAGES_README = "https://raw.githubusercontent.com/actions/runner-images/main/README.md"

# Pin formats read from the tracked files; the tests require at least one find
# for each, so a changed format fails there instead of dropping a pin silently.
SPACE = r"(?:\s|\\\r?\n)+"  # whitespace or a line continuation
FROM_PREFIX = rf"^(?i:from){SPACE}(?:--\S+{SPACE})*"
# A reference that holds a variable is captured too, so that it can be refused.
COPY_FROM_RE = rf"^(?i:copy){SPACE}(?:--\S+{SPACE})*?--from=(\S*[:/$]\S*)"
CI_IMAGE_RE = r"^\s+image:\s*[\"']?([^\s\"'#]+)"
GO_VERSION_FILE_RE = r"^\s+go-version-file:\s*[\"']?([^\s\"'#]+)"
PYTHON_VERSION_RE = r"^\s+python-version:\s*[\"']?(\d+\.\d+)"
# The label ends after the version: ubuntu-24.04-arm is another image family, which the
# README table lookup in ga_ubuntu_runners does not cover either.
RUNNER_RE = (
    r"^\s+runs-on:\s*(?:\[\s*(?:[\"']?[\w.-]+[\"']?\s*,\s*)*?)?"
    r"[\"']?ubuntu-(\d+\.\d+)(?![\w.-])"
)
DEBIAN_RE = rf"{FROM_PREFIX}(?:docker\.io/)?(?:library/)?debian:([a-z]+)"

# Compose services whose major upgrades touch stored data, although no ignore
# rule hides them.
MANUAL_MAJOR_SERVICES = ["garage"]

# Image tags such as v2.6.0, pg18 or 2.15-alpine.
TAG_RE = re.compile(r"(pg|v)?(\d+(?:\.\d+)*)((?:-[a-z][a-z0-9]*)*)")
SAFE_VERSION_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]{0,80}$")
SAFE_SPEC_RE = re.compile(r"^[0-9A-Za-z<>=!~.,* ]{0,120}$")
MAJOR_UPDATE = "version-update:semver-major"
UPDATE_TYPES = {
    MAJOR_UPDATE: 0,
    "version-update:semver-minor": 1,
    "version-update:semver-patch": 2,
}
OPERATORS = {
    ">=": operator.ge,
    "<=": operator.le,
    "==": operator.eq,
    "!=": operator.ne,
    ">": operator.gt,
    "<": operator.lt,
}


class WatchError(Exception):
    """A pin could not be read or a lookup did not give a usable answer."""


# --- versions ----------------------------------------------------------------


def release(version):
    """Parse a final release such as 1.2.3 or v1.2; None for anything else."""
    match = re.fullmatch(r"v?(\d+(?:\.\d+)*)", version)
    return tuple(int(p) for p in match[1].split(".")) if match else None


def require_release(version, what):
    parsed = release(version)
    if parsed is None:
        raise WatchError(f"{what}: {version!r} is not a release version")
    return parsed


def newest(versions, what):
    found = [v for v in versions if release(v) is not None]
    if not found:
        raise WatchError(f"{what}: no release version found")
    return max(found, key=lambda v: (release(v), len(v)))


def satisfies(version, spec):
    """Evaluate a comma separated version specifier for a final release."""
    have = require_release(version, "version")
    for clause in filter(None, (c.strip() for c in spec.split(","))):
        match = re.fullmatch(r"(>=|<=|==|!=|>|<)\s*(\d+(?:\.\d+)*)", clause)
        if not match:
            raise WatchError(f"unsupported version clause {clause!r}")
        want = release(match[2])
        width = max(len(have), len(want))
        padded = (v + (0,) * (width - len(v)) for v in (have, want))
        if not OPERATORS[match[1]](*padded):
            return False
    return True


def safe(value, pattern=SAFE_VERSION_RE):
    """Refuse upstream strings that could inject markup into the issue."""
    if not isinstance(value, str) or not pattern.fullmatch(value):
        raise WatchError(f"unexpected characters in upstream value {value!r:.100}")
    return value


# --- repository --------------------------------------------------------------


class Repo:
    def __init__(self, root, files=None):
        self.root = Path(root)
        if files is None:
            command = ["git", "-C", str(root), "ls-files", "-z"]
            listing = subprocess.run(command, check=True, capture_output=True, text=True)
            files = filter(None, listing.stdout.split("\0"))
        self.files = sorted(files)

    def read(self, path):
        try:
            return (self.root / path).read_text(encoding="utf-8")
        except OSError as err:
            raise WatchError(f"cannot read {path}: {err}") from err

    def matching(self, pattern):
        return [f for f in self.files if re.search(pattern, f)]

    def occurrences(self, files, pattern):
        """{match of pattern: [files]} over the files whose path matches `files`."""
        found = {}
        for path in self.matching(files):
            for value in re.findall(pattern, self.read(path), re.M):
                found.setdefault(value, set()).add(path)
        return {value: sorted(paths) for value, paths in found.items()}


def find(pattern, text, what):
    match = re.search(pattern, text, re.M)
    if not match:
        raise WatchError(f"pin not found: {what}")
    return match


def split_image(ref):
    """Split an image reference into registry, repository, tag and digest."""
    ref, _, digest = ref.partition("@")
    tag = None
    if ":" in ref.rsplit("/", 1)[-1]:
        ref, tag = ref.rsplit(":", 1)
    first, _, rest = ref.partition("/")
    if rest and ("." in first or ":" in first or first == "localhost"):
        registry, name = first, rest
    else:
        registry, name = "docker.io", ref
    if registry == "docker.io" and "/" not in name:
        name = "library/" + name
    return registry, name, tag, digest or None


def compose_images(repo):
    """Map each compose service to its split image reference."""
    images, service = {}, None
    for line in repo.read(COMPOSE_FILE).splitlines():
        if header := re.match(r"  ([\w-]+):\s*$", line):
            service = header[1]
        elif image := re.match(r"    image:\s*[\"']?([^\s\"'#]+)", line):
            images[service] = split_image(image[1])
    if not images:
        raise WatchError(f"pin not found: no service images in {COMPOSE_FILE}")
    return images


LIST_ITEM_RE = re.compile(r"""\s*(?:"([^"]*)"|'([^']*)'|([^\s,"'][^,"']*?))\s*(?:,|$)""")


def inline_list(text, where):
    """Parse the inside of an inline YAML list; a quoted item may contain commas."""
    text, values, pos = text.strip(), [], 0
    while pos < len(text):
        match = LIST_ITEM_RE.match(text, pos)
        if not match:
            raise WatchError(f"{where}: cannot read the list [{text}]")
        values.append(next(g for g in match.groups() if g is not None))
        pos = match.end()
    return values


def normal_directory(directory):
    return "/" + directory.strip("/")


def parse_ignores(repo):
    """Read the ignore rules of dependabot.yml (inline lists only).

    Every update entry needs a package-ecosystem and a directory; the directory is
    normalised, so `services/ml`, `/services/ml/` and `/services/ml` are one place.
    An entry with `directories` is fine as long as it has no ignore rules, because
    the rules could not be assigned to one place.
    """
    rules, entry, updates = [], None, False
    seen_updates = False
    entry_depth = ignore_depth = None

    def finish():
        if entry is None:
            return
        if not (entry["ecosystem"] and (entry["directory"] or entry["directories"])):
            raise WatchError(
                f"{DEPENDABOT_FILE}:{entry['line']}: an update entry needs "
                "`package-ecosystem` and `directory`"
            )
        if entry["rules"] and entry["directories"]:
            raise WatchError(
                f"{DEPENDABOT_FILE}:{entry['directories']}: ignore rules together with "
                "`directories` are not supported"
            )
        for rule in entry["rules"]:
            rules.append({"ecosystem": entry["ecosystem"], "directory": entry["directory"]} | rule)

    for number, raw in enumerate(repo.read(DEPENDABOT_FILE).splitlines(), 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        where = f"{DEPENDABOT_FILE}:{number}"
        depth = len(raw) - len(raw.lstrip())
        if depth == 0 and not (updates and line.startswith("-")):
            finish()
            entry, entry_depth, ignore_depth = None, None, None
            updates = line == "updates:"
            seen_updates = seen_updates or updates
            continue
        if not updates:
            continue
        if line.startswith("-") and entry_depth in (None, depth):
            finish()
            entry = {
                "ecosystem": None,
                "directory": None,
                "directories": None,
                "rules": [],
                "line": number,
            }
            entry_depth, ignore_depth = depth, None
            line = line[1:].strip()
            if not line:
                continue
        if entry is None:
            raise WatchError(f"{where}: unsupported structure under `updates`")
        in_ignore = ignore_depth is not None and (
            depth > ignore_depth or (depth == ignore_depth and line.startswith("-"))
        )
        if in_ignore:
            name = re.fullmatch(r"-\s*dependency-name:\s*[\"']?([^\"'\s#]+)[\"']?", line)
            listed = re.fullmatch(r"(versions|update-types):\s*\[(.*)\]\s*(?:#.*)?", line)
            if name:
                entry["rules"].append({"name": name[1]})
            elif listed and entry["rules"]:
                values = inline_list(listed[2], where)
                if listed[1] == "update-types" and not set(values) <= set(UPDATE_TYPES):
                    raise WatchError(f"{where}: unsupported update type in {values}")
                entry["rules"][-1][listed[1]] = values
            else:
                raise WatchError(f"{where}: unsupported ignore rule")
            continue
        ignore_depth = None
        key = re.fullmatch(r"(package-ecosystem|directory):\s*[\"']?([^\"'\s#]+)[\"']?", line)
        if re.fullmatch(r"ignore:\s*(?:#.*)?", line):
            ignore_depth = depth
        elif re.match(r"[\"']?ignore[\"']?\s*:", line):
            # Skipping such a line would drop every rule of the entry without a word.
            raise WatchError(f"{where}: write `ignore:` as a plain block list")
        elif line.startswith("directories:"):
            entry["directories"] = number
        elif key:
            field = "ecosystem" if key[1] == "package-ecosystem" else "directory"
            if entry[field]:
                raise WatchError(f"{where}: duplicate `{key[1]}` in one update entry")
            entry[field] = key[2] if field == "ecosystem" else normal_directory(key[2])
    finish()
    if not seen_updates:
        raise WatchError(f"{DEPENDABOT_FILE}: no `updates` list")
    return rules


def ignores(repo, ecosystem, directory):
    """The ignore rules of one ecosystem entry; rules elsewhere do not apply."""
    return [
        r for r in parse_ignores(repo) if (r["ecosystem"], r["directory"]) == (ecosystem, directory)
    ]


def update_level(current, candidate):
    """0, 1 or 2 when the candidate is a major, minor or patch update of current."""
    old, new = (release(v) + (0, 0, 0) for v in (current, candidate))
    return 0 if new[0] != old[0] else 1 if new[1] != old[1] else 2


def pinned_version(spec):
    """The version Dependabot reads from a pip requirement; only `==`/`===` pins have one."""
    match = re.fullmatch(r"===?\s*([0-9][0-9.]*)", spec)
    return match[1] if match else None


def suppressed(rule, current, candidate):
    """Would the Dependabot ignore rule hide the candidate version?

    As in Dependabot, `versions` and `update-types` add up: a candidate that
    either one matches is ignored, and a rule with neither ignores everything.
    `current` is the version Dependabot knows for the dependency, None for a
    range requirement: update types are then measured against nothing and match
    no candidate.
    """
    specs, types = rule.get("versions"), rule.get("update-types")
    if not specs and not types:
        return True
    if any(satisfies(candidate, spec) for spec in specs or ()):
        return True
    if current is None:
        return False
    return update_level(current, candidate) in {UPDATE_TYPES[t] for t in types or ()}


def rule_text(rule):
    """The ranges and update types of a rule, as shown in the issue."""
    found = [
        *rule.get("versions", []),
        *(t.rpartition("-")[2] for t in rule.get("update-types", [])),
    ]
    return ", ".join(found) or "all versions"


def requirement(text, name):
    """Return (specifier, pinned or lower-bound version) of a requirement."""
    spec = find(
        rf"^{re.escape(name)}(?:\[[^\]\n]*\])?[ \t]*([<>=!~][^;#\n]*)",
        text,
        f"{name} in {ML_REQUIREMENTS}",
    )[1].strip()
    return spec, find(r"(?:==|>=|~=)\s*([0-9][0-9.]*)", spec, f"{name} lower bound")[1]


def granite_pin(text):
    match = find(
        r"^granite-tsfm\s*@\s*git\+https://github\.com/([\w.-]+/[\w.-]+?)(?:\.git)?"
        r"@([0-9a-f]{40})\s*$",
        text,
        f"granite-tsfm commit in {ML_REQUIREMENTS}",
    )
    return match[1], match[2]


def ml_python(dockerfile):
    return find(rf"{FROM_PREFIX}python:(\d+\.\d+)", dockerfile, "ML python base image")[1]


def torch_pin(dockerfile):
    """Return (torch version, wheel index URL) of the ML image."""
    version = find(
        r"^ARG TORCH_PACKAGE=[\"']?torch==([0-9.]+(?:\+[\w.]+)?)", dockerfile, "ARG TORCH_PACKAGE"
    )
    index = find(
        r"^ARG TORCH_INDEX_URL=[\"']?(https://[^\s\"']+)", dockerfile, "ARG TORCH_INDEX_URL"
    )
    return version[1], index[1]


def torch_pins(repo):
    """Return (base version, build suffix, wheel index URL, files) after cross-checking every pin."""
    version, index = torch_pin(repo.read(ML_DOCKERFILE))
    found = {ML_DOCKERFILE: version}
    patterns = {
        COMPOSE_FILE: r"^\s+TORCH_PACKAGE:\s*\$\{ML_TORCH_PACKAGE:-torch==([0-9.]+(?:\+[\w.]+)?)",
        ENV_EXAMPLE: r"^ML_TORCH_PACKAGE=torch==([0-9.]+(?:\+[\w.]+)?)",
    }
    for path, pattern in patterns.items():
        found[path] = find(pattern, repo.read(path), f"torch version in {path}")[1]
    if set(found.values()) != {version}:
        raise WatchError(f"torch pins disagree: {found}")
    spec = requirement(repo.read(ML_REQUIREMENTS), "torch")[0]
    base, suffix, build = version.partition("+")
    if not satisfies(base, spec):
        raise WatchError(f"torch {version} does not satisfy `{spec}` in {ML_REQUIREMENTS}")
    return base, suffix + build, index, list(found)


def go_version(repo, path):
    """The Go a module is built with: its toolchain line, else its go line."""
    text = repo.read(path)
    match = re.search(r"^toolchain go(\S+)", text, re.M) or find(
        r"^go (\d+(?:\.\d+)+)\s*$", text, f"go directive in {path}"
    )
    require_release(match[1], path)
    return match[1]


def go_mod_directives(text):
    """Yield (verb, arguments) per directive; lines of a block get the block's verb."""
    block = None
    for line in map(str.strip, text.splitlines()):
        if block:
            block = None if re.fullmatch(r"\)\s*(//.*)?", line) else block
            if block and line and not line.startswith("//"):
                yield block, line
        elif opening := re.fullmatch(r"(\w+)\s*\(\s*(//.*)?", line):
            block = opening[1]
        elif line and not line.startswith("//"):
            verb, _, rest = line.partition(" ")
            yield verb, rest.strip()


def go_direct_requirements(text):
    """Direct requirements of a go.mod, without those replaced by a local path.

    A module replaced by another module still counts: the replacement does not
    change which major versions of the original exist.
    """
    replaced, found = set(), {}
    for verb, rest in go_mod_directives(text.replace("\t", " ")):
        if verb == "replace":
            old, _, new = rest.partition("=>")
            if new.split()[:1] and new.split()[0].startswith((".", "/")):
                replaced.add(old.split()[0])
        elif verb == "require":
            match = re.fullmatch(r"(\S+)\s+(v\S+)\s*(//.*)?", rest)
            if match and "indirect" not in (match[3] or ""):
                found[match[1]] = match[2]
    return {module: version for module, version in found.items() if module not in replaced}


def next_major_path(module, version, step=1):
    if gopkg := re.fullmatch(r"(gopkg\.in/.+)\.v(\d+)", module):
        return f"{gopkg[1]}.v{int(gopkg[2]) + step}"
    if suffix := re.fullmatch(r"(.+)/v(\d+)", module):
        return f"{suffix[1]}/v{int(suffix[2]) + step}"
    # Version 0 and 1 share the unsuffixed path; +incompatible can be higher.
    major = max(int(version[1:].split(".")[0]), 1)
    return f"{module}/v{major + step}"


# --- upstream ----------------------------------------------------------------


def retry_after(headers):
    """Seconds from a Retry-After header; None when it is absent or not a number."""
    value = ((headers.get("Retry-After") or "") if headers else "").strip()
    return int(value) if re.fullmatch(r"[0-9]+", value) else None


class Net:
    """Access to the public indexes and GitHub; tests replace request()."""

    MANIFEST_TYPES = ", ".join(
        (
            "application/vnd.oci.image.index.v1+json",
            "application/vnd.docker.distribution.manifest.list.v2+json",
            "application/vnd.oci.image.manifest.v1+json",
            "application/vnd.docker.distribution.manifest.v2+json",
        )
    )

    def __init__(self, github_token=None):
        self.github_token = github_token
        self.tokens = {}
        # time.monotonic() value after which lookups fail at once, so a broad
        # outage cannot use up the job before the issue is written.
        self.deadline = None

    def request(self, url, headers=None, auth=None, method="GET", body=None):
        request = urllib.request.Request(url, data=body, method=method)
        request.add_header("User-Agent", "version-watch")
        for key, value in (headers or {}).items():
            request.add_header(key, value)
        if auth:
            # Never forwarded to a redirect target.
            request.add_unredirected_header("Authorization", "Bearer " + auth)
        # PATCH sets fields to given values, so repeating it is safe; POST is not.
        attempts = 3 if method in ("GET", "PATCH") else 1
        for attempt in range(1, attempts + 1):
            if self.deadline is not None and time.monotonic() > self.deadline:
                raise WatchError(f"{method} {url} skipped: the time budget for lookups is used up")
            wait = None
            try:
                with urllib.request.urlopen(request, timeout=REQUEST_TIMEOUT_SECONDS) as response:
                    return response.status, response.headers, response.read()
            except urllib.error.HTTPError as err:
                wait = retry_after(err.headers)
                # A 403 with Retry-After is a secondary rate limit, any other 403 is final.
                throttled = err.code == 429 or (err.code == 403 and wait is not None)
                if err.code < 500 and not throttled:
                    return err.code, err.headers, b""
                problem = f"HTTP {err.code}"
            except (urllib.error.URLError, TimeoutError, ConnectionError) as err:
                problem = str(err)
            if attempt < attempts:
                delay = 5 * attempt if wait is None else wait
                if delay > RETRY_AFTER_CAP_SECONDS:
                    raise WatchError(f"{method} {url} failed: {problem}, retry after {delay} s")
                if self.deadline is not None and time.monotonic() + delay > self.deadline:
                    raise WatchError(
                        f"{method} {url} failed: {problem} "
                        "(no retry: the time budget for lookups is used up)"
                    )
                time.sleep(delay)
        raise WatchError(f"{method} {url} failed: {problem}")

    def get(self, url, **options):
        status, headers, body = self.request(url, **options)
        if status != 200:
            raise WatchError(f"GET {url} failed: HTTP {status}")
        return headers, body

    @functools.cache
    def text(self, url):
        auth = self.github_token if url.startswith("https://api.github.com/") else None
        return self.get(url, auth=auth)[1].decode()

    def json(self, url):
        try:
            return json.loads(self.text(url))
        except json.JSONDecodeError as err:
            raise WatchError(f"GET {url}: not JSON") from err

    def github(self, path):
        return self.json("https://api.github.com/" + path)

    def pages(self, url):
        """Yield the items of a paginated GitHub list; the caller may stop early."""
        glue = "&" if "?" in url else "?"
        for page in itertools.count(1):
            batch = self.json(f"{url}{glue}per_page=100&page={page}")
            yield from batch
            if len(batch) < 100:
                return

    def send(self, method, url, payload):
        status, _, body = self.request(
            url,
            headers={"Accept": "application/vnd.github+json"},
            auth=self.github_token,
            method=method,
            body=json.dumps(payload).encode(),
        )
        if status not in (200, 201):
            raise WatchError(f"{method} {url} failed: HTTP {status}")
        return json.loads(body)

    def module_versions(self, base):
        """Final versions of a module on the Go module proxy; empty if there are none.

        Pre-releases and pseudo-versions do not count as a module's existence:
        `@latest` answers with them when no final version exists.
        """
        status, _, body = self.request(base + "/@v/list")
        if status == 200:
            if found := [v for v in body.decode().split() if release(v)]:
                return found
            status, _, body = self.request(base + "/@latest")
            if status == 200:
                version = json.loads(body).get("Version", "") if body else ""
                return [version] if release(version) else []
        if status in (404, 410):
            return []
        raise WatchError(f"GET {base} failed: HTTP {status}")

    def registry_token(self, registry, name, refresh=False):
        if refresh or (registry, name) not in self.tokens:
            scope = f"scope=repository:{name}:pull"
            if registry == "docker.io":
                url = f"https://auth.docker.io/token?service=registry.docker.io&{scope}"
            else:
                url = f"https://{registry}/token?{scope}"
            self.tokens[registry, name] = json.loads(self.get(url)[1]).get("token")
        return self.tokens[registry, name]

    def registry_response(self, registry, name, path, accept=None):
        host = "registry-1.docker.io" if registry == "docker.io" else registry
        url = urllib.parse.urljoin(f"https://{host}", path)
        for refresh in (False, True):
            # A cached token may have expired; a second 401 is final.
            status, headers, body = self.request(
                url,
                headers={"Accept": accept} if accept else {},
                auth=self.registry_token(registry, name, refresh),
            )
            if status != 401:
                break
        if status != 200:
            raise WatchError(f"GET {url} failed: HTTP {status}")
        return headers, body, f"https://{host}"

    def registry_get(self, registry, name, path):
        headers, body, base = self.registry_response(registry, name, path)
        return headers, json.loads(body), base

    @functools.cache
    def manifest(self, registry, name, reference):
        # Hash the original manifest bytes, including the index for multi-platform images.
        path = f"/v2/{name}/manifests/{reference}"
        _, body, _ = self.registry_response(registry, name, path, self.MANIFEST_TYPES)
        return "sha256:" + hashlib.sha256(body).hexdigest(), json.loads(body)

    @functools.cache
    def tags(self, registry, name):
        tags, path = [], f"/v2/{name}/tags/list?n=1000"
        while path:
            headers, data, base = self.registry_get(registry, name, path)
            tags += data.get("tags") or []
            link = re.search(r'<([^>]+)>;\s*rel="next"', headers.get("Link") or "")
            path = urllib.parse.urljoin(base, link[1]) if link else None
        if not tags:
            raise WatchError(f"registry lists no tags for {name}")
        return tags

    def image_labels(self, registry, name, reference):
        _, manifest = self.manifest(registry, name, reference)
        if "manifests" in manifest:
            amd64 = [
                m
                for m in manifest["manifests"]
                if m.get("platform", {}).get("architecture") == "amd64"
                and m["platform"].get("os", "linux") == "linux"
            ]
            if not amd64:
                raise WatchError(f"{name}:{reference} has no amd64 image")
            _, manifest = self.manifest(registry, name, amd64[0]["digest"])
        blob = f"/v2/{name}/blobs/{manifest['config']['digest']}"
        config = self.registry_get(registry, name, blob)[1]
        return config.get("config", {}).get("Labels") or {}


def newest_tag(net, registry, name, tag):
    """Compare an image tag with the tags of the same shape.

    Same shape means the same prefix and suffix and as many version numbers as the
    pin has, so a date tag such as v20250101 is no newer major of a v1.2.3 pin.
    Returns (current release, newest release, newest tag).
    """
    match = TAG_RE.fullmatch(tag or "")
    if not match:
        raise WatchError(f"{name}: unsupported image tag {tag!r}")
    prefix, current, suffix = match.groups(default="")
    tags = net.tags(registry, name)
    if tag not in tags:
        raise WatchError(f"{name}:{tag} is missing from the tag list")
    found = tag_family(tags, prefix, suffix, current.count(".") + 1)
    latest = newest(found, name)
    return release(current), release(latest), safe(found[latest])


def tag_family(tags, prefix, suffix, components=None):
    """{version: tag} of the tags shaped like prefix + version + suffix.

    `components` limits the version to that many dot separated numbers.
    """
    dots = "*" if components is None else f"{{{components - 1}}}"
    family = rf"{prefix}(\d+(?:\.\d+){dots}){re.escape(suffix)}"
    return {m[1]: t for t in tags if (m := re.fullmatch(family, t))}


def python_minors(net):
    """Released CPython minors, judged by the official slim images."""
    tags = net.tags("docker.io", "library/python")
    minors = {m[1] for t in tags if (m := re.fullmatch(r"(3\.\d+)-slim", t))}
    if not minors:
        raise WatchError("no python slim images listed")
    return sorted(minors, key=release)


def torch_wheels(net, index, suffix):
    """Map torch version to the CPython minors with a Linux x86_64 wheel."""
    wheels = {}
    for version, build, tag in re.findall(
        r">torch-(\d+(?:\.\d+)*)(\+[\w.]+)?-cp(\d+)-cp\3-manylinux[\w.]*x86_64\.whl<",
        net.text(index.rstrip("/") + "/torch/"),
    ):
        if suffix and suffix != build:
            continue
        wheels.setdefault(version, set()).add(f"{tag[0]}.{tag[1:]}")
    if not wheels:
        raise WatchError("torch index lists no Linux x86_64 wheels")
    return wheels


def pyproject_limits(text):
    """Return requires-python and the dependency specifiers the watch relies on."""
    project = tomllib.loads(text)["project"]
    requires_python = safe(project.get("requires-python", ""), SAFE_SPEC_RE)
    dependencies = {}
    for entry in project.get("dependencies", []):
        match = re.fullmatch(r"([\w.-]+)(?:\[[^\]]*\])?\s*([^;]*)(;.*)?", entry.strip())
        name = match and re.sub(r"[-_.]+", "-", match[1]).lower()
        if name not in ("torch", "scikit-learn", "transformers"):
            continue
        if match[3]:
            raise WatchError(f"environment marker on {name} is not supported")
        dependencies[name] = safe(match[2].strip(" ()"), SAFE_SPEC_RE)
    return requires_python, dependencies


class Granite(NamedTuple):
    name: str
    sha: str
    python: str
    dependencies: dict
    # Set when the declared limits could not be read, so no verdict is given.
    problem: str = ""


def granite_releases(repo, net):
    """Return the pinned and the latest granite-tsfm with their declared limits.

    A pin on a commit after the latest release counts as the latest. Unreadable
    limits are fatal for the pin, but only noted for a release we do not use yet.
    """
    slug, sha = granite_pin(repo.read(ML_REQUIREMENTS))
    latest_tag = safe(net.github(f"repos/{slug}/releases/latest").get("tag_name"))
    latest_sha = safe(net.github(f"repos/{slug}/commits/{latest_tag}").get("sha"))
    names = (
        t["name"]
        for t in net.pages(f"https://api.github.com/repos/{slug}/tags")
        if t["commit"]["sha"] == sha
    )

    def granite(name, ref, pin):
        text = net.text(f"https://raw.githubusercontent.com/{slug}/{ref}/pyproject.toml")
        try:
            limits = pyproject_limits(text)
            if pin and not {"torch", "scikit-learn"} <= set(limits[1]):
                raise WatchError("pyproject.toml declares no torch or scikit-learn dependency")
            return Granite(name, ref, *limits)
        except (WatchError, KeyError, tomllib.TOMLDecodeError) as err:
            if pin:
                raise WatchError(f"granite-tsfm {name}: {err}") from err
            return Granite(name, ref, "", {}, "has dependency limits that cannot be evaluated")

    pinned = granite(safe(next(names, sha[:7])), sha, True)
    if latest_sha == sha:
        return pinned, pinned
    behind = net.github(f"repos/{slug}/compare/{latest_sha}...{sha}")["status"]
    return pinned, pinned if behind in ("identical", "ahead") else granite(
        latest_tag, latest_sha, False
    )


# --- checks ------------------------------------------------------------------


@dataclass
class Item:
    key: str
    component: str
    current: str
    available: str
    where: list
    why: str
    # The tracking issue gets a comment when an item newly becomes outdated, not
    # for every upstream release (some tools release weekly). A signal asks for
    # another comment when it changes: set it where each step matters, namely
    # every Go release (security fixes), a new major of a Go module or data
    # service, a new version line of a copied or CI image, a new Node.js major or
    # a change of its LTS status, a new Python minor or a change in which minors
    # the ML image could use, and a different usable torch version. The table
    # always shows the current available version.
    signal: str = ""

    def entry(self):
        row = [self.component, self.current, self.available, self.where, self.why]
        return [self.signal, *row]


def older(found, latest, key, component, why, label="{}"):
    """One row for each version in {version: files} that is behind latest."""
    return [
        Item(
            f"{key}-{version}",
            component,
            label.format(version),
            label.format(latest),
            where,
            why,
        )
        for version, where in sorted(found.items())
        if release(version) < release(latest)
    ]


def ml_ignores(repo):
    return ignores(repo, "pip", "/" + str(Path(ML_REQUIREMENTS).parent))


def compose_ignores(repo):
    """The ignore rules of the compose entry; only a major ignore by name is supported."""
    rules = ignores(repo, "docker-compose", "/")
    for rule in rules:
        if rule.get("update-types") != [MAJOR_UPDATE] or "versions" in rule:
            raise WatchError(f"unsupported ignore rule for {rule['name']}")
    return rules


def sklearn_blocker(releases, minor, spec):
    """Prefer the highest applicable release, even if it needs a source build."""
    tag = minor.replace(".", "")
    wheel = re.compile(rf"-cp{tag}-cp{tag}-manylinux[\w.]*x86_64\.whl$")
    candidates = {}
    for version, files in releases.items():
        if not release(version) or not satisfies(version, spec):
            continue
        for file in files:
            if file.get("yanked") or not satisfies(minor, file.get("requires_python") or ""):
                continue
            if wheel.search(file["filename"]):
                candidates[version] = True
                break
            if file.get("packagetype") == "sdist":
                candidates[version] = False
    if not candidates:
        return f"no scikit-learn wheel or source release for `{spec}`"
    latest = newest(candidates, "scikit-learn")
    if not candidates[latest]:
        return f"no scikit-learn wheel for {latest} (requires a source build)"
    return None


def check_torch_pin(repo, net):
    """Track updates inside the requirements range even without an ignore rule."""
    current, suffix, index, files = torch_pins(repo)
    minor = ml_python(repo.read(ML_DOCKERFILE))
    spec = requirement(repo.read(ML_REQUIREMENTS), "torch")[0]
    pinned, _ = granite_releases(repo, net)
    compatible = [
        v
        for v, minors in torch_wheels(net, index, suffix).items()
        if minor in minors and satisfies(v, spec) and satisfies(v, pinned.dependencies["torch"])
    ]
    latest = newest(compatible, "torch")
    if release(latest) <= release(current):
        return []
    return [
        Item(
            "torch-pin",
            "torch image pin",
            current + suffix,
            latest + suffix,
            files,
            "exact image pin within the allowed requirements range",
            latest,
        )
    ]


def check_ml_python(repo, net):
    dockerfile = repo.read(ML_DOCKERFILE)
    current = ml_python(dockerfile)
    minors = python_minors(net)
    if current not in minors:
        raise WatchError(f"python {current}-slim missing from the tag list")
    newer = [m for m in minors if release(m) > release(current)]
    if not newer:
        return []
    torch_version, suffix, index, _ = torch_pins(repo)
    wheels = torch_wheels(net, index, suffix)
    sklearn_spec = requirement(repo.read(ML_REQUIREMENTS), "scikit-learn")[0]
    releases = net.json("https://pypi.org/pypi/scikit-learn/json")["releases"]
    pinned, latest = granite_releases(repo, net)

    def usable_torch(minor, granite):
        """Return (torch version, None) or (None, every blocking reason)."""
        if granite.problem:
            return None, granite.problem
        spec = granite.dependencies.get("torch", "")
        reasons = []
        try:
            if not satisfies(minor, granite.python):
                reasons.append(f"requires Python `{granite.python}`")
            with_wheel = [v for v, pythons in wheels.items() if minor in pythons]
            allowed = [v for v in with_wheel if satisfies(v, spec)]
        except WatchError:
            if granite is pinned:
                raise
            return None, "has dependency limits that cannot be evaluated"
        if not with_wheel:
            reasons.append("has no torch wheel for it")
        elif not allowed:
            start = min(with_wheel, key=release)
            reasons.append(f"allows torch `{spec}` while wheels for it start at {start}")
        if reasons:
            return None, " and ".join(reasons)
        return newest(allowed, "torch"), None

    # The image installs the exact torch pin first. The lightweight CI job
    # skips torch and granite-tsfm but still installs scikit-learn.
    sklearn_limit = pinned.dependencies["scikit-learn"]
    lines, ready = [], []
    for minor in newer:
        torch, reason = usable_torch(minor, pinned)
        blockers = []
        if reason:
            blockers.append(f"pinned granite-tsfm {pinned.name} {reason}")
        if minor not in wheels.get(torch_version, ()):
            blockers.append(f"pinned torch {torch_version}{suffix} has no wheel")
        elif not satisfies(torch_version, pinned.dependencies["torch"]):
            blockers.append(f"pinned torch {torch_version} is outside the granite-tsfm limits")
        ci = sklearn_blocker(releases, minor, sklearn_spec)
        image = sklearn_blocker(releases, minor, f"{sklearn_spec},{sklearn_limit}")
        if ci and ci == image:
            blockers.append(f"CI and image: {ci}")
        else:
            if ci:
                blockers.append(f"CI: {ci}")
            if image:
                blockers.append(f"image: {image}")
        if not blockers:
            ready.append(minor)
            lines.append(f"{minor} passes the pin checks with torch {torch_version}")
            continue
        line = f"{minor} held: " + "; ".join(blockers)
        if torch and torch != torch_version and minor not in wheels.get(torch_version, ()):
            line += f"; granite-tsfm allows torch {torch} after a pin change"
        if reason and latest is not pinned:
            torch, reason = usable_torch(minor, latest)
            line += (
                f"; granite-tsfm {latest.name} would allow it with torch {torch}"
                if torch
                else f"; latest granite-tsfm {latest.name} {reason}"
            )
        lines.append(line)
    if any(r["name"] == "torch" for r in ml_ignores(repo)):
        lines.append("The torch ignore rule hides newer torch releases from Dependabot")
    lines.append("The image build of the update PR is the final check for other dependencies")
    return [
        Item(
            "ml-python",
            "Python (ML image)",
            current,
            newer[-1] if newer[-1] in ready else f"{newer[-1]} (held)",
            [ML_DOCKERFILE, ML_REQUIREMENTS],
            "<br>".join(lines),
            signal=f"{newer[-1]} ready={','.join(ready)}",
        )
    ]


def check_python_ignores(repo, net):
    requirements = repo.read(ML_REQUIREMENTS)
    dockerfile = repo.read(ML_DOCKERFILE)
    items = []
    for rule in ml_ignores(repo):
        name = rule["name"]
        spec, current = requirement(requirements, name)
        known = pinned_version(spec)
        where = [f"{ML_REQUIREMENTS} (`{spec}`)"]
        if name == "torch":
            current, suffix, index, files = torch_pins(repo)
            python = ml_python(dockerfile)
            versions = [
                v for v, pythons in torch_wheels(net, index, suffix).items() if python in pythons
            ]
            where += files
        else:
            releases = net.json(f"https://pypi.org/pypi/{name}/json")["releases"]
            versions = [
                v for v, files in releases.items() if any(not f.get("yanked") for f in files)
            ]
        latest = newest(versions, name)
        if release(latest) < release(current):
            raise WatchError(f"{name}: index answer {latest} is older than {current}")
        hidden = [
            v
            for v in versions
            if release(v) and release(v) > release(current) and suppressed(rule, known, v)
        ]
        ineffective = bool(rule.get("update-types")) and known is None
        if not hidden and not ineffective:
            continue
        why = f"Dependabot ignore rule `{rule_text(rule)}`"
        if ineffective:
            why += (
                f"<br>its update types have no effect: `{spec}` is a range, and Dependabot "
                "reads a version only from an `==` pin (use `versions`)"
            )
        if not hidden:
            available = latest if release(latest) > release(current) else "—"
            items.append(Item(f"pip-{name}", name, current, available, where, why))
            continue
        available = newest(hidden, name)
        pinned, upstream = granite_releases(repo, net)
        signal = ""
        if allowed_spec := pinned.dependencies.get(name):
            best = newest([v for v in versions if release(v) and satisfies(v, allowed_spec)], name)
            why += f"<br>pinned granite-tsfm {pinned.name} allows `{allowed_spec}`"
            if best in hidden:
                why += f": {best} fits these upstream limits (requires local changes)"
                signal = f"usable={best}"
            if upstream is not pinned:
                spec = upstream.dependencies.get(name, "unrestricted")
                why += f"<br>granite-tsfm {upstream.name} " + (
                    upstream.problem or f"allows `{spec}`"
                )
        items.append(Item(f"pip-{name}", name, current, available, where, why, signal))
    return items


def check_granite(repo, net):
    pinned, latest = granite_releases(repo, net)
    if latest is pinned:
        return []
    limits = latest.problem or (
        f"declares Python `{latest.python}`, "
        f"torch `{latest.dependencies.get('torch', 'unrestricted')}`, "
        f"scikit-learn `{latest.dependencies.get('scikit-learn', 'unrestricted')}`"
    )
    return [
        Item(
            "granite-tsfm",
            "granite-tsfm",
            f"{pinned.name} ({pinned.sha[:7]})",
            f"{latest.name} ({latest.sha[:7]})",
            [ML_REQUIREMENTS],
            f"git commit pin, Dependabot does not update it<br>{latest.name} {limits}",
        )
    ]


def check_ignore_rules(repo, net):
    """Each ignore rule that no other check evaluates, as a row without lookup.

    Rules for the ML requirements and the compose file are evaluated against the
    upstream versions by their own checks, which list them only when they hide a
    newer version; a rule there that those checks cannot handle is a failure. A
    rule anywhere else holds an update back silently, so it is listed.
    """
    ml = ("pip", normal_directory(str(Path(ML_REQUIREMENTS).parent)))
    compose = ("docker-compose", "/")
    compose_ignores(repo)
    listed = {}
    for rule in parse_ignores(repo):
        scope = (rule["ecosystem"], rule["directory"])
        if scope not in (ml, compose):
            listed.setdefault((*scope, rule["name"]), []).append(rule_text(rule))
    return [
        Item(
            f"ignore-{ecosystem}-{directory}-{name}",
            name,
            "—",
            "not checked",
            [f"{DEPENDABOT_FILE} ({ecosystem} {directory})"],
            f"held by a Dependabot ignore rule `{'; '.join(texts)}`; "
            "not checked by the version watch",
        )
        for (ecosystem, directory, name), texts in listed.items()
    ]


def check_compose_majors(repo, net):
    ignored = {r["name"] for r in compose_ignores(repo)}
    images = compose_images(repo)
    wanted = {}
    for service, (registry, name, tag, _) in images.items():
        short = name.removeprefix("library/")
        if short in ignored or service in MANUAL_MAJOR_SERVICES:
            wanted[short] = (service, registry, name, tag)
    missing = (ignored - set(wanted)) | (set(MANUAL_MAJOR_SERVICES) - set(images))
    if missing:
        raise WatchError(f"pin not found in {COMPOSE_FILE}: {sorted(missing)}")
    items = []
    for short, (service, registry, name, tag) in sorted(wanted.items()):
        current, latest, latest_tag = newest_tag(net, registry, name, tag)
        if latest[0] <= current[0]:
            continue
        reason = "major ignored by Dependabot" if short in ignored else "major upgrade"
        items.append(
            Item(
                f"major-{short}",
                f"{service} major",
                safe(tag),
                latest_tag,
                [COMPOSE_FILE],
                f"{reason}; stored data has to be migrated or checked by hand",
                signal=str(latest[0]),
            )
        )
    return items


def check_copied_images(repo, net):
    """COPY --from images, which Dependabot does not read."""
    compose = set(compose_images(repo).values())
    found = repo.occurrences(DOCKERFILES, COPY_FROM_RE)
    for ref, where in sorted(found.items()):
        if "$" in ref:
            raise WatchError(
                f"COPY --from={ref} in {', '.join(where)} holds a variable, "
                "so the image cannot be looked up"
            )
    items = []
    for ref, where in sorted(found.items()):
        registry, name, tag, digest = split_image(ref)
        current, latest, latest_tag = newest_tag(net, registry, name, tag)
        notes = []
        if latest > current:
            notes.append("newer COPY --from tag")
        current_text, available = tag, latest_tag
        if digest:
            upstream, _ = net.manifest(registry, name, tag)
            if upstream != digest:
                notes.append(f"the registry digest for {tag} changed to `{upstream}`")
                current_text = f"{tag}@{digest[:19]}"
                if latest == current:
                    available = f"{tag}@{upstream[:19]}"
        for host, image, other_tag, other_digest in sorted(compose, key=str):
            if (host, image) != (registry, name):
                continue
            if other_tag != tag:
                notes.append(f"{COMPOSE_FILE} uses {other_tag}")
            elif digest and other_digest and digest != other_digest:
                notes.append(f"{COMPOSE_FILE} pins a different digest `{other_digest}`")
                if current_text == available:
                    current_text, available = f"{tag}@{digest[:19]}", "check compose pin"
        if notes:
            line = ".".join(map(str, latest[:2]))
            key = f"copy-{registry}/{name}:{tag}@{digest or ''}"
            items.append(Item(key, name, current_text, available, where, "; ".join(notes), line))
    return items


def check_workflow_images(repo, net):
    """Service container images in workflows, which no updater reads."""
    compose = {(registry, name): tag for registry, name, tag, _ in compose_images(repo).values()}
    found = repo.occurrences(WORKFLOWS, CI_IMAGE_RE)
    labels = {
        "PostgreSQL": "com.timescaledb.image.postgresql.version",
        "TimescaleDB": "com.timescaledb.image.timescaledb.version",
    }
    items = []
    for ref, where in sorted(found.items()):
        registry, name, tag, digest = split_image(ref)
        reference_tag = compose.get((registry, name))
        if tag or not digest or not reference_tag:
            raise WatchError(f"unsupported CI image {ref}: expected a digest of a compose image")

        def versions(reference):
            found = net.image_labels(registry, name, reference)
            if any(label not in found for label in labels.values()):
                raise WatchError(f"{name} carries no version labels")
            return {title: safe(found[label]) for title, label in labels.items()}

        upstream, _ = net.manifest(registry, name, reference_tag)
        if digest == upstream:
            continue
        pinned, current = versions(digest), versions(reference_tag)
        items.append(
            Item(
                f"ci-{name}-{digest.removeprefix('sha256:')[:12]}",
                f"CI image {name}",
                ", ".join(f"{title} {value}" for title, value in pinned.items())
                + f"<br>`{digest[:19]}`",
                ", ".join(f"{title} {value}" for title, value in current.items())
                + f"<br>`{upstream[:19]}`",
                where,
                f"pinned by digest without a tag, compared with `{reference_tag}` "
                f"from the compose file (digest `{upstream}`)",
                # A new version line only, to keep comments rare.
                signal=".".join(current["TimescaleDB"].split(".")[:2]),
            )
        )
    return items


def check_tag_variants(repo, net):
    """A -legacycpu pin is silent when a release ships without that variant.

    Only tags of the pinned tag's shape count, so unrelated numeric tags (a date,
    a build number) do not look like a newer release.
    """
    items = []
    for service, (registry, name, tag, _) in compose_images(repo).items():
        if not tag or not tag.endswith("-legacycpu"):
            continue
        match = TAG_RE.fullmatch(tag)
        if not match:
            raise WatchError(f"{name}: unsupported image tag {tag!r}")
        prefix, current, suffix = match.groups(default="")
        shape = current.count(".") + 1
        tags = net.tags(registry, name)
        plain = tag_family(tags, prefix, suffix.removesuffix("-legacycpu"), shape)
        variant = tag_family(tags, prefix, suffix, shape)
        if release(newest(plain, name)) > release(newest(variant, name)):
            items.append(
                Item(
                    f"variant-{service}",
                    f"{service} release without -legacycpu",
                    tag,
                    safe(plain[newest(plain, name)]),
                    [COMPOSE_FILE],
                    "no -legacycpu image for this release, so no update is proposed",
                )
            )
    return items


def check_debian(repo, net):
    found = repo.occurrences(DOCKERFILES, DEBIAN_RE)
    if not found:
        return []
    listing = net.text("https://deb.debian.org/debian/dists/stable/Release")
    stable = safe(find(r"^Codename: (\S+)", listing, "Debian stable codename")[1])
    why = "release codename tag, Dependabot only updates its digest"
    return [
        Item(f"debian-{name}", "Debian base image", name, stable, where, why)
        for name, where in sorted(found.items())
        if name != stable
    ]


def workflow_tool_pins(repo):
    """{(GitHub repository, version): [files]} of tools that workflows install."""
    pins = {}
    for path in repo.matching(WORKFLOWS):
        text = repo.read(path)
        for prefix, version in re.findall(
            r"^\s+([A-Z][A-Z0-9_]*)_VERSION:\s*[\"']?([^\s\"']+)", text, re.M
        ):
            url = find(
                rf"github\.com/([\w.-]+/[\w.-]+)/releases/download/\$\{{{prefix}_VERSION\}}",
                text,
                f"download URL of {prefix}_VERSION in {path}",
            )
            pins.setdefault((url[1], version), set()).add(path)
        # This action downloads the tool version that is passed as an input.
        if "uses: raven-actions/actionlint@" in text:
            version = find(
                r"uses: raven-actions/actionlint@.*\n\s+with:\n(?:\s+#.*\n)*"
                r"\s+version:\s*[\"']?([^\s\"']+)",
                text,
                f"version input of the actionlint action in {path}",
            )[1]
            pins.setdefault(("rhysd/actionlint", version), set()).add(path)
    return {pin: sorted(paths) for pin, paths in pins.items()}


def check_workflow_tools(repo, net):
    items = []
    for (slug, version), where in sorted(workflow_tool_pins(repo).items()):
        latest = safe(net.github(f"repos/{slug}/releases/latest").get("tag_name"))
        if require_release(latest, slug) > require_release(version, slug):
            why = "tool version inside a workflow, not an action reference"
            component = slug.split("/")[1]
            items.append(Item(f"tool-{slug}-{version}", component, version, latest, where, why))
    return items


def check_workflow_python(repo, net):
    found = repo.occurrences(WORKFLOWS, PYTHON_VERSION_RE)
    if not found:
        return []
    return older(
        found,
        python_minors(net)[-1],
        "ci-python",
        "Python (CI tooling)",
        "literal `python-version`, not updated by Dependabot",
    )


def ga_ubuntu_runners(readme):
    """Ubuntu runner versions that count as generally available.

    The reference is the row of the README table that `ubuntu-latest` points to;
    without such a row, every Ubuntu label of a row that no column marks as beta
    or preview.
    """
    rows = [
        [cell.strip() for cell in line.strip().strip("|").split("|")]
        for line in readme.splitlines()
        if line.startswith("|")
    ]
    header = next((r for r in rows if "YAML Label" in r), None)
    if header is None:
        raise WatchError("runner image table has no YAML Label column")
    rows = [r for r in rows if len(r) == len(header) and r is not header]
    cells = [(r, r[header.index("YAML Label")]) for r in rows]

    def labels(selected):
        return [v for _, cell in selected for v in re.findall(r"`ubuntu-(\d+\.\d+)`", cell)]

    versions = labels((r, c) for r, c in cells if "`ubuntu-latest`" in c) or labels(
        (r, c) for r, c in cells if not re.search(r"beta|preview", " ".join(r), re.I)
    )
    if not versions:
        raise WatchError("runner image table lists no GA Ubuntu image")
    return versions


def check_runner(repo, net):
    found = repo.occurrences(WORKFLOWS, RUNNER_RE)
    if not found:
        return []
    latest = newest(ga_ubuntu_runners(net.text(RUNNER_IMAGES_README)), "runner images")
    why = "runner label, not updated by Dependabot"
    return older(found, latest, "runner", "CI runner image", why, label="ubuntu-{}")


def check_node(repo, net):
    text = repo.read(NVMRC).strip()
    current = require_release(text, NVMRC)[0]
    index = net.json("https://nodejs.org/dist/index.json")
    finals = [e for e in index if release(e["version"])]
    latest = safe(newest([e["version"] for e in finals], "Node.js releases"))
    major = release(latest)[0]
    if major < current:
        raise WatchError("Node.js index is older than the pinned major")
    if major == current:
        return []
    lts = any(e["lts"] for e in finals if release(e["version"])[0] == major)
    why = "not read by Dependabot; keep it equal to the node base images"
    if not lts:
        why += f"<br>{major} is not yet an LTS line"
    return [Item("nvmrc", "Node.js (.nvmrc)", text, str(major), [NVMRC], why, f"{major} lts={lts}")]


def check_go_toolchain(repo, net):
    """The Go that CI builds with.

    Workflows select it with go-version-file, so only those modules count: the
    go line of any other module is a minimum for source builds, not a pin.
    """
    releases = net.json("https://go.dev/dl/?mode=json")
    stable = [r["version"].removeprefix("go") for r in releases if r.get("stable")]
    latest = safe(newest(stable, "Go releases"))
    found = {}
    for path in repo.occurrences(WORKFLOWS, GO_VERSION_FILE_RE):
        found.setdefault(go_version(repo, path), []).append(path)
    if not found:
        raise WatchError("pin not found: no go-version-file in the workflows")
    why = "Dependabot does not change the go or toolchain line"
    items = []
    for version, paths in sorted(found.items()):
        # A patch of the current line is the security update; a newer line comes later.
        line = [v for v in stable if release(v)[:2] == release(version)[:2]]
        available = latest
        note = ""
        if line and release(newest(line, "Go releases")) > release(version):
            available = safe(newest(line, "Go releases"))
            if available != latest:
                note = f"<br>{latest} is the newest release, a newer minor line"
        if release(version) < release(available):
            items += [
                Item(
                    f"go-{path}",
                    "Go build version",
                    version,
                    available,
                    [path],
                    why + note,
                    available,
                )
                for path in sorted(paths)
            ]
    return items


def check_go_builder(repo, net):
    """The API builder image must be the Go release that CI builds with.

    The image is pinned by digest, so the files show its version only as far as
    the tag names it: with a tag like 1.27-alpine the patch release is unknown.
    """
    version = go_version(repo, API_GO_MOD)
    tag = find(
        rf"{FROM_PREFIX}golang:(\d+(?:\.\d+)*)", repo.read(API_DOCKERFILE), "Go builder image"
    )[1]
    named = release(tag)
    if release(version)[: len(named)] == named:
        return []
    why = f"builder image and {API_GO_MOD} name different Go releases"
    return [Item("go-builder", "Go builder image", tag, version, [API_DOCKERFILE], why)]


def go_proxy(module):
    escaped = re.sub(r"[A-Z]", lambda m: "!" + m[0].lower(), module)
    return f"https://proxy.golang.org/{escaped}"


def latest_go_major(net, module, version):
    step, latest = 1, None
    while versions := net.module_versions(go_proxy(next_major_path(module, version, step))):
        step, latest = step + 1, safe(newest(versions, module))
    return latest


def copied_go_pins(repo):
    pins = re.findall(r"^(\S+)\t(\S+)\tcopied \(([^)]+)\)\t", repo.read(GO_INVENTORY), re.M)
    if not pins:
        raise WatchError(f"no copied Go sources in {GO_INVENTORY}")
    for module, version, directory in pins:
        require_release(version, module)
        copies = repo.occurrences(
            rf"^{re.escape(directory)}/[^/]+\.go$", rf"^// Copied from {re.escape(module)} (\S+)"
        )
        if set(copies) != {version}:
            raise WatchError(f"{directory}: source versions disagree with {GO_INVENTORY}")
    return pins


def check_copied_go(repo, net):
    items = []
    for module, version, directory in copied_go_pins(repo):
        versions = net.module_versions(go_proxy(module))
        latest = latest_go_major(net, module, version) or safe(newest(versions, module))
        if release(latest) > release(version):
            items.append(
                Item(
                    f"copied-{directory}",
                    module,
                    version,
                    latest,
                    [directory, GO_INVENTORY],
                    "source copied outside go.mod, review local changes and update the inventory",
                    latest.split(".")[0],
                )
            )
    return items


def visualizer_version(repo):
    pins = re.findall(
        r"https://unpkg\.com/leaflet@([\d.]+)/dist/leaflet\.(css|js)", repo.read(VISUALIZER)
    )
    if sorted(ext for _, ext in pins) != ["css", "js"] or pins[0][0] != pins[1][0]:
        raise WatchError(f"{VISUALIZER}: expected matching Leaflet script and stylesheet pins")
    require_release(pins[0][0], VISUALIZER)
    return pins[0][0]


def check_visualizer(repo, net):
    current = visualizer_version(repo)
    latest = safe(net.json("https://registry.npmjs.org/leaflet/latest")["version"])
    require_release(latest, "leaflet")
    return older(
        {current: [VISUALIZER]},
        latest,
        "leaflet",
        "Leaflet",
        "embedded URLs, update both integrity hashes",
    )


def check_go_majors(repo, net):
    modules = {}
    for path in repo.matching(GO_MODS):
        for module, version in go_direct_requirements(repo.read(path)).items():
            modules.setdefault((module, version), []).append(path)
    if not modules:
        raise WatchError("pin not found: no Go requirements")

    # One row per module and next major path: Dependabot bumping a requirement
    # keeps the row, and one module required at several versions shares it.
    rows = {}
    for (module, version), where in sorted(modules.items()):
        rows.setdefault(next_major_path(module, version), []).append((module, version, where))
    items = []
    for base, found in rows.items():
        module, version, _ = found[0]
        latest = latest_go_major(net, module, version)
        if latest is None:
            continue
        several = len({v for _, v, _ in found}) > 1
        where = [f"{path} ({v})" if several else path for _, v, paths in found for path in paths]
        current = ", ".join(sorted({v for _, v, _ in found}))
        why = "new major has a new module path, which Dependabot does not propose"
        signal = latest.split(".")[0]
        items.append(Item(f"gomod-{base}", module, current, latest, where, why, signal))
    return items


def check_basemap_assets(repo, net):
    manifest = json.loads(repo.read(BASEMAP_MANIFEST))
    slug, pinned = manifest["upstreamRepo"], manifest["commit"]
    current = manifest["spriteVersion"]
    entries = net.github(f"repos/{slug}/contents/sprites")
    versions = [
        e["name"] for e in entries if e["type"] == "dir" and re.fullmatch(r"v[0-9]+", e["name"])
    ]
    latest = newest(versions, "sprite directories")
    removed = current not in versions
    newer = []
    for path in ["fonts"] if removed else ["fonts", f"sprites/{current}"]:
        commits = net.github(f"repos/{slug}/commits?path={path}&per_page=1")
        if not commits:
            raise WatchError(f"{slug} has no commits for {path}")
        sha = safe(commits[0]["sha"])
        status = net.github(f"repos/{slug}/compare/{sha}...{pinned}")["status"]
        if status not in ("identical", "ahead"):
            newer.append(f"{sha[:7]} ({path})")
    items = []
    if newer:
        items.append(
            Item(
                "basemap-assets",
                "basemap fonts and sprites",
                pinned[:7],
                ", ".join(newer),
                [BASEMAP_MANIFEST, "frontend/scripts/fetch-basemap-assets.mjs"],
                "commit pin with file hashes, regenerate the manifest to update",
            )
        )
    if removed or latest != current:
        note = "pinned directory removed, " if removed else ""
        items.append(
            Item(
                "sprite-generation",
                "basemap sprite directory",
                current,
                latest,
                [BASEMAP_MANIFEST],
                note + "check tile schema and style compatibility before updating",
                latest,
            )
        )
    return items


CHECKS = [
    ("ML Python version", check_ml_python),
    ("torch image pin", check_torch_pin),
    ("ignored Python packages", check_python_ignores),
    ("granite-tsfm", check_granite),
    ("Dependabot ignore rules", check_ignore_rules),
    ("data service majors", check_compose_majors),
    ("COPY --from images", check_copied_images),
    ("CI images", check_workflow_images),
    ("image variants", check_tag_variants),
    ("Debian release", check_debian),
    ("workflow tools", check_workflow_tools),
    ("CI Python version", check_workflow_python),
    ("CI runner", check_runner),
    ("Node.js", check_node),
    ("Go build version", check_go_toolchain),
    ("Go builder image", check_go_builder),
    ("Go module majors", check_go_majors),
    ("copied Go sources", check_copied_go),
    ("visualizer assets", check_visualizer),
    ("basemap assets", check_basemap_assets),
]


# --- report and tracking issue -----------------------------------------------


def run_checks(repo, net, checks=CHECKS):
    """Return (items by check, failures by check)."""
    results, failures = {}, {}
    for name, check in checks:
        try:
            items = check(repo, net)
            keys = [i.key for i in items]
            if duplicate := next((k for k in keys if keys.count(k) > 1), None):
                raise WatchError(f"two rows share the key {duplicate!r}")
            results[name] = items
        # Any failure, including an unexpected answer shape, has to be visible.
        except Exception as err:
            failures[name] = f"{type(err).__name__}: {err}"
    return results, failures


def merged_state(results, failures, previous):
    """{check: {key: item entry}} in the order of CHECKS.

    A failed check keeps its rows of the last successful run of that check.
    """
    state = {name: {item.key: item.entry() for item in items} for name, items in results.items()}
    state |= {name: previous.get(name, {}) for name in failures}
    order = [name for name, _ in CHECKS]
    names = sorted(state, key=lambda n: order.index(n) if n in order else len(order))
    return {name: state[name] for name in names if state[name]}


def render(state, failures, limit=BODY_LIMIT):
    """The issue body; rows that would exceed the size limit are left out.

    The stored state is never cut, so the next run still knows every row.
    """
    dump = json.dumps(state, sort_keys=True).replace("<", "\\u003c").replace(">", "\\u003e")
    introduction = (
        "This report tracks manual updates and compatibility checks. It does not open pull requests. Written by "
        "`scripts/version_watch.py`; manual edits are overwritten."
    )
    lines = [
        MARKER,
        f"<!-- version-watch-state: {dump} -->",
        introduction,
        "",
    ]
    if failures:
        failed = ", ".join(sorted(failures))
        lines += [f"> **Incomplete:** these checks failed, see the workflow log: {failed}", ""]
    rows = []
    for name, entries in state.items():
        for _, component, current, available, where, why in entries.values():
            if name in failures:
                why += "<br>_from the last successful run of this check_"
            row = (component, current, available, "<br>".join(where), why)
            rows.append("| " + " | ".join(v.replace("|", "\\|") for v in row) + " |")
    if rows:
        lines += [
            "| Component | Current | Available | Pinned in | Why it is not updated |",
            "|---|---|---|---|---|",
        ]
    elif not failures:
        lines.append("Nothing is outdated.")
    used = sum(len(line) + 1 for line in lines)
    if used + sum(len(row) + 1 for row in rows) <= limit:
        lines += rows
    else:
        room = limit - used - 120  # for the note below
        shown = 0
        while shown < len(rows) and len(rows[shown]) + 1 <= room:
            room -= len(rows[shown]) + 1
            shown += 1
        lines += [*rows[:shown], "", f"{len(rows) - shown} more rows do not fit into an issue."]
    body = "\n".join(lines) + "\n"
    if len(body) > limit:
        raise WatchError(f"the stored state alone exceeds {limit} characters")
    return body


def tracking_issue(net, url):
    query = f"{url}?state=all&creator={urllib.parse.quote(ISSUE_AUTHOR)}"
    for issue in net.pages(query):
        if "pull_request" not in issue and MARKER in (issue.get("body") or ""):
            return issue
    return None


def previous_state(issue):
    match = STATE_RE.search((issue or {}).get("body") or "")
    try:
        state = json.loads(match[1]) if match else {}
    except json.JSONDecodeError:
        return {}
    well_formed = isinstance(state, dict) and all(
        isinstance(entries, dict)
        and all(isinstance(e, list) and len(e) == 6 for e in entries.values())
        for entries in state.values()
    )
    return state if well_formed else {}


def sync(net, repository, results, failures):
    """Bring the single tracking issue up to date and return what was done."""
    url = f"https://api.github.com/repos/{repository}/issues"
    issue = tracking_issue(net, url)
    previous = previous_state(issue)
    state = merged_state(results, failures, previous)
    body = render(state, failures)

    if issue is None:
        if not state:
            return (
                "nothing outdated" if not failures else "nothing known yet, the run is incomplete"
            )
        new = {"title": ISSUE_TITLE, "body": body, "labels": ISSUE_LABELS}
        return f"created issue #{net.send('POST', url, new)['number']}"

    number = issue["number"]
    fresh = [
        item
        for name, items in results.items()
        for item in items
        if previous.get(name, {}).get(item.key, [None])[0] != item.signal
    ]
    fields = {}
    if body != (issue.get("body") or "").replace("\r\n", "\n"):
        fields["body"] = body
    if not state and not failures:
        # An incomplete run never closes the issue.
        if issue["state"] == "open":
            fields |= {"body": body, "state": "closed", "state_reason": "completed"}
    elif fresh and issue["state"] == "closed":
        fields["state"] = "open"
    # The state is stored before the comment, so a write that keeps failing cannot
    # repeat the comment every week. Editing a body notifies nobody. The price: when
    # the comment fails after the state was stored, the next run sees these items as
    # known and never announces them; the error therefore names them.
    if fields:
        net.send("PATCH", f"{url}/{number}", fields)
    if fresh:
        rows = [f"- {i.component}: {i.current} → {i.available}" for i in fresh]
        if len(rows) > COMMENT_ROWS:
            rows = [*rows[:COMMENT_ROWS], f"- and {len(rows) - COMMENT_ROWS} more, see the table"]
        comment = "New since the last run:\n\n" + "\n".join(rows)
        try:
            net.send("POST", f"{url}/{number}/comments", {"body": comment})
        except WatchError as err:
            keys = ", ".join(i.key for i in fresh)
            raise WatchError(f"{err}; not announced by a comment: {keys}") from err
    return f"issue #{number}: {', '.join(fields) or 'unchanged'} ({len(fresh)} new)"


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--update-issue",
        action="store_true",
        help=(
            "create or update the tracking issue (needs GITHUB_TOKEN and GITHUB_REPOSITORY); "
            f"the issue is found by its marker and its creator {ISSUE_AUTHOR}, so another "
            "token creates a separate issue"
        ),
    )
    args = parser.parse_args(argv)

    token = os.environ.get("GITHUB_TOKEN")
    repository = os.environ.get("GITHUB_REPOSITORY")
    if args.update_issue and not (token and repository):
        parser.error("--update-issue needs GITHUB_TOKEN and GITHUB_REPOSITORY")

    net = Net(token)
    net.deadline = time.monotonic() + LOOKUP_BUDGET_SECONDS
    results, failures = run_checks(Repo(Path(__file__).resolve().parent.parent), net)
    net.deadline = None
    for name, problem in failures.items():
        print(f"::error::version watch check '{name}' failed: {problem}", file=sys.stderr)

    if args.update_issue:
        try:
            print(sync(net, repository, results, failures))
        except Exception as err:
            problem = f"{type(err).__name__}: {err}"
            print(
                f"::error::version watch could not update the tracking issue: {problem}",
                file=sys.stderr,
            )
            return 1
    else:
        print(render(merged_state(results, failures, {}), failures), end="")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())

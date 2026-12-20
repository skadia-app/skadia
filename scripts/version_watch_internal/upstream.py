"""Public index lookups, bounded HTTP retries and upstream release metadata."""

import functools
import hashlib
import itertools
import json
import re
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import NamedTuple

import tomllib

from .policy import (
    ML_REQUIREMENTS,
    REQUEST_TIMEOUT_SECONDS,
    RETRY_AFTER_CAP_SECONDS,
    TAG_RE,
    WatchError,
    newest,
    release,
    safe,
)
from .repository import (
    granite_pin,
    pyproject_limits,
)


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

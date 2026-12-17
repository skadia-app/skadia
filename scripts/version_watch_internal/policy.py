"""Version comparison rules, watched pin formats and report rows."""

import operator
import re
from dataclasses import dataclass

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

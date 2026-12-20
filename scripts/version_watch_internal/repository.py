"""Read and validate the repository pins and ignore rules without network access."""

import re
import subprocess
from pathlib import Path

import tomllib

from .policy import (
    COMPOSE_FILE,
    DEPENDABOT_FILE,
    ENV_EXAMPLE,
    FROM_PREFIX,
    MAJOR_UPDATE,
    ML_DOCKERFILE,
    ML_REQUIREMENTS,
    SAFE_SPEC_RE,
    UPDATE_TYPES,
    WatchError,
    require_release,
    safe,
    satisfies,
)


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


def ml_ignores(repo):
    return ignores(repo, "pip", "/" + str(Path(ML_REQUIREMENTS).parent))


def compose_ignores(repo):
    """The ignore rules of the compose entry; only a major ignore by name is supported."""
    rules = ignores(repo, "docker-compose", "/")
    for rule in rules:
        if rule.get("update-types") != [MAJOR_UPDATE] or "versions" in rule:
            raise WatchError(f"unsupported ignore rule for {rule['name']}")
    return rules

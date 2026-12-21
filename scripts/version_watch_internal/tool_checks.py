"""Checks for toolchains, workflow tools and bundled assets."""

import json
import re

from legal.copied_sources import COPIED_SOURCES, parse_copied_sources

from .policy import (
    API_DOCKERFILE,
    API_GO_MOD,
    BASEMAP_MANIFEST,
    FROM_PREFIX,
    GO_MODS,
    GO_VERSION_FILE_RE,
    NVMRC,
    PYTHON_VERSION_RE,
    RUNNER_IMAGES_README,
    RUNNER_RE,
    VISUALIZER,
    WORKFLOWS,
    Item,
    WatchError,
    newest,
    older,
    release,
    require_release,
    safe,
)
from .repository import (
    find,
    go_direct_requirements,
    go_version,
    next_major_path,
)
from .upstream import (
    python_minors,
)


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
    try:
        pins = parse_copied_sources(repo.read(COPIED_SOURCES))
    except ValueError as exc:
        raise WatchError(str(exc)) from exc
    for module, version, directory in pins:
        require_release(version, module)
        copies = repo.occurrences(
            rf"^{re.escape(directory)}/[^/]+\.go$", rf"^// Copied from {re.escape(module)} (\S+)"
        )
        if set(copies) != {version}:
            raise WatchError(f"{directory}: source versions disagree with {COPIED_SOURCES}")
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
                    [directory, COPIED_SOURCES],
                    "source copied outside go.mod, review local changes and update the copied source pin",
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

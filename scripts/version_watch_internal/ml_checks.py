"""Compatibility checks for the pinned ML runtime and Python packages."""

import re

from .policy import (
    ML_DOCKERFILE,
    ML_REQUIREMENTS,
    Item,
    WatchError,
    newest,
    pinned_version,
    release,
    rule_text,
    satisfies,
    suppressed,
)
from .repository import (
    ml_ignores,
    ml_python,
    requirement,
    torch_pins,
)
from .upstream import (
    granite_releases,
    python_minors,
    torch_wheels,
)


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

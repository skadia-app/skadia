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
    compatible = [
        v
        for v, minors in torch_wheels(net, index, suffix).items()
        if minor in minors and satisfies(v, spec)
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
    lines, ready = [], []
    for minor in newer:
        blockers = []
        if minor not in wheels.get(torch_version, ()):
            blockers.append(f"pinned torch {torch_version}{suffix} has no wheel")
            if with_wheel := [v for v, pythons in wheels.items() if minor in pythons]:
                blockers[-1] += f" (torch wheels for it start at {min(with_wheel, key=release)})"
        if reason := sklearn_blocker(releases, minor, sklearn_spec):
            blockers.append(reason)
        if blockers:
            lines.append(f"{minor} held: " + "; ".join(blockers))
        else:
            ready.append(minor)
            lines.append(f"{minor} passes the pin checks with torch {torch_version}")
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
        items.append(Item(f"pip-{name}", name, current, available, where, why))
    return items

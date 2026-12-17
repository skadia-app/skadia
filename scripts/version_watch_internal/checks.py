"""Ordered version checks and failure isolation."""

from pathlib import Path

from .image_checks import (
    check_compose_majors,
    check_copied_images,
    check_debian,
    check_tag_variants,
    check_workflow_images,
)
from .ml_checks import (
    check_granite,
    check_ml_python,
    check_python_ignores,
    check_torch_pin,
)
from .policy import (
    DEPENDABOT_FILE,
    ML_REQUIREMENTS,
    Item,
    WatchError,
    rule_text,
)
from .repository import (
    compose_ignores,
    normal_directory,
    parse_ignores,
)
from .tool_checks import (
    check_basemap_assets,
    check_copied_go,
    check_go_builder,
    check_go_majors,
    check_go_toolchain,
    check_node,
    check_runner,
    check_visualizer,
    check_workflow_python,
    check_workflow_tools,
)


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

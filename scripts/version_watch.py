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

# Keep direct execution and import-by-path working from any current directory.
_script_directory = str(Path(__file__).resolve().parent)
if _script_directory not in sys.path:
    sys.path.insert(0, _script_directory)

from version_watch_internal.policy import (  # noqa: E402
    API_DOCKERFILE as API_DOCKERFILE,
    API_GO_MOD as API_GO_MOD,
    BASEMAP_MANIFEST as BASEMAP_MANIFEST,
    BODY_LIMIT as BODY_LIMIT,
    CI_IMAGE_RE as CI_IMAGE_RE,
    COMMENT_ROWS as COMMENT_ROWS,
    COMPOSE_FILE as COMPOSE_FILE,
    COPY_FROM_RE as COPY_FROM_RE,
    DEBIAN_RE as DEBIAN_RE,
    DEPENDABOT_FILE as DEPENDABOT_FILE,
    DOCKERFILES as DOCKERFILES,
    ENV_EXAMPLE as ENV_EXAMPLE,
    FROM_PREFIX as FROM_PREFIX,
    GO_INVENTORY as GO_INVENTORY,
    GO_MODS as GO_MODS,
    GO_VERSION_FILE_RE as GO_VERSION_FILE_RE,
    ISSUE_AUTHOR as ISSUE_AUTHOR,
    ISSUE_LABELS as ISSUE_LABELS,
    ISSUE_TITLE as ISSUE_TITLE,
    Item as Item,
    LOOKUP_BUDGET_SECONDS as LOOKUP_BUDGET_SECONDS,
    MAJOR_UPDATE as MAJOR_UPDATE,
    MANUAL_MAJOR_SERVICES as MANUAL_MAJOR_SERVICES,
    MARKER as MARKER,
    ML_DOCKERFILE as ML_DOCKERFILE,
    ML_REQUIREMENTS as ML_REQUIREMENTS,
    NVMRC as NVMRC,
    OPERATORS as OPERATORS,
    PYTHON_VERSION_RE as PYTHON_VERSION_RE,
    REQUEST_TIMEOUT_SECONDS as REQUEST_TIMEOUT_SECONDS,
    RETRY_AFTER_CAP_SECONDS as RETRY_AFTER_CAP_SECONDS,
    RUNNER_IMAGES_README as RUNNER_IMAGES_README,
    RUNNER_RE as RUNNER_RE,
    SAFE_SPEC_RE as SAFE_SPEC_RE,
    SAFE_VERSION_RE as SAFE_VERSION_RE,
    SPACE as SPACE,
    STATE_RE as STATE_RE,
    TAG_RE as TAG_RE,
    UPDATE_TYPES as UPDATE_TYPES,
    VISUALIZER as VISUALIZER,
    WORKFLOWS as WORKFLOWS,
    WatchError as WatchError,
    newest as newest,
    older as older,
    pinned_version as pinned_version,
    release as release,
    require_release as require_release,
    rule_text as rule_text,
    safe as safe,
    satisfies as satisfies,
    suppressed as suppressed,
    update_level as update_level,
)

from version_watch_internal.repository import (  # noqa: E402
    LIST_ITEM_RE as LIST_ITEM_RE,
    Repo as Repo,
    compose_ignores as compose_ignores,
    compose_images as compose_images,
    find as find,
    go_direct_requirements as go_direct_requirements,
    go_mod_directives as go_mod_directives,
    go_version as go_version,
    granite_pin as granite_pin,
    ignores as ignores,
    inline_list as inline_list,
    ml_ignores as ml_ignores,
    ml_python as ml_python,
    next_major_path as next_major_path,
    normal_directory as normal_directory,
    parse_ignores as parse_ignores,
    pyproject_limits as pyproject_limits,
    requirement as requirement,
    split_image as split_image,
    torch_pin as torch_pin,
    torch_pins as torch_pins,
)

from version_watch_internal.upstream import (  # noqa: E402
    Granite as Granite,
    Net as Net,
    granite_releases as granite_releases,
    newest_tag as newest_tag,
    python_minors as python_minors,
    retry_after as retry_after,
    tag_family as tag_family,
    torch_wheels as torch_wheels,
)

from version_watch_internal.ml_checks import (  # noqa: E402
    check_granite as check_granite,
    check_ml_python as check_ml_python,
    check_python_ignores as check_python_ignores,
    check_torch_pin as check_torch_pin,
    sklearn_blocker as sklearn_blocker,
)

from version_watch_internal.image_checks import (  # noqa: E402
    check_compose_majors as check_compose_majors,
    check_copied_images as check_copied_images,
    check_debian as check_debian,
    check_tag_variants as check_tag_variants,
    check_workflow_images as check_workflow_images,
)

from version_watch_internal.tool_checks import (  # noqa: E402
    check_basemap_assets as check_basemap_assets,
    check_copied_go as check_copied_go,
    check_go_builder as check_go_builder,
    check_go_majors as check_go_majors,
    check_go_toolchain as check_go_toolchain,
    check_node as check_node,
    check_runner as check_runner,
    check_visualizer as check_visualizer,
    check_workflow_python as check_workflow_python,
    check_workflow_tools as check_workflow_tools,
    copied_go_pins as copied_go_pins,
    ga_ubuntu_runners as ga_ubuntu_runners,
    go_proxy as go_proxy,
    latest_go_major as latest_go_major,
    visualizer_version as visualizer_version,
    workflow_tool_pins as workflow_tool_pins,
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

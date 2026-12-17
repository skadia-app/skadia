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
import json as json
import os
import sys
import time
import urllib as urllib
from pathlib import Path

# Keep direct execution and import-by-path working from any current directory.
_script_directory = str(Path(__file__).resolve().parent)
if _script_directory not in sys.path:
    sys.path.insert(0, _script_directory)

# Retain the script's public helpers for callers and offline tests.
from version_watch_internal.checks import (  # noqa: E402
    CHECKS as CHECKS,
    check_ignore_rules as check_ignore_rules,
    run_checks as run_checks,
)

from version_watch_internal.image_checks import (  # noqa: E402
    check_compose_majors as check_compose_majors,
    check_copied_images as check_copied_images,
    check_debian as check_debian,
    check_tag_variants as check_tag_variants,
    check_workflow_images as check_workflow_images,
)

from version_watch_internal.ml_checks import (  # noqa: E402
    check_granite as check_granite,
    check_ml_python as check_ml_python,
    check_python_ignores as check_python_ignores,
    check_torch_pin as check_torch_pin,
    sklearn_blocker as sklearn_blocker,
)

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
    Item as Item,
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

from version_watch_internal.report import (  # noqa: E402
    merged_state as merged_state,
    previous_state as previous_state,
    render as render,
    sync as sync,
    tracking_issue as tracking_issue,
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

#!/usr/bin/env python3
"""Report version pins that Dependabot does not update or deliberately holds.

Versions come from tracked files and optional package inventories from the
weekly image builds. Without --update-issue it only prints the report. A pin
that can no longer be found, or a lookup that fails, makes the run exit
non-zero; it is never reported as "up to date".

The tracking issue is found by its marker and by its creator, github-actions[bot].
A run with a personal token therefore creates a separate issue next to the one
of the scheduled workflow.
"""

import argparse
import os
import sys
import time
from pathlib import Path

# Keep direct execution and import-by-path working from any current directory.
if str(Path(__file__).resolve().parent) not in sys.path:
    sys.path.insert(0, str(Path(__file__).resolve().parent))

from version_watch_internal import (
    checks as _checks,
    image_checks as _image_checks,
    image_packages as _image_packages,
    ml_checks as _ml_checks,
    policy as _policy,
    report as _report,
    repository as _repository,
    tool_checks as _tool_checks,
    upstream as _upstream,
)

# Keep these helpers available through the command module.
CHECKS = _checks.CHECKS
check_ignore_rules = _checks.check_ignore_rules
run_checks = _checks.run_checks

check_compose_majors = _image_checks.check_compose_majors
check_copied_images = _image_checks.check_copied_images
check_debian = _image_checks.check_debian
check_tag_variants = _image_checks.check_tag_variants
check_workflow_images = _image_checks.check_workflow_images

check_ml_python = _ml_checks.check_ml_python
check_python_ignores = _ml_checks.check_python_ignores
check_torch_pin = _ml_checks.check_torch_pin
sklearn_blocker = _ml_checks.sklearn_blocker

API_DOCKERFILE = _policy.API_DOCKERFILE
API_GO_MOD = _policy.API_GO_MOD
BASEMAP_MANIFEST = _policy.BASEMAP_MANIFEST
BODY_LIMIT = _policy.BODY_LIMIT
CI_IMAGE_RE = _policy.CI_IMAGE_RE
COMMENT_ROWS = _policy.COMMENT_ROWS
COMPOSE_FILE = _policy.COMPOSE_FILE
COPY_FROM_RE = _policy.COPY_FROM_RE
DEBIAN_RE = _policy.DEBIAN_RE
DEPENDABOT_FILE = _policy.DEPENDABOT_FILE
DOCKERFILES = _policy.DOCKERFILES
ENV_EXAMPLE = _policy.ENV_EXAMPLE
FROM_PREFIX = _policy.FROM_PREFIX
COPIED_SOURCES = _tool_checks.COPIED_SOURCES
GO_MODS = _policy.GO_MODS
GO_VERSION_FILE_RE = _policy.GO_VERSION_FILE_RE
ISSUE_AUTHOR = _policy.ISSUE_AUTHOR
ISSUE_LABELS = _policy.ISSUE_LABELS
ISSUE_TITLE = _policy.ISSUE_TITLE
LOOKUP_BUDGET_SECONDS = _policy.LOOKUP_BUDGET_SECONDS
MAJOR_UPDATE = _policy.MAJOR_UPDATE
MANUAL_MAJOR_SERVICES = _policy.MANUAL_MAJOR_SERVICES
MARKER = _policy.MARKER
ML_DOCKERFILE = _policy.ML_DOCKERFILE
ML_REQUIREMENTS = _policy.ML_REQUIREMENTS
NVMRC = _policy.NVMRC
OPERATORS = _policy.OPERATORS
PYTHON_VERSION_RE = _policy.PYTHON_VERSION_RE
REQUEST_TIMEOUT_SECONDS = _policy.REQUEST_TIMEOUT_SECONDS
RETRY_AFTER_CAP_SECONDS = _policy.RETRY_AFTER_CAP_SECONDS
RUNNER_IMAGES_README = _policy.RUNNER_IMAGES_README
RUNNER_RE = _policy.RUNNER_RE
SAFE_VERSION_RE = _policy.SAFE_VERSION_RE
SPACE = _policy.SPACE
STATE_RE = _policy.STATE_RE
TAG_RE = _policy.TAG_RE
UPDATE_TYPES = _policy.UPDATE_TYPES
VISUALIZER = _policy.VISUALIZER
WORKFLOWS = _policy.WORKFLOWS
Item = _policy.Item
WatchError = _policy.WatchError
newest = _policy.newest
older = _policy.older
pinned_version = _policy.pinned_version
release = _policy.release
require_release = _policy.require_release
rule_text = _policy.rule_text
safe = _policy.safe
satisfies = _policy.satisfies
suppressed = _policy.suppressed
update_level = _policy.update_level

merged_state = _report.merged_state
previous_state = _report.previous_state
render = _report.render
sync = _report.sync
tracking_issue = _report.tracking_issue

LIST_ITEM_RE = _repository.LIST_ITEM_RE
Repo = _repository.Repo
compose_ignores = _repository.compose_ignores
compose_images = _repository.compose_images
find = _repository.find
go_direct_requirements = _repository.go_direct_requirements
go_mod_directives = _repository.go_mod_directives
go_version = _repository.go_version
ignores = _repository.ignores
inline_list = _repository.inline_list
ml_ignores = _repository.ml_ignores
ml_python = _repository.ml_python
next_major_path = _repository.next_major_path
normal_directory = _repository.normal_directory
parse_ignores = _repository.parse_ignores
requirement = _repository.requirement
split_image = _repository.split_image
torch_pin = _repository.torch_pin
torch_pins = _repository.torch_pins

check_basemap_assets = _tool_checks.check_basemap_assets
check_copied_go = _tool_checks.check_copied_go
check_go_builder = _tool_checks.check_go_builder
check_go_majors = _tool_checks.check_go_majors
check_go_toolchain = _tool_checks.check_go_toolchain
check_node = _tool_checks.check_node
check_runner = _tool_checks.check_runner
check_visualizer = _tool_checks.check_visualizer
check_workflow_python = _tool_checks.check_workflow_python
check_workflow_tools = _tool_checks.check_workflow_tools
copied_go_pins = _tool_checks.copied_go_pins
ga_ubuntu_runners = _tool_checks.ga_ubuntu_runners
go_proxy = _tool_checks.go_proxy
latest_go_major = _tool_checks.latest_go_major
visualizer_version = _tool_checks.visualizer_version
workflow_tool_pins = _tool_checks.workflow_tool_pins

Net = _upstream.Net
newest_tag = _upstream.newest_tag
python_minors = _upstream.python_minors
retry_after = _upstream.retry_after
tag_family = _upstream.tag_family
torch_wheels = _upstream.torch_wheels


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--update-issue",
        action="store_true",
        help=(
            f"update the issue by {ISSUE_AUTHOR} (another token creates a separate issue). "
            "Requires GITHUB_TOKEN, GITHUB_REPOSITORY and --image-packages"
        ),
    )
    parser.add_argument(
        "--image-packages",
        type=Path,
        help="directory with api.txt and ml.txt from the scheduled image builds",
    )
    args = parser.parse_args(argv)

    token = os.environ.get("GITHUB_TOKEN")
    repository = os.environ.get("GITHUB_REPOSITORY")
    if args.update_issue and not (token and repository):
        parser.error("--update-issue needs GITHUB_TOKEN and GITHUB_REPOSITORY")

    net = Net(token)
    net.deadline = time.monotonic() + LOOKUP_BUDGET_SECONDS
    repo = Repo(Path(__file__).resolve().parent.parent)
    if args.image_packages or args.update_issue:
        checks = [*CHECKS, *_image_packages.checks(args.image_packages)]
        results, failures = run_checks(repo, net, checks)
    else:
        results, failures = run_checks(repo, net)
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

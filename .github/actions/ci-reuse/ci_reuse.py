#!/usr/bin/env python3
"""Decide whether a push to main may reuse the result of a pull request run.

A run of a workflow on main may skip its expensive jobs when a pull request
run of the same workflow already tested exactly the tree of the pushed
commit and passed on its first attempt. Every condition must hold; any doubt
or error means a full run:

  1. The event is a push that is not forced, on the first run attempt.
  2. The switch (repository variable SKADIA_CI_REUSE) is exactly "on".
  3. The pushed commit is the merge commit of a merged pull request whose
     head and base are in this repository (any base branch, so the top
     layer of a stack counts). An empty answer is asked again, three times
     at most, ten seconds apart.
  4. A completed, successful pull request run of this workflow, first
     attempt, for the head commit of that pull request, from this
     repository, belongs to that pull request. No other completed pull
     request run of the workflow for that head commit and repository ended
     otherwise or needed a second attempt (closing and reopening the pull
     request is no way around a failed run). A new commit with the same
     tree still is: the check looks at the head commit only.
  5. That run holds an unexpired artifact tested-tree-<tree>, where <tree>
     is the tree of the pushed commit, and every further required artifact,
     and every job of its latest attempt succeeded, except jobs listed as
     skipped by design on pull requests, which may also be skipped.
  6. Optional: the newest completed scheduled run of this workflow on the
     branch succeeded on its first attempt and is not older than the given
     number of hours.

The script only reads (`gh api --method GET`). Each call may take
GH_TIMEOUT_SECONDS, all calls together DEADLINE_SECONDS; beyond that the
open conditions count as not met. It writes reuse, run-id and pr to
$GITHUB_OUTPUT and a table of the conditions to $GITHUB_STEP_SUMMARY;
without these variables it prints both. Inputs come from the environment,
see read_config().
"""

import json
import math
import os
import re
import subprocess
import sys
import time
from datetime import datetime, timedelta, timezone

MARKER_PREFIX = "tested-tree-"
PULL_ATTEMPTS = 3
PULL_RETRY_SECONDS = 10
PER_PAGE = 100
MAX_PAGES = 10
GH_TIMEOUT_SECONDS = 20
# Well below the five-minute timeout of the calling jobs, so the summary is
# still written when the API is slow.
DEADLINE_SECONDS = 150
FULL_SHA = re.compile(r"[0-9a-f]{40}")

TITLES = {
    1: "push, not forced, first attempt",
    2: "switch SKADIA_CI_REUSE is on",
    3: "merged pull request of this repository",
    4: "successful first-attempt pull request run, none failed",
    5: "run holds the required artifacts, every job passed",
    6: "recent successful scheduled full run",
}


class ReuseError(Exception):
    """A lookup failed; the condition counts as not met."""


def read_config(env):
    """Inputs from the environment; missing values become empty strings."""
    return {
        "repo": env.get("REPO", ""),
        "sha": env.get("SHA", ""),
        "event": env.get("EVENT", ""),
        "forced": env.get("FORCED", ""),
        "run_attempt": env.get("RUN_ATTEMPT", ""),
        "workflow_ref": env.get("WORKFLOW_REF", ""),
        "branch": env.get("BRANCH", ""),
        "switch": env.get("SWITCH", ""),
        "artifacts": env.get("ARTIFACTS", "").split(),
        "skippable_jobs": {
            line.strip() for line in env.get("SKIPPABLE_JOBS", "").splitlines() if line.strip()
        },
        "max_age": env.get("SCHEDULED_MAX_AGE_HOURS", "").strip(),
        "server_url": env.get("SERVER_URL", "") or "https://github.com",
    }


class GitHub:
    """Read-only access to the REST API through the gh command line tool."""

    def __init__(self, env, clock=time.monotonic):
        self.env = env
        self.clock = clock
        self.deadline = clock() + DEADLINE_SECONDS

    def get(self, endpoint):
        remaining = self.deadline - self.clock()
        if remaining <= 0:
            raise ReuseError(f"time budget of {DEADLINE_SECONDS} s used up")
        command = [
            "gh",
            "api",
            "--method",
            "GET",
            "-H",
            "Accept: application/vnd.github+json",
            "-H",
            "X-GitHub-Api-Version: 2022-11-28",
            endpoint,
        ]
        try:
            done = subprocess.run(
                command,
                env=self.env,
                capture_output=True,
                text=True,
                timeout=min(GH_TIMEOUT_SECONDS, remaining),
                check=False,
            )
        except (OSError, subprocess.TimeoutExpired) as err:
            raise ReuseError(f"gh api {endpoint}: {err}") from err
        if done.returncode != 0:
            message = (done.stderr or done.stdout).strip().splitlines()
            raise ReuseError(f"gh api {endpoint}: exit {done.returncode}: {' '.join(message[:3])}")
        try:
            return json.loads(done.stdout)
        except json.JSONDecodeError as err:
            raise ReuseError(f"gh api {endpoint}: no JSON in the answer") from err


def workflow_file(workflow_ref):
    """tests.yml from owner/repo/.github/workflows/tests.yml@refs/heads/main."""
    match = re.fullmatch(r"[^/]+/[^/]+/\.github/workflows/([^/@]+\.ya?ml)@.+", workflow_ref)
    if not match:
        raise ReuseError(f"cannot read the workflow file from {workflow_ref!r}")
    return match[1]


def tree_of(sha, env):
    if not FULL_SHA.fullmatch(sha):
        raise ReuseError(f"not a full commit SHA: {sha!r}")
    try:
        done = subprocess.run(
            ["git", "rev-parse", "--verify", "--quiet", f"{sha}^{{tree}}"],
            env=env,
            capture_output=True,
            text=True,
            timeout=GH_TIMEOUT_SECONDS,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as err:
        raise ReuseError(f"git rev-parse: {err}") from err
    tree = done.stdout.strip()
    if done.returncode != 0 or not FULL_SHA.fullmatch(tree):
        raise ReuseError(f"no tree for commit {sha} in the checkout")
    return tree


def repo_name(repository):
    """full_name of a repository object, or None (e.g. a deleted fork)."""
    if isinstance(repository, dict):
        return repository.get("full_name")
    return None


def entries(answer, key, what):
    """The list under key in an answer object, or ReuseError."""
    batch = answer.get(key) if isinstance(answer, dict) else None
    if not isinstance(batch, list):
        raise ReuseError(f"unexpected answer for {what}")
    return batch


def paged(github, endpoint, key, what, noun):
    """Entries of a paged listing; ReuseError if it does not end in MAX_PAGES."""
    seen, total = 0, None
    for page in range(1, MAX_PAGES + 1):
        answer = github.get(f"{endpoint}&per_page={PER_PAGE}&page={page}")
        batch = entries(answer, key, what)
        if total is None:
            total = answer.get("total_count")
        seen += len(batch)
        yield from batch
        if len(batch) < PER_PAGE or (isinstance(total, int) and seen >= total):
            return
    raise ReuseError(f"more than {MAX_PAGES} pages of {noun}, not all checked")


def find_pull_request(github, cfg, sleep):
    """Condition 3: the merged pull request whose merge commit is the push."""
    endpoint = f"repos/{cfg['repo']}/commits/{cfg['sha']}/pulls?per_page={PER_PAGE}"
    pulls = []
    for attempt in range(1, PULL_ATTEMPTS + 1):
        pulls = github.get(endpoint)
        if not isinstance(pulls, list):
            raise ReuseError("unexpected answer for the pull requests of the commit")
        if pulls:
            break
        if attempt < PULL_ATTEMPTS:
            sleep(PULL_RETRY_SECONDS)
    if not pulls:
        return None, f"no pull request lists the commit (asked {PULL_ATTEMPTS} times)"
    pulls = [pr for pr in pulls if isinstance(pr, dict)]

    def from_this_repository(pr):
        head, base = pr.get("head") or {}, pr.get("base") or {}
        return repo_name(head.get("repo")) == cfg["repo"] == repo_name(base.get("repo"))

    matches = [
        pr
        for pr in pulls
        if pr.get("merged_at")
        and pr.get("merge_commit_sha") == cfg["sha"]
        and from_this_repository(pr)
    ]
    if len(matches) != 1:
        numbers = ", ".join(f"#{pr.get('number')}" for pr in pulls)
        return None, (
            f"{len(matches)} merged pull requests of this repository with this merge "
            f"commit (listed: {numbers or 'none'})"
        )
    pr = matches[0]
    head, base = pr.get("head") or {}, pr.get("base") or {}
    if not FULL_SHA.fullmatch(str(head.get("sha", ""))) or not head.get("ref"):
        return None, f"pull request #{pr.get('number')} has no head commit"
    return pr, f"#{pr['number']} (head {head['sha'][:12]}, base {base.get('ref')})"


def belongs_to(run, pr):
    """Whether a pull request run belongs to the pull request.

    GitHub lists the open pull requests of a run's head branch in
    pull_requests. Once the pull request is merged (and its branch deleted)
    the list is empty; the head branch then has to match instead. A run that
    names other pull requests only belongs to one of those.
    """
    listed = run.get("pull_requests") or []
    if listed:
        return any(isinstance(item, dict) and item.get("number") == pr["number"] for item in listed)
    return run.get("head_branch") == pr["head"]["ref"]


def find_runs(github, cfg, workflow, pr):
    """Condition 4: successful first-attempt pull request runs, newest first.

    Also returns the completed runs for the same head commit and repository
    that ended otherwise or needed another attempt; any of them voids the
    successful ones.
    """
    head_sha = pr["head"]["sha"]
    runs, doubtful, seen = [], [], 0
    listing = paged(
        github,
        f"repos/{cfg['repo']}/actions/workflows/{workflow}/runs"
        f"?event=pull_request&head_sha={head_sha}",
        "workflow_runs",
        "the workflow runs",
        "runs",
    )
    for run in listing:
        seen += 1
        if not (
            isinstance(run, dict)
            and run.get("event") == "pull_request"
            and run.get("head_sha") == head_sha
            and repo_name(run.get("head_repository")) == cfg["repo"]
            and run.get("status") == "completed"
        ):
            continue
        if run.get("conclusion") != "success" or run.get("run_attempt") != 1:
            doubtful.append(run)
        elif isinstance(run.get("id"), int) and belongs_to(run, pr):
            runs.append(run)
    return runs, doubtful, seen


def has_artifact(github, cfg, run_id, name):
    answer = github.get(
        f"repos/{cfg['repo']}/actions/runs/{run_id}/artifacts?name={name}&per_page={PER_PAGE}"
    )
    return any(
        isinstance(item, dict) and item.get("name") == name and item.get("expired") is False
        for item in entries(answer, "artifacts", "the artifacts of a run")
    )


def job_problems(github, cfg, run_id):
    """Jobs of the run's latest attempt that did not succeed.

    A job named in the skippable list may also be skipped: it is skipped on
    pull requests by design (the reuse job itself, reports for scheduled
    runs). An empty job list is a problem too.
    """
    problems, seen = [], 0
    listing = paged(
        github,
        f"repos/{cfg['repo']}/actions/runs/{run_id}/jobs?filter=latest",
        "jobs",
        "the jobs of a run",
        "jobs",
    )
    for job in listing:
        seen += 1
        if not isinstance(job, dict):
            raise ReuseError("unexpected job in the jobs of a run")
        name, conclusion = job.get("name"), job.get("conclusion")
        if conclusion == "success":
            continue
        if conclusion == "skipped" and name in cfg["skippable_jobs"]:
            continue
        problems.append(f"{name}: {conclusion}")
    if seen == 0:
        problems.append("no jobs listed")
    return problems


def parse_time(value):
    return datetime.strptime(value, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)


def parse_max_age(value):
    """Hours from SCHEDULED_MAX_AGE_HOURS: a finite number above zero."""
    try:
        hours = float(value)
    except ValueError as err:
        raise ReuseError(f"not a number of hours: {value!r}") from err
    if not math.isfinite(hours) or hours <= 0:
        raise ReuseError(f"not a positive number of hours: {value!r}")
    return hours


def check_scheduled_run(github, cfg, workflow, max_age_hours, now):
    """Condition 6: the newest completed scheduled run passed and is recent."""
    answer = github.get(
        f"repos/{cfg['repo']}/actions/workflows/{workflow}/runs"
        f"?event=schedule&branch={cfg['branch']}&status=completed&per_page=1"
    )
    batch = entries(answer, "workflow_runs", "the scheduled runs")
    if not batch:
        return False, "no completed scheduled run"
    run = batch[0]
    try:
        created = parse_time(run["created_at"])
    except (KeyError, TypeError, ValueError) as err:
        raise ReuseError("scheduled run without a readable start time") from err
    age = now - created
    hours = age.total_seconds() / 3600
    detail = (
        f"run {run.get('html_url', run.get('id'))}: {run.get('conclusion')}, "
        f"attempt {run.get('run_attempt')}, {hours:.1f} h old"
    )
    if run.get("conclusion") != "success":
        return False, detail
    if run.get("run_attempt") != 1:
        return False, f"{detail}, green only after a re-run"
    if age > timedelta(hours=max_age_hours):
        return False, f"{detail}, older than {max_age_hours:g} h"
    return True, detail


class Evaluation:
    """The conditions in order. Each one is evaluated and reported even when
    an earlier one failed, so the summary shows the whole picture while the
    switch is off."""

    def __init__(self, cfg, env, now, sleep, clock):
        self.cfg, self.env, self.now, self.sleep = cfg, env, now, sleep
        self.github = GitHub(env, clock)
        self.rows = []
        self.pr = self.run = self.tree = None
        self.runs = []

    def report(self, number, condition):
        try:
            met, detail = condition()
        except ReuseError as err:
            met, detail = False, f"error: {err}"
        self.rows.append((number, TITLES[number], met, detail))

    def event(self):
        cfg = self.cfg
        met = cfg["event"] == "push" and cfg["forced"] == "false" and cfg["run_attempt"] == "1"
        return met, (
            f"event {cfg['event'] or '-'}, forced {cfg['forced'] or '-'}, "
            f"attempt {cfg['run_attempt'] or '-'}"
        )

    def switch(self):
        return self.cfg["switch"] == "on", f"value {self.cfg['switch']!r}"

    def pull_request(self):
        self.pr, detail = find_pull_request(self.github, self.cfg, self.sleep)
        return self.pr is not None, detail

    def pull_request_run(self):
        if self.pr is None:
            return False, "no pull request"
        workflow = workflow_file(self.cfg["workflow_ref"])
        runs, doubtful, seen = find_runs(self.github, self.cfg, workflow, self.pr)
        detail = f"{len(runs)} of {seen} runs of {workflow} for {self.pr['head']['sha'][:12]}"
        if doubtful:
            detail += "; voided by " + ", ".join(
                f"run {r.get('id')} ({r.get('conclusion')}, attempt {r.get('run_attempt')})"
                for r in doubtful
            )
            runs = []
        self.runs = runs
        return bool(runs), detail

    def artifacts_and_jobs(self):
        if self.pr is None:
            return False, "no pull request"
        if not self.runs:
            return False, "no run"
        tree = self.tree or tree_of(self.cfg["sha"], self.env)
        names = [MARKER_PREFIX + tree] + self.cfg["artifacts"]
        missing = {}
        for candidate in self.runs:
            absent = [
                n for n in names if not has_artifact(self.github, self.cfg, candidate["id"], n)
            ]
            if absent:
                missing[candidate["id"]] = "lacks " + ", ".join(absent)
                continue
            problems = job_problems(self.github, self.cfg, candidate["id"])
            if problems:
                missing[candidate["id"]] = "jobs " + ", ".join(problems)
                continue
            self.run = candidate
            return True, ", ".join(names)
        return False, "; ".join(f"run {i} {why}" for i, why in missing.items())

    def scheduled_run(self):
        max_age = parse_max_age(self.cfg["max_age"])
        workflow = workflow_file(self.cfg["workflow_ref"])
        if not self.cfg["branch"]:
            raise ReuseError("no branch")
        return check_scheduled_run(self.github, self.cfg, workflow, max_age, self.now)

    def evaluate(self):
        try:
            self.tree = tree_of(self.cfg["sha"], self.env)
        except ReuseError:
            pass  # condition 5 reports it; the summary shows the tree when known
        self.report(1, self.event)
        self.report(2, self.switch)
        self.report(3, self.pull_request)
        self.report(4, self.pull_request_run)
        self.report(5, self.artifacts_and_jobs)
        if self.cfg["max_age"]:
            self.report(6, self.scheduled_run)
        return all(met for _, _, met, _ in self.rows)


def evaluate(cfg, env, now, sleep, clock=time.monotonic):
    """Returns (reuse, rows, chosen run, pull request, tree)."""
    check = Evaluation(cfg, env, now, sleep, clock)
    reuse = check.evaluate()
    return reuse, check.rows, check.run, check.pr, check.tree


def summary(cfg, reuse, rows, run, pr, tree):
    lines = [
        "### Reuse of a pull request run",
        "",
        f"Result: **reuse={'true' if reuse else 'false'}**"
        + ("" if reuse else " (the jobs run in full)"),
        "",
        "| Condition | Met | Detail |",
        "| --- | --- | --- |",
    ]
    for number, title, met, detail in rows:
        text = str(detail).replace("|", "\\|").replace("\n", " ")
        lines.append(f"| {number}. {title} | {'yes' if met else 'no'} | {text} |")
    lines.append("")
    lines.append(f"- Commit: `{cfg['sha'] or '-'}`, tree `{tree or '-'}`")
    if pr is not None:
        lines.append(f"- Pull request: {cfg['server_url']}/{cfg['repo']}/pull/{pr['number']}")
    if run is not None:
        lines.append(f"- Pull request run: {run.get('html_url') or run['id']}")
    return "\n".join(lines) + "\n"


def main(env=None, now=None, sleep=time.sleep, clock=time.monotonic):
    env = dict(os.environ if env is None else env)
    cfg = read_config(env)
    now = now or datetime.now(timezone.utc)
    try:
        reuse, rows, run, pr, tree = evaluate(cfg, env, now, sleep, clock)
    except Exception as err:  # noqa: BLE001 - any doubt means a full run
        print(f"::warning::Reuse check failed, running in full: {err}")
        reuse, rows, run, pr, tree = False, [(0, "check", False, f"error: {err}")], None, None, None
    text = summary(cfg, reuse, rows, run, pr, tree)
    outputs = [
        f"reuse={'true' if reuse else 'false'}",
        f"run-id={run['id'] if reuse else ''}",
        f"pr={pr['number'] if reuse else ''}",
    ]
    print(text)
    output_file = env.get("GITHUB_OUTPUT")
    if output_file:
        with open(output_file, "a", encoding="utf-8") as handle:
            handle.write("\n".join(outputs) + "\n")
    else:
        print("\n".join(outputs))
    summary_file = env.get("GITHUB_STEP_SUMMARY")
    if summary_file:
        with open(summary_file, "a", encoding="utf-8") as handle:
            handle.write(text)
    return 0


if __name__ == "__main__":
    sys.exit(main())

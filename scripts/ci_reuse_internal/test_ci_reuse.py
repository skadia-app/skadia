"""Offline tests for .github/actions/ci-reuse/ci_reuse.py.

Every test starts from a scenario in which all conditions hold (the
counter-check) and changes one thing. gh is replaced by fake_gh.py; the
commit and its tree come from a scratch git repository.
"""

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from contextlib import redirect_stdout
from datetime import datetime, timezone
from io import StringIO
from pathlib import Path
from unittest import TestCase, main, mock
from urllib.parse import urlencode

REPO_ROOT = Path(__file__).resolve().parents[2]
HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(REPO_ROOT / ".github" / "actions" / "ci-reuse"))

import ci_reuse  # noqa: E402

REPO = "example-org/example-repo"
FORK = "someone-else/example-repo"
WORKFLOW_REF = f"{REPO}/.github/workflows/tests.yml@refs/heads/main"
HEAD = "c" * 40
OTHER_HEAD = "d" * 40
PR_NUMBER = 41
RUN_ID = 9001
RUNS_URL = f"https://github.example.test/{REPO}/actions/runs"
REUSE_JOB = "Tests / reuse the pull request run"
REPORT_JOB = "Report a failed scheduled run"
NOW = datetime(2030, 1, 10, 12, 0, 0, tzinfo=timezone.utc)
FULL_RUN_SHA = "f" * 40
OTHER_SHA = "e" * 40


def ok(body):
    return {"exit": 0, "body": body}


def failing(code=1):
    return {"exit": code, "stderr": "gh: Server Error (HTTP 502)"}


def git_env():
    env = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
        "GIT_CONFIG_GLOBAL": os.devnull,
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_AUTHOR_NAME": "Test",
        "GIT_AUTHOR_EMAIL": "test@example.com",
        "GIT_COMMITTER_NAME": "Test",
        "GIT_COMMITTER_EMAIL": "test@example.com",
        "GIT_AUTHOR_DATE": "2030-01-01T00:00:00Z",
        "GIT_COMMITTER_DATE": "2030-01-01T00:00:00Z",
    }
    return env


def git(*args, cwd, input=None):
    return subprocess.run(
        ["git", "-C", str(cwd), *args],
        input=input,
        env=git_env(),
        capture_output=True,
        text=True,
        check=True,
    ).stdout.strip()


class ReuseTest(TestCase):
    @classmethod
    def setUpClass(cls):
        # The scratch repository and the gh stand-in do not change between tests.
        cls.shared = Path(tempfile.mkdtemp(prefix="ci-reuse-test-"))
        cls.addClassCleanup(shutil.rmtree, cls.shared)
        cls.git_dir = cls.shared / "repo"
        cls.git_dir.mkdir()
        git("init", "-q", cwd=cls.git_dir)
        blob = git("hash-object", "-w", "--stdin", cwd=cls.git_dir, input="content\n")
        cls.tree = git("mktree", cwd=cls.git_dir, input=f"100644 blob {blob}\tfile.txt\n")
        cls.sha = git("commit-tree", cls.tree, "-m", "merge", cwd=cls.git_dir)
        cls.bin_dir = cls.shared / "bin"
        cls.bin_dir.mkdir()
        gh = cls.bin_dir / "gh"
        gh.write_text(f'#!/bin/sh\nexec "{sys.executable}" "{HERE / "fake_gh.py"}" "$@"\n')
        gh.chmod(0o755)

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="ci-reuse-test-"))
        self.addCleanup(shutil.rmtree, self.tmp)
        self.log = self.tmp / "gh.log"
        self.log.touch()
        self.routes_file = self.tmp / "routes.json"
        self.output = self.tmp / "output"
        self.summary_file = self.tmp / "summary"
        self.sleeps = []

        self.env = git_env() | {
            "PATH": f"{self.bin_dir}{os.pathsep}{os.environ.get('PATH', '/usr/bin:/bin')}",
            "GIT_DIR": str(self.git_dir / ".git"),
            "FAKE_GH_ROUTES": str(self.routes_file),
            "FAKE_GH_LOG": str(self.log),
            "GITHUB_OUTPUT": str(self.output),
            "GITHUB_STEP_SUMMARY": str(self.summary_file),
            "REPO": REPO,
            "SHA": self.sha,
            "EVENT": "push",
            "FORCED": "false",
            "RUN_ATTEMPT": "1",
            "WORKFLOW_REF": WORKFLOW_REF,
            "BRANCH": "main",
            "SERVER_URL": "https://github.example.test",
            "SWITCH": "on",
            "ARTIFACTS": "coverage-reports",
            "FULL_RUN_MAX_AGE_HOURS": "48",
            "SKIPPABLE_JOBS": f"{REUSE_JOB}\n{REPORT_JOB}\n",
        }
        self.routes = {}
        self.routes[self.pulls_endpoint()] = [ok([self.pr()])]
        self.routes[self.runs_endpoint(1)] = [
            ok({"total_count": 1, "workflow_runs": [self.pr_run()]})
        ]
        self.set_artifacts(RUN_ID, ["tested-tree-" + self.tree, "coverage-reports"])
        self.set_jobs(RUN_ID, self.green_jobs())
        self.fresh_scheduled = [self.scheduled_run()]
        self.fresh_manual = []
        self.set_fresh_runs()
        self.routes[self.commit_runs_endpoint()] = [
            ok({"total_count": 1, "workflow_runs": [self.scheduled_run()]})
        ]

    # Scenario pieces -------------------------------------------------------

    def pr(self, **changes):
        pr = {
            "number": PR_NUMBER,
            "merged_at": "2030-01-10T11:58:00Z",
            "merge_commit_sha": self.sha,
            "head": {"sha": HEAD, "ref": "feature/topic", "repo": {"full_name": REPO}},
            "base": {"ref": "main", "repo": {"full_name": REPO}},
        }
        pr.update(changes)
        return pr

    def pr_run(self, **changes):
        run = {
            "id": RUN_ID,
            "event": "pull_request",
            "head_sha": HEAD,
            "head_branch": "feature/topic",
            "head_repository": {"full_name": REPO},
            "pull_requests": [],
            "status": "completed",
            "conclusion": "success",
            "run_attempt": 1,
            "html_url": f"{RUNS_URL}/{changes.get('id', RUN_ID)}",
        }
        run.update(changes)
        return run

    def scheduled_run(self, **changes):
        run = {
            "id": 7,
            "event": "schedule",
            "status": "completed",
            "conclusion": "success",
            "run_attempt": 1,
            "created_at": "2030-01-09T12:00:00Z",
            "head_sha": FULL_RUN_SHA,
            "head_branch": "main",
            "html_url": f"{RUNS_URL}/7",
        }
        run.update(changes)
        return run

    def pulls_endpoint(self):
        return f"repos/{REPO}/commits/{self.sha}/pulls?per_page=100"

    def runs_endpoint(self, page, head=HEAD, workflow="tests.yml"):
        return (
            f"repos/{REPO}/actions/workflows/{workflow}/runs"
            f"?event=pull_request&head_sha={head}&per_page=100&page={page}"
        )

    def fresh_endpoint(self, event="schedule", workflow="tests.yml"):
        query = urlencode({"branch": "main", "created": ">=2030-01-08T12:00:00Z", "event": event})
        return f"repos/{REPO}/actions/workflows/{workflow}/runs?{query}&per_page=100&page=1"

    def manual_run(self, **changes):
        run = self.scheduled_run(id=8, event="workflow_dispatch", html_url=f"{RUNS_URL}/8")
        run.update(changes)
        return run

    def set_fresh_runs(self):
        for event, runs in (
            ("schedule", self.fresh_scheduled),
            ("workflow_dispatch", self.fresh_manual),
        ):
            self.routes[self.fresh_endpoint(event)] = [
                ok({"total_count": len(runs), "workflow_runs": runs})
            ]

    def commit_runs_endpoint(self, sha=None, workflow="tests.yml"):
        return (
            f"repos/{REPO}/actions/workflows/{workflow}/runs"
            f"?branch=main&head_sha={sha or FULL_RUN_SHA}&per_page=100&page=1"
        )

    def set_commit_runs(self, *runs, sha=None):
        self.routes[self.commit_runs_endpoint(sha)] = [
            ok({"total_count": len(runs), "workflow_runs": list(runs)})
        ]

    def artifacts_endpoint(self, run_id, name):
        return f"repos/{REPO}/actions/runs/{run_id}/artifacts?name={name}&per_page=100"

    def jobs_endpoint(self, run_id, page=1):
        return f"repos/{REPO}/actions/runs/{run_id}/jobs?filter=latest&per_page=100&page={page}"

    def green_jobs(self):
        return [
            {"name": "Tests / Go tests (handler, 1)", "status": "completed", "conclusion": "success"},
            {"name": "Tests / Go", "status": "completed", "conclusion": "success"},
            {"name": REUSE_JOB, "status": "completed", "conclusion": "skipped"},
            {"name": REPORT_JOB, "status": "completed", "conclusion": "skipped"},
        ]

    def set_jobs(self, run_id, jobs):
        self.routes[self.jobs_endpoint(run_id)] = [ok({"total_count": len(jobs), "jobs": jobs})]

    def set_artifacts(self, run_id, present, expired=()):
        for name in ["tested-tree-" + self.tree, "coverage-reports", *present, *expired]:
            items = []
            if name in present:
                items.append({"name": name, "expired": False})
            if name in expired:
                items.append({"name": name, "expired": True})
            self.routes[self.artifacts_endpoint(run_id, name)] = [
                ok({"total_count": len(items), "artifacts": items})
            ]

    # Running ---------------------------------------------------------------

    def check(self):
        self.routes_file.write_text(json.dumps(self.routes))
        with redirect_stdout(StringIO()):
            status = ci_reuse.main(self.env, now=NOW, sleep=self.sleeps.append)
        self.assertEqual(status, 0)
        outputs = dict(
            line.split("=", 1) for line in self.output.read_text().splitlines() if "=" in line
        )
        self.summary = self.summary_file.read_text()
        self.calls = [json.loads(line) for line in self.log.read_text().splitlines()]
        for call in self.calls:
            self.assertEqual(call[:3], ["api", "--method", "GET"], "the check only reads")
            self.assertNotIn("--cache", call, "a repeated request must reach the service")
        return outputs

    def met(self, number):
        match = re.search(rf"^\| {number}\. [^|]+\| (yes|no) \|", self.summary, re.MULTILINE)
        self.assertIsNotNone(match, f"condition {number} missing in the summary")
        return match[1] == "yes"

    def assert_reuse(self, conditions=6):
        outputs = self.check()
        self.assertEqual(outputs, {"reuse": "true", "run-id": str(RUN_ID), "pr": str(PR_NUMBER)})
        for number in range(1, conditions + 1):
            self.assertTrue(self.met(number), f"condition {number}\n{self.summary}")
        return outputs

    def assert_full_run(self, failed):
        outputs = self.check()
        self.assertEqual(outputs, {"reuse": "false", "run-id": "", "pr": ""}, self.summary)
        self.assertFalse(self.met(failed), f"condition {failed} should fail\n{self.summary}")
        self.assertIn("reuse=false", self.summary)
        return outputs

    def endpoint_calls(self, endpoint):
        return sum(1 for call in self.calls if call[-1] == endpoint)


class Baseline(ReuseTest):
    def test_all_conditions_hold(self):
        self.assert_reuse()
        self.assertIn(f"/{REPO}/pull/{PR_NUMBER}", self.summary)
        self.assertIn(f"actions/runs/{RUN_ID}", self.summary)
        self.assertIn(self.tree, self.summary)
        self.assertEqual(self.sleeps, [])

    def test_without_github_output_prints_the_result(self):
        del self.env["GITHUB_OUTPUT"]
        del self.env["GITHUB_STEP_SUMMARY"]
        self.routes_file.write_text(json.dumps(self.routes))
        buffer = StringIO()
        with redirect_stdout(buffer):
            ci_reuse.main(self.env, now=NOW, sleep=self.sleeps.append)
        self.assertIn("reuse=true", buffer.getvalue())
        self.assertIn(f"run-id={RUN_ID}", buffer.getvalue())


class Condition1Event(ReuseTest):
    def test_pull_request_event(self):
        self.env["EVENT"] = "pull_request"
        self.assert_full_run(1)

    def test_scheduled_event(self):
        self.env["EVENT"] = "schedule"
        self.assert_full_run(1)

    def test_forced_push(self):
        self.env["FORCED"] = "true"
        self.assert_full_run(1)

    def test_unknown_forced_flag(self):
        self.env["FORCED"] = ""
        self.assert_full_run(1)

    def test_second_attempt(self):
        self.env["RUN_ATTEMPT"] = "2"
        self.assert_full_run(1)


class Condition2Switch(ReuseTest):
    def test_switch_missing(self):
        del self.env["SWITCH"]
        self.assert_full_run(2)

    def test_switch_off(self):
        self.env["SWITCH"] = "off"
        self.assert_full_run(2)

    def test_switch_other_spelling(self):
        for value in ("ON", "On", "true", "1", " on", "on "):
            with self.subTest(value=value):
                self.env["SWITCH"] = value
                self.output.write_text("")
                self.summary_file.write_text("")
                self.assert_full_run(2)


class Condition3PullRequest(ReuseTest):
    def test_no_pull_request_after_three_attempts(self):
        self.routes[self.pulls_endpoint()] = [ok([])]
        self.assert_full_run(3)
        self.assertEqual(self.endpoint_calls(self.pulls_endpoint()), 3)
        self.assertEqual(self.sleeps, [10, 10])

    def test_pull_request_on_third_attempt(self):
        self.routes[self.pulls_endpoint()] = [ok([]), ok([]), ok([self.pr()])]
        self.assert_reuse()
        self.assertEqual(self.endpoint_calls(self.pulls_endpoint()), 3)
        self.assertEqual(self.sleeps, [10, 10])

    def test_non_empty_answer_is_not_asked_again(self):
        self.routes[self.pulls_endpoint()] = [ok([self.pr(merged_at=None)]), ok([self.pr()])]
        self.assert_full_run(3)
        self.assertEqual(self.endpoint_calls(self.pulls_endpoint()), 1)
        self.assertEqual(self.sleeps, [])

    def test_not_merged(self):
        self.routes[self.pulls_endpoint()] = [ok([self.pr(merged_at=None)])]
        self.assert_full_run(3)

    def test_other_merge_commit(self):
        # A direct push of a commit that is only part of a pull request.
        self.routes[self.pulls_endpoint()] = [ok([self.pr(merge_commit_sha="e" * 40)])]
        self.assert_full_run(3)

    def test_head_from_fork(self):
        pr = self.pr()
        pr["head"]["repo"] = {"full_name": FORK}
        self.routes[self.pulls_endpoint()] = [ok([pr])]
        self.assert_full_run(3)

    def test_head_repository_deleted(self):
        pr = self.pr()
        pr["head"]["repo"] = None
        self.routes[self.pulls_endpoint()] = [ok([pr])]
        self.assert_full_run(3)

    def test_base_in_other_repository(self):
        pr = self.pr()
        pr["base"]["repo"] = {"full_name": FORK}
        self.routes[self.pulls_endpoint()] = [ok([pr])]
        self.assert_full_run(3)

    def test_base_branch_does_not_matter(self):
        # The top layer of a stack has another pull request branch as base.
        pr = self.pr()
        pr["base"]["ref"] = "feature/lower-layer"
        self.routes[self.pulls_endpoint()] = [ok([pr])]
        self.assert_reuse()

    def test_matching_pull_request_among_others(self):
        other = self.pr(number=40, merge_commit_sha="e" * 40)
        self.routes[self.pulls_endpoint()] = [ok([other, self.pr()])]
        self.assert_reuse()

    def test_two_matching_pull_requests(self):
        self.routes[self.pulls_endpoint()] = [ok([self.pr(), self.pr(number=42)])]
        self.assert_full_run(3)

    def test_api_error(self):
        self.routes[self.pulls_endpoint()] = [failing()]
        self.assert_full_run(3)
        self.assertEqual(self.endpoint_calls(self.pulls_endpoint()), 1)

    def test_answer_without_json(self):
        self.routes[self.pulls_endpoint()] = [ok("<html>")]
        self.assert_full_run(3)

    def test_answer_of_wrong_shape(self):
        self.routes[self.pulls_endpoint()] = [ok({"message": "odd"})]
        self.assert_full_run(3)


class Condition4PullRequestRun(ReuseTest):
    def set_runs(self, *runs):
        self.routes[self.runs_endpoint(1)] = [
            ok({"total_count": len(runs), "workflow_runs": list(runs)})
        ]

    def test_no_run(self):
        self.set_runs()
        self.assert_full_run(4)

    def test_second_attempt_in_pull_request(self):
        self.set_runs(self.pr_run(run_attempt=2))
        self.assert_full_run(4)

    def test_failed_run(self):
        self.set_runs(self.pr_run(conclusion="failure"))
        self.assert_full_run(4)

    def test_cancelled_run(self):
        self.set_runs(self.pr_run(conclusion="cancelled"))
        self.assert_full_run(4)

    def test_run_still_in_progress(self):
        # Merged before the checks finished.
        self.set_runs(self.pr_run(status="in_progress", conclusion=None))
        self.assert_full_run(4)

    def test_other_event(self):
        self.set_runs(self.pr_run(event="pull_request_target"))
        self.assert_full_run(4)

    def test_other_head_commit(self):
        self.set_runs(self.pr_run(head_sha=OTHER_HEAD))
        self.assert_full_run(4)

    def test_run_from_fork(self):
        self.set_runs(self.pr_run(head_repository={"full_name": FORK}))
        self.assert_full_run(4)

    def test_run_without_head_repository(self):
        self.set_runs(self.pr_run(head_repository=None))
        self.assert_full_run(4)

    def test_run_names_the_pull_request(self):
        self.set_runs(self.pr_run(pull_requests=[{"number": PR_NUMBER}], head_branch="renamed"))
        self.assert_reuse()

    def test_run_names_only_other_pull_requests(self):
        self.set_runs(self.pr_run(pull_requests=[{"number": 40}]))
        self.assert_full_run(4)

    def test_merged_run_with_other_head_branch(self):
        self.set_runs(self.pr_run(head_branch="feature/other"))
        self.assert_full_run(4)

    def test_qualifying_run_on_second_page(self):
        # Runs from a fork with the same head commit: neither candidates nor doubts.
        fork = {"full_name": FORK}
        filler = [self.pr_run(id=1000 + i, head_repository=fork) for i in range(100)]
        self.routes[self.runs_endpoint(1)] = [ok({"total_count": 101, "workflow_runs": filler})]
        self.routes[self.runs_endpoint(2)] = [
            ok({"total_count": 101, "workflow_runs": [self.pr_run()]})
        ]
        self.assert_reuse()
        self.assertEqual(self.endpoint_calls(self.runs_endpoint(2)), 1)

    def test_last_page_ends_the_listing(self):
        self.assert_reuse()
        self.assertEqual(self.endpoint_calls(self.runs_endpoint(2)), 0)

    def test_api_error(self):
        self.routes[self.runs_endpoint(1)] = [failing()]
        self.assert_full_run(4)

    def test_workflow_of_the_caller(self):
        self.env["WORKFLOW_REF"] = f"{REPO}/.github/workflows/images.yml@refs/heads/main"
        self.env["ARTIFACTS"] = ""
        self.env["FULL_RUN_MAX_AGE_HOURS"] = ""
        self.routes[self.runs_endpoint(1, workflow="images.yml")] = self.routes.pop(
            self.runs_endpoint(1)
        )
        self.assert_reuse(conditions=5)
        self.assertNotIn("| 6.", self.summary)

    def test_unreadable_workflow_ref(self):
        self.env["WORKFLOW_REF"] = "something else"
        self.assert_full_run(4)


class Condition4OtherRunsForTheHead(ReuseTest):
    """A failed or repeated run for the same head commit voids a green one."""

    def set_runs(self, *runs):
        self.routes[self.runs_endpoint(1)] = [
            ok({"total_count": len(runs), "workflow_runs": list(runs)})
        ]

    def test_reopened_after_a_failed_run(self):
        self.set_runs(self.pr_run(), self.pr_run(id=RUN_ID - 1, conclusion="failure"))
        self.assert_full_run(4)
        self.assertIn(f"run {RUN_ID - 1} (failure, attempt 1)", self.summary)

    def test_reopened_after_a_cancelled_run(self):
        self.set_runs(self.pr_run(), self.pr_run(id=RUN_ID - 1, conclusion="cancelled"))
        self.assert_full_run(4)

    def test_other_run_green_only_after_a_re_run(self):
        self.set_runs(self.pr_run(), self.pr_run(id=RUN_ID - 1, run_attempt=2))
        self.assert_full_run(4)

    def test_doubt_on_a_later_page(self):
        fork = {"full_name": FORK}
        filler = [self.pr_run(id=1000 + i, head_repository=fork) for i in range(99)]
        self.routes[self.runs_endpoint(1)] = [
            ok({"total_count": 101, "workflow_runs": [self.pr_run(), *filler]})
        ]
        self.routes[self.runs_endpoint(2)] = [
            ok({"total_count": 101, "workflow_runs": [self.pr_run(id=5, conclusion="failure")]})
        ]
        self.assert_full_run(4)

    def test_failed_run_from_a_fork_does_not_count(self):
        fork = {"full_name": FORK}
        self.set_runs(
            self.pr_run(), self.pr_run(id=RUN_ID - 1, conclusion="failure", head_repository=fork)
        )
        self.assert_reuse()

    def test_run_still_in_progress_does_not_count(self):
        self.set_runs(
            self.pr_run(), self.pr_run(id=RUN_ID + 1, status="in_progress", conclusion=None)
        )
        self.assert_reuse()

    def test_second_green_run_for_the_head(self):
        self.set_runs(self.pr_run(id=RUN_ID + 1), self.pr_run())
        self.set_artifacts(RUN_ID + 1, ["tested-tree-" + self.tree, "coverage-reports"])
        self.set_jobs(RUN_ID + 1, self.green_jobs())
        outputs = self.check()
        self.assertEqual(outputs["reuse"], "true")
        self.assertEqual(outputs["run-id"], str(RUN_ID + 1))


class PageCap(ReuseTest):
    """A listing cut off at the page cap counts as doubt."""

    def test_runs_beyond_the_cap(self):
        fork = {"full_name": FORK}
        filler = [self.pr_run(id=1000 + i, head_repository=fork) for i in range(99)]
        self.routes[self.runs_endpoint(1)] = [
            ok({"total_count": 101, "workflow_runs": [self.pr_run(), *filler]})
        ]
        with mock.patch.object(ci_reuse, "MAX_PAGES", 1):
            self.assert_full_run(4)
        self.assertIn("more than 1 pages of runs", self.summary)

    def test_jobs_beyond_the_cap(self):
        jobs = [
            {"name": f"Tests / shard {i}", "status": "completed", "conclusion": "success"}
            for i in range(100)
        ]
        self.routes[self.jobs_endpoint(RUN_ID)] = [ok({"total_count": 101, "jobs": jobs})]
        with mock.patch.object(ci_reuse, "MAX_PAGES", 1):
            self.assert_full_run(5)
        self.assertIn("more than 1 pages of jobs", self.summary)

    def test_short_last_page_at_the_cap(self):
        with mock.patch.object(ci_reuse, "MAX_PAGES", 1):
            self.assert_reuse()


class Condition5Jobs(ReuseTest):
    def test_a_job_failed(self):
        jobs = self.green_jobs()
        jobs[0]["conclusion"] = "failure"
        self.set_jobs(RUN_ID, jobs)
        self.assert_full_run(5)
        self.assertIn("Tests / Go tests (handler, 1): failure", self.summary)

    def test_a_job_cancelled(self):
        jobs = self.green_jobs()
        jobs[1]["conclusion"] = "cancelled"
        self.set_jobs(RUN_ID, jobs)
        self.assert_full_run(5)

    def test_an_unlisted_job_skipped(self):
        # A build job skipped on the pull request by a wrong condition.
        jobs = self.green_jobs()
        jobs[0]["conclusion"] = "skipped"
        self.set_jobs(RUN_ID, jobs)
        self.assert_full_run(5)

    def test_without_the_list_the_reuse_job_counts(self):
        self.env["SKIPPABLE_JOBS"] = ""
        self.assert_full_run(5)
        self.assertIn(f"{REUSE_JOB}: skipped", self.summary)

    def test_a_listed_job_failed(self):
        jobs = self.green_jobs()
        jobs[3]["conclusion"] = "failure"
        self.set_jobs(RUN_ID, jobs)
        self.assert_full_run(5)

    def test_a_listed_job_succeeded(self):
        jobs = self.green_jobs()
        jobs[3]["conclusion"] = "success"
        self.set_jobs(RUN_ID, jobs)
        self.assert_reuse()

    def test_no_jobs(self):
        self.set_jobs(RUN_ID, [])
        self.assert_full_run(5)

    def test_failed_job_on_second_page(self):
        first = [
            {"name": f"Tests / shard {i}", "status": "completed", "conclusion": "success"}
            for i in range(100)
        ]
        second = [{"name": "Tests / last", "status": "completed", "conclusion": "failure"}]
        self.routes[self.jobs_endpoint(RUN_ID, 1)] = [ok({"total_count": 101, "jobs": first})]
        self.routes[self.jobs_endpoint(RUN_ID, 2)] = [ok({"total_count": 101, "jobs": second})]
        self.assert_full_run(5)

    def test_all_jobs_green_over_two_pages(self):
        first = [
            {"name": f"Tests / shard {i}", "status": "completed", "conclusion": "success"}
            for i in range(100)
        ]
        second = [{"name": "Tests / last", "status": "completed", "conclusion": "success"}]
        self.routes[self.jobs_endpoint(RUN_ID, 1)] = [ok({"total_count": 101, "jobs": first})]
        self.routes[self.jobs_endpoint(RUN_ID, 2)] = [ok({"total_count": 101, "jobs": second})]
        self.assert_reuse()

    def test_jobs_lookup_error(self):
        self.routes[self.jobs_endpoint(RUN_ID)] = [failing()]
        self.assert_full_run(5)

    def test_jobs_answer_of_wrong_shape(self):
        self.routes[self.jobs_endpoint(RUN_ID)] = [ok({"jobs": "none"})]
        self.assert_full_run(5)


class Condition5Artifacts(ReuseTest):
    def test_marker_missing(self):
        self.set_artifacts(RUN_ID, ["coverage-reports"])
        self.assert_full_run(5)

    def test_marker_expired(self):
        self.set_artifacts(RUN_ID, ["coverage-reports"], expired=["tested-tree-" + self.tree])
        self.assert_full_run(5)

    def test_marker_of_other_tree(self):
        # The pull request run tested another tree (merged while not up to date).
        self.set_artifacts(RUN_ID, ["tested-tree-" + "f" * 40, "coverage-reports"])
        self.assert_full_run(5)

    def test_coverage_missing(self):
        self.set_artifacts(RUN_ID, ["tested-tree-" + self.tree])
        self.assert_full_run(5)

    def test_coverage_expired(self):
        self.set_artifacts(RUN_ID, ["tested-tree-" + self.tree], expired=["coverage-reports"])
        self.assert_full_run(5)

    def test_coverage_not_required(self):
        self.env["ARTIFACTS"] = ""
        self.set_artifacts(RUN_ID, ["tested-tree-" + self.tree])
        self.assert_reuse()

    def test_later_candidate_holds_the_marker(self):
        older = self.pr_run(id=RUN_ID)
        newer = self.pr_run(id=RUN_ID + 1)
        self.routes[self.runs_endpoint(1)] = [
            ok({"total_count": 2, "workflow_runs": [newer, older]})
        ]
        self.set_artifacts(RUN_ID + 1, ["coverage-reports"])
        self.assert_reuse()

    def test_artifact_lookup_error(self):
        self.routes[self.artifacts_endpoint(RUN_ID, "tested-tree-" + self.tree)] = [failing()]
        self.assert_full_run(5)

    def test_commit_not_in_checkout(self):
        self.env["SHA"] = "a" * 40
        self.routes[f"repos/{REPO}/commits/{'a' * 40}/pulls?per_page=100"] = [
            ok([self.pr(merge_commit_sha="a" * 40)])
        ]
        self.assert_full_run(5)

    def test_not_a_commit_sha(self):
        self.env["SHA"] = "main"
        self.assert_full_run(5)


class Condition6FullRun(ReuseTest):
    def set_scheduled(self, *runs):
        self.fresh_scheduled = list(runs)
        self.set_fresh_runs()

    def test_no_scheduled_run(self):
        self.set_scheduled()
        self.assert_full_run(6)

    def test_newest_scheduled_run_failed(self):
        self.set_scheduled(self.scheduled_run(conclusion="failure"))
        self.assert_full_run(6)

    def test_newest_scheduled_run_cancelled(self):
        self.set_scheduled(self.scheduled_run(conclusion="cancelled"))
        self.assert_full_run(6)

    def test_scheduled_run_too_old(self):
        self.set_scheduled(self.scheduled_run(created_at="2030-01-08T11:59:59Z"))
        self.assert_full_run(6)

    def test_scheduled_run_exactly_48_hours_old(self):
        boundary = self.scheduled_run(created_at="2030-01-08T12:00:00Z")
        self.set_scheduled(boundary)
        self.set_commit_runs(boundary)
        self.assert_reuse()

    def test_scheduled_run_green_only_after_a_re_run(self):
        self.set_scheduled(self.scheduled_run(run_attempt=2))
        self.assert_full_run(6)
        self.assertIn("green only after a re-run", self.summary)

    def test_unreadable_start_time(self):
        self.set_scheduled(self.scheduled_run(created_at="yesterday"))
        self.assert_full_run(6)

    def test_api_error(self):
        for event in ("schedule", "workflow_dispatch"):
            with self.subTest(event=event):
                self.set_fresh_runs()
                self.routes[self.fresh_endpoint(event)] = [failing()]
                self.output.write_text("")
                self.summary_file.write_text("")
                self.assert_full_run(6)

    def test_invalid_age_limit(self):
        for value in ("two days", "nan", "inf", "0", "-5"):
            with self.subTest(value=value):
                self.env["FULL_RUN_MAX_AGE_HOURS"] = value
                self.output.write_text("")
                self.summary_file.write_text("")
                self.assert_full_run(6)

    def test_not_required(self):
        self.env["FULL_RUN_MAX_AGE_HOURS"] = ""
        self.set_scheduled()
        self.assert_reuse(conditions=5)
        self.assertNotIn("| 6.", self.summary)
        for event in ("schedule", "workflow_dispatch"):
            self.assertEqual(self.endpoint_calls(self.fresh_endpoint(event)), 0)

    # The freshness window is read per event, as one snapshot.

    def test_freshness_window_is_read_per_event(self):
        # Only these listings are routed: any other request for the window,
        # such as one for the runs of all events, would fail the check.
        self.assert_reuse()
        window = [call[-1] for call in self.calls if "created=" in call[-1]]
        self.assertEqual(
            window,
            [
                self.fresh_endpoint("schedule"),
                self.fresh_endpoint("workflow_dispatch"),
                self.fresh_endpoint("schedule"),
            ],
        )

    def scheduled_runs_change_while_read(self, *later):
        # The stand-in answers the second request for the listing with the
        # later state.
        pending = self.scheduled_run(id=9, status="in_progress", conclusion=None)
        self.set_commit_runs(self.scheduled_run(), pending)
        self.routes[self.fresh_endpoint()] = [
            ok({"total_count": 2, "workflow_runs": [self.scheduled_run(), pending]}),
            ok({"total_count": len(later), "workflow_runs": list(later)}),
        ]
        self.assert_full_run(6)
        self.assertIn("changed while the full runs were read", self.summary)

    def test_scheduled_run_completing_while_the_window_is_read(self):
        self.scheduled_runs_change_while_read(
            self.scheduled_run(), self.scheduled_run(id=9, conclusion="failure")
        )

    def test_scheduled_run_vanishing_while_the_window_is_read(self):
        self.scheduled_runs_change_while_read(self.scheduled_run())

    def test_scheduled_run_appearing_while_the_window_is_read(self):
        pending = self.scheduled_run(id=9, status="in_progress", conclusion=None)
        self.scheduled_runs_change_while_read(
            self.scheduled_run(),
            pending,
            self.scheduled_run(id=10, status="queued", conclusion=None),
        )

    def test_api_error_on_the_second_reading(self):
        self.routes[self.fresh_endpoint()].append(failing())
        self.assert_full_run(6)
        self.assertEqual(self.endpoint_calls(self.fresh_endpoint()), 2)
        self.assertEqual(self.endpoint_calls(self.commit_runs_endpoint()), 0)

    def test_run_of_another_event_in_an_event_listing(self):
        for event in ("push", "workflow_dispatch"):
            with self.subTest(event=event):
                self.set_scheduled(self.scheduled_run(), self.scheduled_run(id=9, event=event))
                self.output.write_text("")
                self.summary_file.write_text("")
                self.assert_full_run(6)
                self.assertIn("not a schedule run as requested", self.summary)

    # Manual full runs (workflow_dispatch) count like scheduled ones; the
    # newest completed run of either event decides.

    def set_manual(self, *runs):
        self.fresh_manual = list(runs)
        self.set_fresh_runs()

    def test_only_a_manual_run(self):
        self.set_scheduled()
        self.set_manual(self.manual_run())
        self.set_commit_runs(self.manual_run())
        self.assert_reuse()
        self.assertIn("workflow_dispatch run", self.summary)

    def test_neither_scheduled_nor_manual_run(self):
        self.set_scheduled()
        self.set_manual()
        self.assert_full_run(6)
        self.assertIn("no completed scheduled or manual run", self.summary)

    def test_newer_failed_manual_run_voids_older_scheduled_run(self):
        self.set_manual(self.manual_run(conclusion="failure", created_at="2030-01-10T08:00:00Z"))
        self.assert_full_run(6)

    def test_newer_scheduled_run_outweighs_older_failed_manual_run(self):
        self.set_manual(
            self.manual_run(
                conclusion="failure", created_at="2030-01-09T08:00:00Z", head_sha=OTHER_SHA
            )
        )
        self.assert_reuse()

    def test_running_manual_run_of_same_commit_does_not_void(self):
        pending = self.manual_run(status="in_progress", conclusion=None)
        self.set_manual(pending)
        self.set_commit_runs(self.scheduled_run(), pending)
        self.assert_reuse()

    def test_failed_push_run_of_same_commit_does_not_void(self):
        self.set_commit_runs(
            self.scheduled_run(), self.scheduled_run(id=10, event="push", conclusion="failure")
        )
        self.assert_reuse()

    def test_page_of_runs_without_a_completed_one(self):
        started = [
            self.scheduled_run(id=20 + i, status="in_progress", conclusion=None) for i in range(10)
        ]
        self.set_scheduled(*started)
        self.assert_full_run(6)
        self.assertIn("no completed scheduled or manual run", self.summary)

    def test_manual_run_green_only_after_a_re_run(self):
        self.set_scheduled()
        self.set_manual(self.manual_run(run_attempt=2))
        self.assert_full_run(6)
        self.assertIn("green only after a re-run", self.summary)

    def test_manual_run_too_old(self):
        self.set_scheduled()
        self.set_manual(self.manual_run(created_at="2030-01-08T11:59:59Z"))
        self.assert_full_run(6)
        self.assertIn("outside the requested freshness window", self.summary)

    def test_newer_green_manual_run_outweighs_older_failed_scheduled_run(self):
        self.set_scheduled(self.scheduled_run(conclusion="failure"))
        self.set_manual(self.manual_run(created_at="2030-01-10T08:00:00Z", head_sha=OTHER_SHA))
        self.set_commit_runs(
            self.manual_run(created_at="2030-01-10T08:00:00Z", head_sha=OTHER_SHA),
            sha=OTHER_SHA,
        )
        self.assert_reuse()

    def test_fresh_manual_run_bridges_a_too_old_scheduled_run(self):
        # No scheduled run falls inside the queried freshness window.
        self.set_scheduled()
        self.set_manual(self.manual_run(created_at="2030-01-10T08:00:00Z", head_sha=OTHER_SHA))
        self.set_commit_runs(
            self.manual_run(created_at="2030-01-10T08:00:00Z", head_sha=OTHER_SHA),
            sha=OTHER_SHA,
        )
        self.assert_reuse()

    def test_equal_start_times_the_failed_run_decides(self):
        self.set_manual(self.manual_run(conclusion="failure"))
        self.assert_full_run(6)
        self.set_scheduled(self.scheduled_run(conclusion="failure"))
        self.set_manual(self.manual_run())
        self.output.write_text("")
        self.summary_file.write_text("")
        self.assert_full_run(6)

    def test_new_manual_run_no_way_around_failed_run_of_same_commit(self):
        failed = self.scheduled_run(conclusion="failure")
        self.set_scheduled(failed)
        self.set_manual(self.manual_run(created_at="2030-01-10T08:00:00Z"))
        self.set_commit_runs(self.manual_run(), failed)
        self.assert_full_run(6)
        self.assertIn("voided by run 7", self.summary)

    def test_green_re_run_of_same_commit_voids(self):
        self.set_commit_runs(
            self.scheduled_run(),
            self.manual_run(run_attempt=2, created_at="2030-01-07T12:00:00Z"),
        )
        self.assert_full_run(6)
        self.assertIn("voided by run 8", self.summary)

    def test_run_being_re_run_hides_its_result(self):
        self.set_scheduled(
            self.scheduled_run(id=9, status="in_progress", conclusion=None, run_attempt=2),
            self.scheduled_run(),
        )
        self.assert_full_run(6)
        self.assertIn("is being re-run", self.summary)

    def test_run_just_started_is_passed_over(self):
        pending = self.scheduled_run(id=9, status="in_progress", conclusion=None)
        self.set_scheduled(pending, self.scheduled_run())
        self.set_commit_runs(pending, self.scheduled_run())
        self.assert_reuse()

    def test_commit_runs_api_error(self):
        self.routes[self.commit_runs_endpoint()] = [failing()]
        self.assert_full_run(6)

    # Incomplete or contradictory answers about full runs mean a full run.

    def test_chosen_run_missing_among_the_runs_of_its_commit(self):
        self.set_commit_runs()
        self.assert_full_run(6)
        self.assertIn("missing among the runs of its commit", self.summary)

    def test_chosen_run_reported_differently_for_its_commit(self):
        for changes in (
            {"conclusion": "failure"},
            {"run_attempt": 2},
            {"status": "in_progress", "conclusion": None},
            {"event": "workflow_dispatch"},
        ):
            with self.subTest(changes=changes):
                self.set_commit_runs(self.scheduled_run(**changes))
                self.output.write_text("")
                self.summary_file.write_text("")
                self.assert_full_run(6)

    def test_inconsistent_chosen_run(self):
        for changes in (
            {"conclusion": None},
            {"conclusion": ""},
            {"status": None},
            {"status": "unknown"},
            {"run_attempt": None},
            {"run_attempt": "1"},
            {"run_attempt": True},
            {"run_attempt": 0},
            {"id": None},
            {"event": "push"},
            {"head_branch": "feature/topic"},
            {"head_branch": None},
        ):
            with self.subTest(changes=changes):
                run = self.scheduled_run(**changes)
                self.set_scheduled(run)
                self.set_commit_runs(run)
                self.output.write_text("")
                self.summary_file.write_text("")
                self.assert_full_run(6)

    def test_pending_run_with_a_conclusion(self):
        self.set_scheduled(
            self.scheduled_run(id=9, status="in_progress", conclusion="failure"),
            self.scheduled_run(),
        )
        self.assert_full_run(6)

    def test_inconsistent_run_among_the_runs_of_its_commit(self):
        for changes in (
            {"head_sha": OTHER_SHA},
            {"head_branch": "feature/topic"},
            {"status": "completed", "conclusion": None},
            {"status": "in_progress", "conclusion": "success"},
            {"run_attempt": None},
        ):
            with self.subTest(changes=changes):
                other = self.manual_run(**changes)
                self.set_commit_runs(self.scheduled_run(), other)
                self.output.write_text("")
                self.summary_file.write_text("")
                self.assert_full_run(6)

    def test_unexpected_entry_among_the_runs_of_its_commit(self):
        self.set_commit_runs(self.scheduled_run(), "run")
        self.assert_full_run(6)

    def test_full_run_without_commit(self):
        self.set_scheduled(self.scheduled_run(head_sha=None))
        self.assert_full_run(6)

    def test_manual_run_unreadable_start_time(self):
        self.set_manual(self.manual_run(created_at="yesterday"))
        self.assert_full_run(6)


class Robustness(ReuseTest):
    def test_gh_missing(self):
        # Only git on the PATH: it is needed for the tree.
        git = shutil.which("git")
        self.assertIsNotNone(git)
        os.symlink(git, self.tmp / "git")
        self.env["PATH"] = str(self.tmp)
        self.assert_full_run(3)

    def test_unexpected_failure_still_writes_outputs(self):
        original = ci_reuse.evaluate

        def broken(*args, **kwargs):
            raise RuntimeError("boom")

        ci_reuse.evaluate = broken
        self.addCleanup(setattr, ci_reuse, "evaluate", original)
        self.routes_file.write_text(json.dumps(self.routes))
        with redirect_stdout(StringIO()):
            self.assertEqual(ci_reuse.main(self.env, now=NOW, sleep=self.sleeps.append), 0)
        self.assertIn("reuse=false", self.output.read_text())

    def test_time_budget_used_up(self):
        ticks = iter([0.0] + [10_000.0] * 50)
        self.routes_file.write_text(json.dumps(self.routes))
        with redirect_stdout(StringIO()):
            ci_reuse.main(self.env, now=NOW, sleep=self.sleeps.append, clock=lambda: next(ticks))
        self.assertIn("reuse=false", self.output.read_text())
        self.assertIn("time budget", self.summary_file.read_text())
        self.assertEqual(self.log.read_text(), "", "no call after the budget is used up")

    def test_call_timeout_within_the_budget(self):
        # The structure test ties the budget to the reuse jobs' timeout-minutes.
        self.assertLessEqual(ci_reuse.GH_TIMEOUT_SECONDS, ci_reuse.DEADLINE_SECONDS)

    def test_every_call_is_a_get(self):
        self.assert_reuse()
        self.assertTrue(self.calls)


if __name__ == "__main__":
    main()

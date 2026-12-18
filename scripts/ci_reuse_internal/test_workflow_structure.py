"""Structure test for the workflow files.

A job that needs a job which can be skipped by design (`reuse` in the
workflows that reuse a pull request run, `scope` in the race detector
workflow) must carry its own `if` with a status function (always(),
cancelled() including !cancelled(), or failure()). Without one, GitHub
adds success(), which is false as soon as any job in the needs chain was
skipped, so the job would be skipped too, silently: a plain
`if: github.event_name != 'schedule'` is not enough. The rule holds for
every job that depends on such a job directly or through other jobs. A job
that must run only after the skippable job succeeded is listed in
REQUIRE_SKIPPABLE_SUCCESS with its reason. An if that still names
success() or needs.<skippable job>.result is skipped with the job as well
and is reported, even next to a status function.

The reuse job passes the action .github/actions/ci-reuse a list of jobs
that may be skipped in the pull request run (`skippable-jobs`). Each entry
must be the name of a job in the same file, the reuse job must list itself,
and every other listed job needs an if that is false on pull requests (a
top-level && term such as github.event_name == 'schedule'), so the list
cannot vouch for a build or test job that was skipped by mistake. The reuse
job's timeout must leave room for the action's time budget.

EXPECTED_SKIPPABLE names the skippable jobs each workflow must contain, so
a renamed job cannot make the rule pass without checking anything.

The workflow files are read without a YAML library (none is available
everywhere these tests run): a small reader that only follows the
`jobs:` block, the job keys and their `name:`, `needs:`, `if:` and
`timeout-minutes:` entries, plus the use of the reuse action and its
`skippable-jobs:` list, by indentation. It refuses what it does not understand, and every name in a
`needs` must be a job of the same file, so a misread fails loudly. The
reader has its own tests against a fixture below.
"""

import re
import sys
from copy import deepcopy
from functools import cache
from pathlib import Path
from unittest import TestCase, main

REPO_ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = REPO_ROOT / ".github" / "workflows"
REUSE_ACTION = "./.github/actions/ci-reuse"
sys.path.insert(0, str(REPO_ROOT / ".github" / "actions" / "ci-reuse"))

import ci_reuse  # noqa: E402

SKIPPABLE = ("reuse", "scope")
STATUS_FUNCTION = re.compile(r"\b(always|cancelled|failure)\s*\(\s*\)")
SUCCESS_GATE = re.compile(r"\bsuccess\s*\(\s*\)|\bneeds\.(" + "|".join(SKIPPABLE) + r")\.result\b")
# Top-level && terms that are false on pull requests.
FALSE_ON_PULL_REQUEST = re.compile(
    r"github\.event_name\s*==\s*'(schedule|push)'"
    r"|needs\.reuse\.outputs\.reuse\s*==\s*'true'"
)
# Seconds a reuse job needs besides the action's calls (runner, checkout).
REUSE_JOB_OVERHEAD_SECONDS = 60

# (workflow file, skippable job) that must exist.
EXPECTED_SKIPPABLE = [
    ("tests.yml", "reuse"),
    ("images.yml", "reuse"),
    ("go-analysis.yml", "reuse"),
    ("go-race.yml", "scope"),
]

# (workflow file, job): reason why the job may require the skippable job's success.
REQUIRE_SKIPPABLE_SUCCESS = {
    ("tests.yml", "coverage-reuse"): "reports the coverage of the reused run, so only with reuse",
}

KEY = re.compile(r"(?P<key>[A-Za-z0-9_][A-Za-z0-9_-]*)\s*:(?P<rest>.*)$")
NAME = re.compile(r"[A-Za-z_][A-Za-z0-9_-]*")


class WorkflowReadError(Exception):
    pass


def strip_comment(text):
    """Remove a trailing comment outside quotes."""
    quote = None
    for i, char in enumerate(text):
        if quote:
            if char == quote:
                quote = None
        elif char in "'\"":
            quote = char
        elif char == "#" and (i == 0 or text[i - 1].isspace()):
            return text[:i].rstrip()
    return text.rstrip()


def plain(value):
    value = value.strip()
    if len(value) >= 2 and value[0] == value[-1] and value[0] in "'\"":
        value = value[1:-1]
    return value


def unquote(value, where):
    value = plain(value)
    if not NAME.fullmatch(value):
        raise WorkflowReadError(f"{where}: unexpected job name {value!r} in needs")
    return value


def read_jobs(text, source="workflow"):
    """{job: {"needs", "if", "name", "timeout", "reuse_action", "skippable_jobs"}}."""
    lines = text.splitlines()
    jobs = {}
    in_jobs = False
    job_indent = prop_indent = None
    job = None
    pending_needs = None  # job name while reading a block list under needs:
    pending_if = None  # job name while reading a block scalar under if:
    list_indent = None  # indentation of skippable-jobs: while reading its lines

    for number, raw in enumerate(lines, 1):
        where = f"{source}:{number}"
        if "\t" in raw[: len(raw) - len(raw.lstrip())]:
            raise WorkflowReadError(f"{where}: tab in the indentation")
        if list_indent is not None:
            if not raw.strip():
                continue
            if len(raw) - len(raw.lstrip()) > list_indent:
                jobs[job]["skippable_jobs"].append(raw.strip())
                continue
            list_indent = None
        content = strip_comment(raw)
        if not content.strip():
            continue
        indent = len(content) - len(content.lstrip())
        body = content.strip()

        if indent == 0:
            pending_needs = pending_if = None
            in_jobs = body == "jobs:"
            if not in_jobs and body.startswith("jobs:"):
                raise WorkflowReadError(f"{where}: write `jobs:` as a block mapping")
            job = None
            continue
        if not in_jobs:
            continue

        if job_indent is None:
            job_indent = indent
        if indent < job_indent:
            raise WorkflowReadError(f"{where}: unexpected indentation in jobs")
        if indent == job_indent:
            pending_needs = pending_if = None
            match = KEY.fullmatch(body)
            if not match or match["rest"].strip():
                raise WorkflowReadError(f"{where}: expected a job key, got {body!r}")
            job = match["key"]
            if job in jobs:
                raise WorkflowReadError(f"{where}: job {job} defined twice")
            jobs[job] = {
                "needs": [],
                "if": None,
                "name": None,
                "timeout": None,
                "reuse_action": False,
                "skippable_jobs": None,
            }
            prop_indent = None
            continue

        if job is None:
            raise WorkflowReadError(f"{where}: content before the first job")
        if prop_indent is None:
            prop_indent = indent
        if pending_needs is not None:
            if indent > prop_indent and body.startswith("-"):
                jobs[job]["needs"].append(unquote(body[1:], where))
                continue
            if indent > prop_indent:
                raise WorkflowReadError(f"{where}: unexpected entry under needs")
            pending_needs = None
        if pending_if is not None:
            if indent > prop_indent:
                jobs[job]["if"] = (jobs[job]["if"] + " " + body).strip()
                continue
            if not jobs[job]["if"]:
                raise WorkflowReadError(f"{where}: empty if in job {job}")
            pending_if = None
        if indent != prop_indent:
            # Deeper content: steps, strategy, scripts and the like. Only the
            # reuse action and its list matter here.
            step = body[1:].strip() if body.startswith("-") else body
            if re.fullmatch(r"uses:\s*" + re.escape(REUSE_ACTION), step):
                jobs[job]["reuse_action"] = True
            match = re.fullmatch(r"skippable-jobs:\s*(?P<rest>.*)", step)
            if match:
                if match["rest"] not in ("|", "|-"):
                    raise WorkflowReadError(f"{where}: write skippable-jobs as a | block")
                if jobs[job]["skippable_jobs"] is not None:
                    raise WorkflowReadError(f"{where}: second skippable-jobs in job {job}")
                jobs[job]["skippable_jobs"] = []
                list_indent = indent
            continue
        if body.startswith("-"):
            raise WorkflowReadError(f"{where}: a list directly under job {job}")
        match = KEY.fullmatch(body)
        if not match:
            raise WorkflowReadError(f"{where}: expected a key of job {job}, got {body!r}")
        key, rest = match["key"], match["rest"].strip()
        if key == "if":
            if rest in ("|", ">", "|-", ">-", "|+", ">+"):
                jobs[job]["if"] = ""
                pending_if = job
            elif not rest:
                raise WorkflowReadError(f"{where}: empty if in job {job}")
            else:
                jobs[job]["if"] = rest
        elif key == "name":
            jobs[job]["name"] = plain(rest)
        elif key == "timeout-minutes":
            jobs[job]["timeout"] = int(rest) if rest.isdigit() else rest
        elif key == "needs":
            if not rest:
                pending_needs = job
            elif rest.startswith("["):
                if not rest.endswith("]"):
                    raise WorkflowReadError(f"{where}: needs list over several lines")
                inner = rest[1:-1].strip()
                if inner:
                    jobs[job]["needs"].extend(unquote(part, where) for part in inner.split(","))
            else:
                jobs[job]["needs"].append(unquote(rest, where))

    if pending_if is not None and not jobs[pending_if]["if"]:
        raise WorkflowReadError(f"{source}: empty if in job {pending_if}")
    if not jobs:
        raise WorkflowReadError(f"{source}: no jobs found")
    for name, job_data in jobs.items():
        for needed in job_data["needs"]:
            if needed not in jobs:
                raise WorkflowReadError(f"{source}: job {name} needs unknown job {needed}")
    return jobs


def dependents(jobs, skippable=SKIPPABLE):
    """Jobs that depend on a skippable job, directly or through other jobs."""
    depends = {}

    def reaches(name, trail=()):
        if name in depends:
            return depends[name]
        if name in trail:
            raise WorkflowReadError(f"needs cycle through {name}")
        result = any(
            needed in skippable or reaches(needed, trail + (name,))
            for needed in jobs[name]["needs"]
        )
        depends[name] = result
        return result

    return sorted(name for name in jobs if reaches(name))


def unguarded_dependents(jobs, skippable=SKIPPABLE, may_require_success=()):
    """Dependents whose if is missing or would still be skipped with the job.

    A job in may_require_success needs an if, but no status function.
    """
    found = []
    for name in dependents(jobs, skippable):
        condition = jobs[name]["if"]
        if not condition:
            found.append(f"{name}: no if")
        elif name in may_require_success:
            continue
        elif not STATUS_FUNCTION.search(condition):
            found.append(f"{name}: if without always(), cancelled() or failure()")
        elif SUCCESS_GATE.search(condition):
            found.append(f"{name}: if still requires the success of a skippable job")
    return found


def top_level_terms(condition, operator):
    """Split an expression at operator outside parentheses and quotes."""
    condition = condition.strip()
    if condition.startswith("${{") and condition.endswith("}}"):
        condition = condition[3:-2].strip()
    terms, depth, quote, start, i = [], 0, None, 0, 0
    while i < len(condition):
        char = condition[i]
        if quote:
            if char == quote:
                quote = None
        elif char == "'":
            quote = char
        elif char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
        elif depth == 0 and condition.startswith(operator, i):
            terms.append(condition[start:i].strip())
            i += len(operator)
            start = i
            continue
        i += 1
    terms.append(condition[start:].strip())
    return terms


def false_on_pull_request(condition):
    """True if the if has a top-level && term that is false on pull requests."""
    if not condition or len(top_level_terms(condition, "||")) > 1:
        return False
    return any(FALSE_ON_PULL_REQUEST.fullmatch(t) for t in top_level_terms(condition, "&&"))


def skippable_list_problems(jobs):
    """Problems with the skippable-jobs lists of the reuse action."""
    names = {data["name"] or key: key for key, data in jobs.items()}
    found = []
    for key, data in jobs.items():
        listed = data["skippable_jobs"]
        if listed is None:
            if data["reuse_action"]:
                found.append(f"{key}: calls the reuse action without skippable-jobs")
            continue
        own = data["name"] or key
        if own not in listed:
            found.append(f"{key}: its own name {own!r} is not in skippable-jobs")
        for entry in listed:
            if entry not in names:
                found.append(f"{key}: {entry!r} is no job name in this file")
            elif entry != own and not false_on_pull_request(jobs[names[entry]]["if"]):
                found.append(f"{key}: {entry!r} may run on pull requests")
    return found


FIXTURE = """\
name: Fixture
on:
  push:
jobs:
  reuse:
    name: "Fixture / reuse"
    if: github.event_name == 'push'
    runs-on: ubuntu-latest
    timeout-minutes: 5
    steps:
      - run: |
          echo "needs: [nothing]"
          if: not a key
      - uses: ./.github/actions/ci-reuse
        with:
          skippable-jobs: |
            Fixture / reuse
            Report

            after-success
            Reprot
            Direct guarded
            Event only
            Either
          other-input: x
  direct-guarded:  # a comment
    name: Direct guarded
    needs: [reuse, "other"]
    if: ${{ !cancelled() }}
    runs-on: ubuntu-latest
  direct-bare:
    needs: reuse
    runs-on: ubuntu-latest
    steps:
      - if: always()
        run: echo step-level if does not count
  block-list:
    needs:
      - 'reuse'
    if: >-
      ${{ github.event_name != 'schedule'
      && always() }}
    runs-on: ubuntu-latest
  transitive-bare:
    needs: [direct-guarded]
    runs-on: ubuntu-latest
    strategy:
      matrix:
        if: [1]
  event-only:
    name: Event only
    needs: [reuse]
    if: ${{ github.event_name != 'schedule' }}
    runs-on: ubuntu-latest
  explicit-success:
    needs: [reuse]
    if: success() && github.event_name == 'push'
    runs-on: ubuntu-latest
  report:
    name: Report
    needs: [direct-guarded]
    if: ${{ failure() && github.event_name == 'schedule' }}
    runs-on: ubuntu-latest
  after-success:
    needs: [reuse]
    if: needs.reuse.outputs.reuse == 'true'
    runs-on: ubuntu-latest
  guarded-success:
    needs: [reuse]
    if: ${{ !cancelled() && success() }}
    runs-on: ubuntu-latest
  guarded-result:
    needs: [reuse]
    if: ${{ !cancelled() && needs.reuse.result == 'success' }}
    runs-on: ubuntu-latest
  either:
    name: Either
    if: ${{ github.event_name == 'schedule' || always() }}
    runs-on: ubuntu-latest
  other:
    runs-on: ubuntu-latest
  unrelated:
    needs: [other]
    runs-on: ubuntu-latest
  scoped:
    needs: [scope]
    if: always()
    runs-on: ubuntu-latest
  scope:
    runs-on: ubuntu-latest
"""


class ReaderTest(TestCase):
    def test_fixture(self):
        jobs = read_jobs(FIXTURE, "fixture")
        self.assertEqual(
            {name: (data["needs"], data["if"]) for name, data in jobs.items()},
            {
                "reuse": ([], "github.event_name == 'push'"),
                "direct-guarded": (["reuse", "other"], "${{ !cancelled() }}"),
                "direct-bare": (["reuse"], None),
                "block-list": (["reuse"], "${{ github.event_name != 'schedule' && always() }}"),
                "transitive-bare": (["direct-guarded"], None),
                "event-only": (["reuse"], "${{ github.event_name != 'schedule' }}"),
                "explicit-success": (["reuse"], "success() && github.event_name == 'push'"),
                "report": (
                    ["direct-guarded"],
                    "${{ failure() && github.event_name == 'schedule' }}",
                ),
                "after-success": (["reuse"], "needs.reuse.outputs.reuse == 'true'"),
                "guarded-success": (["reuse"], "${{ !cancelled() && success() }}"),
                "guarded-result": (
                    ["reuse"],
                    "${{ !cancelled() && needs.reuse.result == 'success' }}",
                ),
                "either": ([], "${{ github.event_name == 'schedule' || always() }}"),
                "other": ([], None),
                "unrelated": (["other"], None),
                "scoped": (["scope"], "always()"),
                "scope": ([], None),
            },
        )

    def test_rule_on_the_fixture(self):
        jobs = read_jobs(FIXTURE, "fixture")
        self.assertEqual(
            unguarded_dependents(jobs),
            [
                "after-success: if without always(), cancelled() or failure()",
                "direct-bare: no if",
                "event-only: if without always(), cancelled() or failure()",
                "explicit-success: if without always(), cancelled() or failure()",
                "guarded-result: if still requires the success of a skippable job",
                "guarded-success: if still requires the success of a skippable job",
                "transitive-bare: no if",
            ],
        )

    def test_reuse_action_fields(self):
        jobs = read_jobs(FIXTURE, "fixture")
        reuse = jobs["reuse"]
        self.assertEqual(reuse["name"], "Fixture / reuse")
        self.assertEqual(reuse["timeout"], 5)
        self.assertTrue(reuse["reuse_action"])
        self.assertEqual(
            reuse["skippable_jobs"],
            [
                "Fixture / reuse",
                "Report",
                "after-success",
                "Reprot",
                "Direct guarded",
                "Event only",
                "Either",
            ],
        )
        self.assertIsNone(jobs["other"]["skippable_jobs"])
        self.assertFalse(jobs["other"]["reuse_action"])

    def test_skippable_list_on_the_fixture(self):
        jobs = read_jobs(FIXTURE, "fixture")
        self.assertEqual(
            skippable_list_problems(jobs),
            [
                "reuse: 'Reprot' is no job name in this file",
                "reuse: 'Direct guarded' may run on pull requests",
                "reuse: 'Event only' may run on pull requests",
                "reuse: 'Either' may run on pull requests",
            ],
        )

    def test_skippable_list_needs_the_own_name(self):
        text = FIXTURE.replace("            Fixture / reuse\n", "")
        found = skippable_list_problems(read_jobs(text, "fixture"))
        self.assertIn("reuse: its own name 'Fixture / reuse' is not in skippable-jobs", found)

    def test_reuse_action_without_list(self):
        text = "jobs:\n  a:\n    steps:\n      - uses: ./.github/actions/ci-reuse\n"
        self.assertEqual(
            skippable_list_problems(read_jobs(text, "x")),
            ["a: calls the reuse action without skippable-jobs"],
        )

    def test_folded_list_fails(self):
        with self.assertRaises(WorkflowReadError):
            read_jobs("jobs:\n  a:\n    with:\n      skippable-jobs: >\n        b\n", "x")

    def test_terms_respect_parentheses_and_quotes(self):
        condition = "${{ a == 'x && y' && (b || c) }}"
        self.assertEqual(top_level_terms(condition, "&&"), ["a == 'x && y'", "(b || c)"])
        self.assertEqual(top_level_terms(condition, "||"), ["a == 'x && y' && (b || c)"])

    def test_listed_job_may_require_success(self):
        jobs = read_jobs(FIXTURE, "fixture")
        found = unguarded_dependents(jobs, may_require_success={"after-success", "direct-bare"})
        self.assertNotIn("after-success: if without always(), cancelled() or failure()", found)
        # Listed or not, a job needs an if.
        self.assertIn("direct-bare: no if", found)

    def test_unknown_needed_job_fails(self):
        with self.assertRaises(WorkflowReadError):
            read_jobs("jobs:\n  a:\n    needs: [b]\n", "x")

    def test_needs_over_several_lines_fails(self):
        with self.assertRaises(WorkflowReadError):
            read_jobs("jobs:\n  a:\n    needs: [b,\n      c]\n  b:\n    x: 1\n", "x")

    def test_flow_mapping_jobs_fail(self):
        with self.assertRaises(WorkflowReadError):
            read_jobs("jobs: {a: {}}\n", "x")

    def test_no_jobs_fails(self):
        with self.assertRaises(WorkflowReadError):
            read_jobs("name: x\non: push\n", "x")

    def test_empty_if_fails(self):
        with self.assertRaises(WorkflowReadError):
            read_jobs("jobs:\n  a:\n    if:\n    runs-on: x\n", "x")

    def test_empty_block_if_fails(self):
        with self.assertRaises(WorkflowReadError):
            read_jobs("jobs:\n  a:\n    if: >-\n    runs-on: x\n", "x")

    def test_cycle_fails(self):
        jobs = read_jobs("jobs:\n  a:\n    needs: [b]\n  b:\n    needs: [a]\n", "x")
        with self.assertRaises(WorkflowReadError):
            unguarded_dependents(jobs)


@cache
def read_workflows():
    return {
        path.name: read_jobs(path.read_text(encoding="utf-8"), path.name)
        for path in sorted(WORKFLOWS.glob("*.y*ml"))
    }


def workflow_jobs():
    """The jobs of every workflow file, read once; each caller gets its own copy."""
    return deepcopy(read_workflows())


class WorkflowStructureTest(TestCase):
    def test_workflows_are_found(self):
        self.assertGreater(len(workflow_jobs()), 5)

    def test_expected_skippable_jobs_exist(self):
        workflows = workflow_jobs()
        for workflow, job in EXPECTED_SKIPPABLE:
            with self.subTest(workflow=workflow, job=job):
                self.assertIn(job, SKIPPABLE)
                self.assertIn(workflow, workflows)
                self.assertIn(job, workflows[workflow])

    def test_allow_list_is_current(self):
        workflows = workflow_jobs()
        for (workflow, job), reason in REQUIRE_SKIPPABLE_SUCCESS.items():
            with self.subTest(workflow=workflow, job=job):
                self.assertTrue(reason.strip(), "give the reason")
                self.assertIn(workflow, workflows)
                self.assertIn(job, dependents(workflows[workflow]))

    def test_expected_reuse_jobs_call_the_action(self):
        workflows = workflow_jobs()
        for workflow, job in EXPECTED_SKIPPABLE:
            if job != "reuse":
                continue
            with self.subTest(workflow=workflow):
                self.assertTrue(workflows[workflow][job]["reuse_action"])

    def test_skippable_lists_name_only_jobs_skipped_on_pull_requests(self):
        for name, jobs in workflow_jobs().items():
            with self.subTest(workflow=name):
                self.assertEqual(skippable_list_problems(jobs), [])

    def test_reuse_jobs_outlast_the_time_budget(self):
        budget = ci_reuse.DEADLINE_SECONDS + ci_reuse.GH_TIMEOUT_SECONDS
        for name, jobs in workflow_jobs().items():
            for key, data in jobs.items():
                if not data["reuse_action"]:
                    continue
                with self.subTest(workflow=name, job=key):
                    self.assertIsInstance(data["timeout"], int, "set timeout-minutes")
                    self.assertGreaterEqual(
                        data["timeout"] * 60, budget + REUSE_JOB_OVERHEAD_SECONDS
                    )

    def test_dependents_of_skippable_jobs_have_their_own_if(self):
        for name, jobs in workflow_jobs().items():
            with self.subTest(workflow=name):
                allowed = {job for (wf, job) in REQUIRE_SKIPPABLE_SUCCESS if wf == name}
                found = unguarded_dependents(jobs, may_require_success=allowed)
                self.assertEqual(
                    found,
                    [],
                    f"{name}: these jobs depend on {' or '.join(SKIPPABLE)} and would be "
                    "skipped with it",
                )


if __name__ == "__main__":
    main()

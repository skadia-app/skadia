"""Offline tests for scripts/version_watch.py."""

import contextlib
import io
import json
import socket
import sys
import tempfile
import urllib.error
import urllib.request
from pathlib import Path
from unittest import TestCase, addModuleCleanup, main, mock

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO_ROOT / "scripts"))

import version_watch as watch  # noqa: E402


class NetworkAccess(BaseException):
    """Not an Exception, so run_checks cannot turn it into a failure row."""


def setUpModule():
    """No test may reach the network; every lookup goes through FakeNet."""

    def refuse(*args, **kwargs):
        raise NetworkAccess("test tried to use the network")

    targets = (
        *((socket.socket, n) for n in ("connect", "connect_ex", "send", "sendall", "sendto")),
        *((socket, n) for n in ("getaddrinfo", "create_connection", "gethostbyname")),
    )
    for target, name in targets:
        patcher = mock.patch.object(target, name, refuse)
        patcher.start()
        addModuleCleanup(patcher.stop)


SHA_PINNED = "a" * 40
SHA_NEXT = "b" * 40
DIGEST = "sha256:" + "1" * 64
INDEX = "https://download.example.test/whl/cpu"
ISSUES = "https://api.github.com/repos/o/r/issues"
ISSUE_LIST = ISSUES + "?state=all&creator=github-actions%5Bbot%5D&per_page=100&page=1"

DOCKERFILE = f"""\
FROM python:3.13-slim@{DIGEST}
ARG TORCH_PACKAGE="torch==2.10.0+cpu"
ARG TORCH_INDEX_URL="{INDEX}"
"""

REQUIREMENTS = f"""\
scikit-learn>=1.7.2,<1.8
httpx==0.29.0
torch>=2.10,<2.11
transformers>=5.0.0,<6.0.0
# a comment
granite-tsfm @ git+https://github.com/example/granite.git@{SHA_PINNED}
"""

DEPENDABOT = """\
updates:
  - package-ecosystem: pip
    directory: /services/ml
    ignore:
      # a comment
      - dependency-name: torch
        versions: [">=2.11"]
      - dependency-name: transformers
        versions: [">=6"]
      - dependency-name: scikit-learn
        versions: [">=1.8"]
  - package-ecosystem: docker-compose
    directory: /
    ignore:
      - dependency-name: nats
        update-types: [version-update:semver-major]
"""


def compose(nats="nats:2-alpine"):
    return f"""\
services:
  nats:
    image: {nats}
  garage:
    image: dxflrs/garage:v2.6.0@{DIGEST}
  ml:
    build:
      args:
        TORCH_PACKAGE: ${{ML_TORCH_PACKAGE:-torch==2.10.0+cpu}}
volumes:
  data:
"""


DEPENDABOT_ML_NAMES = ["torch", "transformers", "scikit-learn"]


def pyproject(python, torch):
    return f"""\
[project]
requires-python = "{python}"
dependencies = [
    "transformers[torch]>=4.57.6,<6",
    "torch{torch}",
    "scikit-learn<1.8",
]
"""


def wheel_index(*wheels):
    return "".join(
        f'<a href="x">torch-{version}+cpu-cp{tag}-cp{tag}-manylinux_2_28_x86_64.whl</a>\n'
        for version, tag in wheels
    )


WHEELS = wheel_index(
    ("2.10.0", "313"),
    ("2.10.0", "314"),
    ("2.11.0", "313"),
    ("2.11.0", "314"),
    ("2.15.0", "313"),
    ("2.15.0", "315"),
)


class UnexpectedRequest(BaseException):
    """Not an Exception, so run_checks cannot turn it into a failure row."""


class FakeNet(watch.Net):
    """Answers from a URL table; an unknown URL is a test error."""

    def __init__(self, answers, write_status=None):
        super().__init__(github_token="token")
        self.answers = answers
        self.sent = []
        self.write_status = write_status or {}

    def request(self, url, headers=None, auth=None, method="GET", body=None):
        if method != "GET":
            self.sent.append((method, url, json.loads(body)))
            default = 201 if method == "POST" else 200
            return self.write_status.get(method, default), {}, b'{"number": 7}'
        if "/token?" in url:
            return 200, {}, b'{"token": "t"}'
        if url not in self.answers:
            raise UnexpectedRequest(f"unexpected request: {url}")
        answer = self.answers[url]
        status, answer = answer if isinstance(answer, tuple) else (200, answer)
        if not isinstance(answer, str):
            answer = json.dumps(answer)
        return status, {}, answer.encode()


def tags_url(name, registry="registry-1.docker.io"):
    return f"https://{registry}/v2/{name}/tags/list?n=1000"


PINNED = ("v1.0", SHA_PINNED, ">=3.11,<3.14", ">=2.10,<2.12")


def python_answers(latest=PINNED, pinned=PINNED):
    raw = "https://raw.githubusercontent.com/example/granite/{}/pyproject.toml"
    api = "https://api.github.com/repos/example/granite/"
    return {
        tags_url("library/python"): {
            "tags": ["3.12-slim", "3.13-slim", "3.14-slim", "3.15-slim", "3.16.0a1-slim"]
        },
        INDEX + "/torch/": WHEELS,
        "https://pypi.org/pypi/scikit-learn/json": {
            "releases": {
                "1.7.2": [
                    {"filename": f"scikit_learn-1.7.2-cp{tag}-cp{tag}-manylinux_2_17_x86_64.whl"}
                    for tag in ("313", "314")
                ],
                "1.8.0": [{"filename": "scikit_learn-1.8.0-cp315-cp315-manylinux_2_17_x86_64.whl"}],
            }
        },
        api + "releases/latest": {"tag_name": latest[0]},
        api + f"commits/{latest[0]}": {"sha": latest[1]},
        api + f"compare/{latest[1]}...{pinned[1]}": {"status": "behind"},
        api + "tags?per_page=100&page=1": [{"name": pinned[0], "commit": {"sha": pinned[1]}}],
        raw.format(pinned[1]): pyproject(pinned[2], pinned[3]),
        raw.format(latest[1]): pyproject(latest[2], latest[3]),
    }


class RepoCase(TestCase):
    def repo(self, files):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        for path, text in files.items():
            target = Path(directory.name, path)
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(text, encoding="utf-8")
        return watch.Repo(directory.name, files)

    def ml_files(self):
        return {
            watch.ML_DOCKERFILE: DOCKERFILE,
            watch.ML_REQUIREMENTS: REQUIREMENTS,
            watch.DEPENDABOT_FILE: DEPENDABOT,
            watch.COMPOSE_FILE: compose(),
            watch.ENV_EXAMPLE: "ML_TORCH_PACKAGE=torch==2.10.0+cpu\n",
        }

    def ml_repo(self):
        return self.repo(self.ml_files())


class ParsingTests(RepoCase):
    def test_specifiers(self):
        self.assertTrue(watch.satisfies("2.11.0", ">=2.10,<2.12"))
        self.assertFalse(watch.satisfies("2.12", ">=2.10,<2.12"))
        self.assertFalse(watch.satisfies("3.14", ">=3.11,<3.14"))
        for unsupported in ("~=1.0", "==1.*"):
            with self.assertRaises(watch.WatchError):
                watch.satisfies("1.0", unsupported)

    def test_releases_skip_prereleases(self):
        self.assertEqual(watch.newest(["1.9", "1.10", "2.0rc1", "v27.0.0-alpha.1"], "x"), "1.10")
        with self.assertRaises(watch.WatchError):
            watch.newest(["latest"], "x")

    def test_image_references(self):
        for ref, parts in (
            (f"nats:2.15-alpine@{DIGEST}", ("docker.io", "library/nats", "2.15-alpine", DIGEST)),
            ("ghcr.io/a/b:v1.7.8", ("ghcr.io", "a/b", "v1.7.8", None)),
            (f"timescale/db@{DIGEST}", ("docker.io", "timescale/db", None, DIGEST)),
        ):
            self.assertEqual(watch.split_image(ref), parts)

    def test_requirement_ends_at_the_line(self):
        self.assertEqual(watch.requirement(REQUIREMENTS, "scikit-learn"), (">=1.7.2,<1.8", "1.7.2"))
        with self.assertRaises(watch.WatchError):
            watch.requirement(REQUIREMENTS, "absent")

    def test_ignore_rules(self):
        rules = watch.parse_ignores(self.repo({watch.DEPENDABOT_FILE: DEPENDABOT}))
        self.assertEqual(
            [(r["ecosystem"], r["directory"], r["name"]) for r in rules],
            [
                ("pip", "/services/ml", "torch"),
                ("pip", "/services/ml", "transformers"),
                ("pip", "/services/ml", "scikit-learn"),
                ("docker-compose", "/", "nats"),
            ],
        )
        self.assertEqual(rules[0]["versions"], [">=2.11"])
        block_list = DEPENDABOT.replace('[">=2.11"]', '\n          - ">=2.11"')
        with self.assertRaises(watch.WatchError):
            watch.parse_ignores(self.repo({watch.DEPENDABOT_FILE: block_list}))

    def rules(self, text):
        return watch.parse_ignores(self.repo({watch.DEPENDABOT_FILE: text}))

    def test_updates_need_not_be_the_last_section(self):
        entry = "updates:\n  - package-ecosystem: npm\n    directory: /frontend\n"
        rule = '    ignore:\n      - dependency-name: example-package\n        versions: [">=2"]\n'
        expected = [
            {
                "ecosystem": "npm",
                "directory": "/frontend",
                "name": "example-package",
                "versions": [">=2"],
            }
        ]
        for other in ("version: 2\n", "registries: {}\n", "version: 2\nregistries: {}\n"):
            for ignore, want in (("", []), (rule, expected)):
                for text in (other + entry + ignore, entry + ignore + other):
                    with self.subTest(text=text):
                        self.assertEqual(self.rules(text), want)

    def test_other_sections_do_not_hide_missing_or_invalid_updates(self):
        for text, error in (
            ("version: 2\nregistries: {}\n", "no `updates` list"),
            ("updates: invalid\nversion: 2\n", "no `updates` list"),
            ("updates:\n  package-ecosystem: npm\nversion: 2\n", "unsupported structure"),
            ("updates:\n  - package-ecosystem: npm\nversion: 2\n", "needs"),
        ):
            with self.subTest(text=text), self.assertRaisesRegex(watch.WatchError, error):
                self.rules(text)

    def test_directories_are_normalised(self):
        for directory in ("/services/ml/", "services/ml", '"/services/ml"', "/services/ml"):
            text = DEPENDABOT.replace("directory: /services/ml", f"directory: {directory}")
            self.assertEqual(self.rules(text)[0]["directory"], "/services/ml", directory)
        self.assertEqual(self.rules(DEPENDABOT)[-1]["directory"], "/")

    def test_directories_only_matter_for_entries_with_ignore_rules(self):
        plain = "updates:\n  - package-ecosystem: pip\n    directories: [/a, /b]\n"
        self.assertEqual(self.rules(plain), [])
        # The other entries are still read.
        mixed = self.rules(plain + DEPENDABOT.removeprefix("updates:\n"))
        self.assertEqual(mixed[0]["name"], "torch")
        rule = "    ignore:\n      - dependency-name: x\n"
        for text in (
            plain + rule,
            "updates:\n  - package-ecosystem: pip\n" + rule + "    directories: [/a]\n",
        ):
            with self.assertRaisesRegex(watch.WatchError, "dependabot.yml:[0-9]+: ignore rules"):
                self.rules(text)
        with self.assertRaisesRegex(watch.WatchError, "needs"):
            self.rules("updates:\n  - directories: [/a]\n")

    def test_ignore_key_must_be_a_plain_block_list(self):
        entry = "updates:\n  - package-ecosystem: pip\n    directory: /\n"
        rule = "      - dependency-name: x\n"
        for header in ("ignore:", "ignore:   # why", "ignore: # held back"):
            self.assertEqual(self.rules(f"{entry}    {header}\n{rule}")[0]["name"], "x", header)
        for header in (
            '"ignore":',
            "'ignore':",
            "ignore: [{dependency-name: x}]",
            "ignore : []",
            "ignore: []  # none",
        ):
            with self.assertRaisesRegex(watch.WatchError, "plain block list"):
                self.rules(f"{entry}    {header}\n{rule}")
        dash_first = "updates:\n  - ignore: [{dependency-name: x}]\n    package-ecosystem: pip\n"
        with self.assertRaisesRegex(watch.WatchError, "plain block list"):
            self.rules(dash_first + "    directory: /\n")
        # A key that only starts like it is something else.
        self.assertEqual(self.rules(f"{entry}    ignored: [x]\n"), [])

    def test_every_dash_item_starts_an_entry_and_needs_ecosystem_and_directory(self):
        text = (
            "updates:\n"
            "  - directory: /a\n    package-ecosystem: npm\n    ignore:\n"
            "      - dependency-name: x\n"
            "  - directory: /b\n    package-ecosystem: pip\n    ignore:\n"
            "      - dependency-name: y\n"
        )
        self.assertEqual(
            [(r["ecosystem"], r["directory"], r["name"]) for r in self.rules(text)],
            [("npm", "/a", "x"), ("pip", "/b", "y")],
        )
        # The second entry has no package-ecosystem, so its rule must not join the first.
        for broken in (
            text.replace("package-ecosystem: pip", "schedule: weekly"),
            text.replace("directory: /b\n", ""),
            text.replace("  - directory: /b", "  -\n    directory: /b").replace(
                "package-ecosystem: pip\n", ""
            ),
        ):
            with self.assertRaisesRegex(watch.WatchError, "needs"):
                self.rules(broken)
        with self.assertRaises(watch.WatchError):
            self.rules("version: 2\n")

    def test_version_lists_keep_quoted_ranges_together(self):
        text = (
            "updates:\n  - package-ecosystem: pip\n    directory: /\n    ignore:\n"
            "      - dependency-name: a\n        versions: [\">=1.8, <2\", '3.0', 4.1]  # why\n"
            "      - dependency-name: b\n        update-types: ['version-update:semver-minor', "
            "version-update:semver-patch]\n"
        )
        a, b = self.rules(text)
        self.assertEqual(a["versions"], [">=1.8, <2", "3.0", "4.1"])
        self.assertEqual(
            b["update-types"], ["version-update:semver-minor", "version-update:semver-patch"]
        )
        one_range = {"name": "a", "versions": a["versions"][:1]}
        self.assertTrue(watch.suppressed(one_range, "1.7", "1.9"))
        self.assertFalse(watch.suppressed(one_range, "1.7", "2.1"))
        for broken in ('versions: [">=1, <2]', "update-types: [semver-major]"):
            with self.assertRaises(watch.WatchError):
                self.rules(text.replace("versions: [\">=1.8, <2\", '3.0', 4.1]  # why", broken))

    def test_versions_and_update_types_add_up(self):
        both = {"name": "x", "versions": [">=5"], "update-types": ["version-update:semver-minor"]}
        self.assertTrue(watch.suppressed(both, "1.2.0", "1.3.0"))  # minor
        self.assertTrue(watch.suppressed(both, "1.2.0", "5.0.0"))  # range, although a major
        self.assertFalse(watch.suppressed(both, "1.2.0", "1.2.9"))  # a patch matches neither
        self.assertFalse(watch.suppressed(both, "1.2.0", "2.0.0"))  # a major below the range
        patch = {"name": "x", "update-types": ["version-update:semver-patch"]}
        self.assertTrue(watch.suppressed(patch, "1.2.0", "1.2.1"))
        self.assertFalse(watch.suppressed(patch, "1.2.0", "1.3.0"))
        # A rule without versions and update types ignores every release.
        self.assertTrue(watch.suppressed({"name": "x"}, "1.2.0", "9.0.0"))

    def test_update_types_need_a_version_that_dependabot_knows(self):
        for spec, version in (
            ("==0.29.0", "0.29.0"),
            ("=== 2.0", "2.0"),
            (">=5.0.0,<6.0.0", None),
            ("~=1.0", None),
            ("==1.*", None),
            ("!=1.0", None),
        ):
            self.assertEqual(watch.pinned_version(spec), version, spec)
        both = {"name": "x", "versions": [">=5"], "update-types": ["version-update:semver-major"]}
        # Without a known version the update types match nothing, the ranges still do.
        self.assertFalse(watch.suppressed(both, None, "2.0.0"))
        self.assertTrue(watch.suppressed(both, None, "5.0.0"))
        self.assertTrue(watch.suppressed(both, "1.2.0", "2.0.0"))
        # A rule with neither ignores everything, whatever is known.
        self.assertTrue(watch.suppressed({"name": "x"}, None, "9.0.0"))

    def test_torch_wheels_need_linux_x86_64_and_the_gil_build(self):
        html = WHEELS + (
            ">torch-2.16.0-cp313-cp313t-manylinux_2_28_x86_64.whl<"
            ">torch-2.16.0-cp313-cp313-win_amd64.whl<"
        )
        wheels = watch.torch_wheels(FakeNet({INDEX + "/torch/": html}), INDEX, "+cpu")
        self.assertNotIn("2.16.0", wheels)
        self.assertEqual(wheels["2.10.0"], {"3.13", "3.14"})
        with self.assertRaises(watch.WatchError):
            watch.torch_wheels(FakeNet({INDEX + "/torch/": "<html></html>"}), INDEX, "+cpu")

    def test_markers_on_relevant_dependencies_are_refused(self):
        with self.assertRaises(watch.WatchError):
            watch.pyproject_limits(pyproject(">=3.11", ">=2.10; python_version < '3.14'"))

    def test_upstream_values_cannot_inject_markup(self):
        for value in ("@someone", "1.0 <b>", "1|2", None):
            with self.assertRaises(watch.WatchError):
                watch.safe(value)

    def test_go_requirements(self):
        text = """\
module example.test/tool

require example.test/single v1.2.0

require (
\texample.test/direct/v3 v3.1.0
\texample.test/indirect v1.0.0 // indirect
\texample.test/local v0.0.0
)

replace example.test/local => ../local
"""
        self.assertEqual(
            watch.go_direct_requirements(text),
            {"example.test/single": "v1.2.0", "example.test/direct/v3": "v3.1.0"},
        )

    def test_go_requirements_after_a_commented_block_end_and_a_module_replace(self):
        text = """\
exclude (
\texample.test/excluded v1.0.0
) // done
require example.test/after v1.0.0
require example.test/fork v1.0.0
replace example.test/fork => example.test/fork-fixed v1.0.1
replace example.test/path v1.0.0 => /abs/path
"""
        self.assertEqual(
            watch.go_direct_requirements(text),
            {"example.test/after": "v1.0.0", "example.test/fork": "v1.0.0"},
        )

    def test_go_requirements_stop_at_the_directive_they_belong_to(self):
        text = """\
require example.test/single v1.2.0
exclude (
\texample.test/excluded v1.0.0
)
retract v1.0.1
retract (
\tv1.0.2 // typo
)
replace (
\texample.test/local v0.0.0 => ../local
)
require (
\texample.test/local v0.0.0
\texample.test/block v2.0.0
)
"""
        self.assertEqual(
            watch.go_direct_requirements(text),
            {"example.test/single": "v1.2.0", "example.test/block": "v2.0.0"},
        )

    def test_ignore_rules_apply_to_their_own_directory_only(self):
        extra = DEPENDABOT + (
            "  - package-ecosystem: pip\n    directory: /.github\n    ignore:\n"
            '      - dependency-name: zizmor\n        versions: [">=2"]\n'
        )
        repo = self.repo({**self.ml_files(), watch.DEPENDABOT_FILE: extra})
        self.assertEqual([r["name"] for r in watch.ml_ignores(repo)], DEPENDABOT_ML_NAMES)
        answers = python_answers()
        answers[INDEX + "/torch/"] = WHEELS
        answers["https://pypi.org/pypi/transformers/json"] = {"releases": {"5.0.0": [{}]}}
        answers["https://pypi.org/pypi/scikit-learn/json"] = {"releases": {"1.7.2": [{}]}}
        items = watch.check_python_ignores(repo, FakeNet(answers))
        self.assertEqual([i.component for i in items], ["torch"])
        with self.assertRaises(watch.WatchError):
            watch.parse_ignores(
                self.repo({watch.DEPENDABOT_FILE: "  - package-ecosystem: pip\n    ignore:\n"})
            )

    def test_next_major_path(self):
        self.assertEqual(watch.next_major_path("a/b", "v0.3.0"), "a/b/v2")
        self.assertEqual(watch.next_major_path("a/b/v4", "v4.1.0"), "a/b/v5")
        self.assertEqual(watch.next_major_path("gopkg.in/y.v3", "v3.0.1"), "gopkg.in/y.v4")
        self.assertEqual(watch.next_major_path("a/b", "v3.0.0+incompatible"), "a/b/v4")


class MLTests(RepoCase):
    def test_python_held_reports_every_blocker(self):
        [item] = watch.check_ml_python(self.ml_repo(), FakeNet(python_answers()))
        self.assertEqual((item.current, item.available), ("3.13", "3.15 (held)"))
        self.assertIn("3.14 held: pinned granite-tsfm v1.0 requires Python", item.why)
        self.assertIn(
            "requires Python `>=3.11,<3.14` and allows torch `>=2.10,<2.12` "
            "while wheels for it start at 2.15.0",
            item.why,
        )
        self.assertIn("ignore rule hides", item.why)
        self.assertEqual(item.signal, "3.15 ready=")

        self.assertIn("pinned torch 2.10.0+cpu has no wheel", item.why)
        self.assertIn("no scikit-learn wheel", item.why)

    def test_alternative_torch_and_incompatible_sklearn_wheels_do_not_unblock_python(self):
        pin = ("v1.0", SHA_PINNED, ">=3.11,<3.16", ">=2.10,<3")
        answers = python_answers(pin, pin)
        releases = answers["https://pypi.org/pypi/scikit-learn/json"]["releases"]
        releases["1.7.2"].extend(
            [
                {
                    "filename": "scikit_learn-1.7.2-cp315-cp315-manylinux_2_17_x86_64.whl",
                    "yanked": True,
                },
                {"filename": "scikit_learn-1.7.2-cp315-cp315t-manylinux_2_17_x86_64.whl"},
            ]
        )
        [item] = watch.check_ml_python(self.ml_repo(), FakeNet(answers))
        self.assertEqual(item.signal, "3.15 ready=3.14")
        self.assertIn("pinned torch 2.10.0+cpu has no wheel", item.why)
        self.assertIn("no scikit-learn wheel", item.why)
        answers[INDEX + "/torch/"] += wheel_index(("2.10.0", "315"))
        [item] = watch.check_ml_python(self.ml_repo(), FakeNet(answers))
        self.assertEqual(item.signal, "3.15 ready=3.14")
        releases["1.7.2"][-2]["yanked"] = False
        [item] = watch.check_ml_python(self.ml_repo(), FakeNet(answers))
        self.assertEqual(item.signal, "3.15 ready=3.14,3.15")

    def test_python_needs_the_pinned_torch_build(self):
        pin = ("v1.0", SHA_PINNED, ">=3.11,<3.15", ">=2.10,<3")
        for suffix in ("+other", ""):
            answers = python_answers(pin, pin)
            answers[INDEX + "/torch/"] = WHEELS.replace("2.10.0+cpu-cp314", f"2.10.0{suffix}-cp314")
            [item] = watch.check_ml_python(self.ml_repo(), FakeNet(answers))
            self.assertEqual(item.signal, "3.15 ready=")
        files = self.ml_files()
        files[watch.ENV_EXAMPLE] = files[watch.ENV_EXAMPLE].replace("+cpu", "+other")
        with self.assertRaises(watch.WatchError):
            watch.torch_pins(self.repo(files))

    def test_sklearn_candidate_selection(self):
        pin = ("v1.0", SHA_PINNED, ">=3.11,<3.15", ">=2.10,<3")
        answers = python_answers(pin, pin)
        releases = answers["https://pypi.org/pypi/scikit-learn/json"]["releases"]
        releases["1.7.2"][1]["requires_python"] = "<3.14"
        [item] = watch.check_ml_python(self.ml_repo(), FakeNet(answers))
        self.assertEqual(item.signal, "3.15 ready=")
        releases["1.7.2"][1]["requires_python"] = ">=3.14"
        releases["1.7.3"] = [
            {
                "filename": "source",
                "packagetype": "sdist",
                "requires_python": ">=3.14",
            }
        ]
        [item] = watch.check_ml_python(self.ml_repo(), FakeNet(answers))
        self.assertEqual(item.signal, "3.15 ready=")
        self.assertIn("1.7.3", item.why)
        del releases["1.7.3"]
        releases["1.8.0"].append({"filename": "source", "packagetype": "sdist"})
        files = self.ml_files()
        files[watch.ML_REQUIREMENTS] = REQUIREMENTS.replace("<1.8", "<1.9")
        [item] = watch.check_ml_python(self.repo(files), FakeNet(answers))
        self.assertIn("CI: no scikit-learn wheel for 1.8.0", item.why)
        self.assertNotIn("image: no scikit-learn wheel for 1.8.0", item.why)

    def test_torch_patch_below_ignore_range(self):
        answers = python_answers()
        answers[INDEX + "/torch/"] += wheel_index(("2.10.1", "313"))
        [item] = watch.check_torch_pin(self.ml_repo(), FakeNet(answers))
        self.assertEqual((item.current, item.available), ("2.10.0+cpu", "2.10.1+cpu"))
        self.assertEqual(watch.check_torch_pin(self.ml_repo(), FakeNet(python_answers())), [])

    def test_python_ready_changes_the_signal(self):
        pinned = ("v1.0", SHA_PINNED, ">=3.11,<3.15", ">=2.10,<2.12")
        net = FakeNet(python_answers(pinned, pinned))
        [item] = watch.check_ml_python(self.ml_repo(), net)
        self.assertIn("3.14 passes the pin checks with torch 2.10.0", item.why)
        self.assertEqual(item.signal, "3.15 ready=3.14")

    def test_newer_granite_release_that_unblocks_is_named(self):
        repo = self.ml_repo()
        net = FakeNet(python_answers(("v2.0", SHA_NEXT, ">=3.11,<3.16", ">=2.10,<3")))
        [item] = watch.check_ml_python(repo, net)
        self.assertIn("granite-tsfm v2.0 would allow it with torch 2.15.0", item.why)
        [pin] = watch.check_granite(repo, net)
        self.assertEqual(pin.available, f"v2.0 ({SHA_NEXT[:7]})")

    def test_dropped_dependency_in_the_newest_granite_release_is_unrestricted(self):
        answers = python_answers(("v2.0", SHA_NEXT, ">=3.11", ">=2.10"))
        raw = "https://raw.githubusercontent.com/example/granite/" + SHA_NEXT + "/pyproject.toml"
        answers[raw] = '[project]\ndependencies = ["scikit-learn>=1.7"]\n'
        answers["https://pypi.org/pypi/transformers/json"] = {"releases": {"5.0.0": [{}]}}
        answers["https://pypi.org/pypi/scikit-learn/json"] = {"releases": {"1.7.2": [{}]}}
        [item] = watch.check_python_ignores(self.ml_repo(), FakeNet(answers))
        self.assertIn("granite-tsfm v2.0 allows `unrestricted`", item.why)

    def test_ignored_packages(self):
        answers = python_answers()
        answers["https://pypi.org/pypi/transformers/json"] = {
            "releases": {"5.0.0": [{}], "5.9.0": [{}], "6.0.0rc1": [{}]}
        }
        answers["https://pypi.org/pypi/scikit-learn/json"] = {
            "releases": {"1.7.2": [{}], "1.10.0": [{}], "1.11.0": [{"yanked": True}]}
        }
        rows = watch.check_python_ignores(self.ml_repo(), FakeNet(answers))
        items = {i.component: i for i in rows}
        self.assertEqual(sorted(items), ["scikit-learn", "torch"])
        torch = items["torch"]
        self.assertEqual((torch.current, torch.available), ("2.10.0", "2.15.0"))
        self.assertIn("2.11.0 fits these upstream limits", torch.why)
        self.assertEqual(
            torch.where[1:], [watch.ML_DOCKERFILE, watch.COMPOSE_FILE, watch.ENV_EXAMPLE]
        )
        self.assertEqual(torch.signal, "usable=2.11.0")
        self.assertEqual(items["scikit-learn"].available, "1.10.0")
        self.assertEqual(items["scikit-learn"].signal, "")
        self.assertNotIn("usable now", items["scikit-learn"].why)

    def ml_rule_rows(self, rules, releases):
        """check_python_ignores with only the given dependabot rules and PyPI releases."""
        text = "updates:\n  - package-ecosystem: pip\n    directory: /services/ml\n    ignore:\n"
        repo = self.repo({**self.ml_files(), watch.DEPENDABOT_FILE: text + rules})
        answers = python_answers()
        for name, versions in releases.items():
            answers[f"https://pypi.org/pypi/{name}/json"] = {
                "releases": {v: [{}] for v in versions}
            }
        return {i.component: i for i in watch.check_python_ignores(repo, FakeNet(answers))}

    def test_a_rule_that_hides_a_newer_version_is_a_row_and_one_that_hides_nothing_is_not(self):
        rule = '      - dependency-name: scikit-learn\n        versions: [">=1.8"]\n'
        self.assertEqual(self.ml_rule_rows(rule, {"scikit-learn": ["1.7.2", "1.7.9"]}), {})
        rows = self.ml_rule_rows(rule, {"scikit-learn": ["1.7.2", "1.7.9", "1.8.1"]})
        self.assertEqual(
            (rows["scikit-learn"].current, rows["scikit-learn"].available), ("1.7.2", "1.8.1")
        )
        rule = (
            "      - dependency-name: httpx\n        update-types: [version-update:semver-major]\n"
        )
        self.assertEqual(self.ml_rule_rows(rule, {"httpx": ["0.29.0", "0.29.4"]}), {})
        self.assertEqual(self.ml_rule_rows(rule, {"httpx": ["0.29.0", "0.30.0"]}), {})
        rows = self.ml_rule_rows(rule, {"httpx": ["0.29.0", "1.0.0"]})
        self.assertEqual(rows["httpx"].available, "1.0.0")
        self.assertNotIn("no effect", rows["httpx"].why)

    def test_update_types_of_a_range_requirement_have_no_effect(self):
        rule = (
            "      - dependency-name: transformers\n"
            "        update-types: [version-update:semver-major]\n"
        )
        # Dependabot would propose 6.0.0, so the rule is a row although it hides nothing.
        rows = self.ml_rule_rows(rule, {"transformers": ["5.0.0", "6.0.0"]})
        row = rows["transformers"]
        self.assertEqual(
            (row.key, row.current, row.available), ("pip-transformers", "5.0.0", "6.0.0")
        )
        self.assertIn("update types have no effect", row.why)
        self.assertIn("`>=5.0.0,<6.0.0` is a range", row.why)
        # Nothing newer: the rule is still a mistake, shown without an update.
        row = self.ml_rule_rows(rule, {"transformers": ["5.0.0"]})["transformers"]
        self.assertEqual(row.available, "—")
        # Ranges of the same rule keep working; only the update types are void.
        both = rule + '        versions: [">=6"]\n'
        hidden = self.ml_rule_rows(both, {"transformers": ["5.0.0", "5.9.0", "6.0.0"]})
        self.assertEqual(hidden["transformers"].available, "6.0.0")
        self.assertIn("update types have no effect", hidden["transformers"].why)
        minor = rule.replace("major", "minor")
        self.assertEqual(
            self.ml_rule_rows(minor, {"transformers": ["5.0.0", "5.9.0"]})[
                "transformers"
            ].available,
            "5.9.0",
        )

    def test_torch_pins_are_cross_checked(self):
        files = self.ml_files()
        self.assertEqual(watch.torch_pins(self.repo(files))[0], "2.10.0")
        bad = {
            watch.COMPOSE_FILE: compose().replace("torch==2.10.0", "torch==2.10.1"),
            watch.ENV_EXAMPLE: "ML_TORCH_PACKAGE=torch==2.11.0+cpu\n",
            watch.ML_REQUIREMENTS: REQUIREMENTS.replace("<2.11", "<2.10"),
        }
        for path, text in bad.items():
            with self.assertRaises(watch.WatchError, msg=path):
                watch.torch_pins(self.repo({**files, path: text}))

    def test_unreadable_limits_of_the_newest_release_are_not_evaluable(self):
        for latest in (
            ("v2.0", SHA_NEXT, ">=3.11", "~=2.10"),
            ("v2.0", SHA_NEXT, ">=3.11", "==2.*"),
        ):
            net = FakeNet(python_answers(latest))
            repo = self.ml_repo()
            [item] = watch.check_ml_python(repo, net)
            self.assertIn("latest granite-tsfm v2.0 has dependency limits", item.why)
            [pin] = watch.check_granite(repo, net)
            self.assertIn(f"torch `{latest[3]}`", pin.why)

    def test_unreadable_metadata_of_the_newest_release_is_noted_not_fatal(self):
        raw = "https://raw.githubusercontent.com/example/granite/" + SHA_NEXT + "/pyproject.toml"
        for broken in ("not toml [", "[tool]\n"):
            net = FakeNet({**python_answers(("v2.0", SHA_NEXT, "", "")), raw: broken})
            repo = self.ml_repo()
            [item] = watch.check_ml_python(repo, net)
            self.assertIn("latest granite-tsfm v2.0 has dependency limits that", item.why)
            [pin] = watch.check_granite(repo, net)
            self.assertIn("cannot be evaluated", pin.why)

    def test_unreadable_limits_of_the_pin_are_a_failure(self):
        for pinned in (
            ("v1.0", SHA_PINNED, ">=3.11", "~=2.10"),
            ("v1.0", SHA_PINNED, ">=3.11", "==2.*"),
        ):
            net = FakeNet(python_answers(pinned=pinned, latest=pinned))
            with self.assertRaises(watch.WatchError, msg=pinned):
                watch.check_ml_python(self.ml_repo(), net)

    def test_dependency_names_are_normalized_and_dropped_ones_tolerated(self):
        text = '[project]\ndependencies = ["Scikit_Learn<1.8", "torch>=2.10"]\n'
        self.assertEqual(
            watch.pyproject_limits(text), ("", {"scikit-learn": "<1.8", "torch": ">=2.10"})
        )
        net = FakeNet(python_answers(("v2.0", SHA_NEXT, "", "")))
        net.answers[
            "https://raw.githubusercontent.com/example/granite/" + SHA_NEXT + "/pyproject.toml"
        ] = '[project]\ndependencies = ["scikit_learn<1.9"]\n'
        [item] = watch.check_ml_python(self.ml_repo(), net)
        self.assertIn("granite-tsfm v2.0 would allow it with torch 2.15.0", item.why)

    def test_pin_after_the_latest_release_is_current(self):
        api = "https://api.github.com/repos/example/granite/"
        answers = python_answers(("v2.0", SHA_NEXT, ">=3.11", ">=2.10,<2.12"))
        for status, expected in (("ahead", 0), ("identical", 0), ("behind", 1), ("diverged", 1)):
            answers[api + f"compare/{SHA_NEXT}...{SHA_PINNED}"] = {"status": status}
            found = watch.check_granite(self.ml_repo(), FakeNet(answers))
            self.assertEqual(len(found), expected, status)

    def test_tags_are_paginated_until_the_pin_is_found(self):
        api = "https://api.github.com/repos/example/granite/tags"
        answers = python_answers()
        filler = [{"name": f"old{i}", "commit": {"sha": "c" * 40}} for i in range(100)]
        answers[api + "?per_page=100&page=1"] = filler
        answers[api + "?per_page=100&page=2"] = [{"name": "v1.0", "commit": {"sha": SHA_PINNED}}]
        pinned, _ = watch.granite_releases(self.ml_repo(), FakeNet(answers))
        self.assertEqual(pinned.name, "v1.0")

    def test_index_answer_older_than_the_pin_is_a_failure(self):
        answers = python_answers()
        answers[INDEX + "/torch/"] = wheel_index(("2.9.0", "313"))
        results, failures = watch.run_checks(
            self.ml_repo(), FakeNet(answers), [("p", watch.check_python_ignores)]
        )
        self.assertEqual(results, {})
        self.assertIn("older than", failures["p"])


class ImageTests(RepoCase):
    NATS = {"tags": ["2-alpine", "2.15-alpine", "2.16-alpine", "2.16", "latest"]}
    GARAGE = {"tags": ["v2.5.0", "v2.6.0", "v2.7.0"]}

    def majors(self, nats_image, nats=None, garage=None):
        repo = self.repo(
            {watch.COMPOSE_FILE: compose(nats_image), watch.DEPENDABOT_FILE: DEPENDABOT}
        )
        answers = {
            tags_url("library/nats"): nats or self.NATS,
            tags_url("dxflrs/garage"): garage or self.GARAGE,
        }
        return watch.check_compose_majors(repo, FakeNet(answers))

    def test_old_and_new_nats_pins(self):
        # A pin is compared with tags that carry as many version numbers as it does.
        newer = {"tags": [*self.NATS["tags"], "3-alpine", "3.0-alpine", "3.0.1-alpine"]}
        for image, available in (
            ("nats:2-alpine", "3-alpine"),
            ("nats:2.15-alpine", "3.0-alpine"),
            (f"nats:2.15-alpine@{DIGEST}", "3.0-alpine"),
        ):
            self.assertEqual(self.majors(image), [], image)
            [item] = self.majors(image, nats=newer)
            self.assertEqual((item.available, item.signal), (available, "3"))
            self.assertIn("ignored by Dependabot", item.why)

    def test_tags_of_another_shape_are_no_newer_major(self):
        for tags in (["v2.5.0", "v2.6.0", "v20250101"], ["v2.6.0", "v2026.1", "v3"]):
            self.assertEqual(self.majors("nats:2-alpine", garage={"tags": tags}), [], tags)
        [item] = self.majors("nats:2-alpine", garage={"tags": ["v2.6.0", "v20250101", "v3.0.0"]})
        self.assertEqual(item.available, "v3.0.0")

    def ignore_rows(self, extra=""):
        repo = self.repo({watch.DEPENDABOT_FILE: DEPENDABOT + extra})
        return watch.check_ignore_rules(repo, None)

    def rule(self, ecosystem, directory, name="zizmor", versions='[">=2"]'):
        return (
            f"  - package-ecosystem: {ecosystem}\n    directory: {directory}\n    ignore:\n"
            f"      - dependency-name: {name}\n        versions: {versions}\n"
        )

    def test_rules_the_watch_does_not_look_up_become_rows(self):
        self.assertEqual(self.ignore_rows(), [])
        extra = (
            self.rule("pip", "/.github")
            + self.rule("docker", "/services/api", "node", "[]")
            + self.rule("npm", "frontend/", "left-pad", "[]").replace(
                "versions: []", "update-types: [version-update:semver-major]"
            )
            + self.rule("gomod", "/", "example.test/x")
            + self.rule("github-actions", "/", "some/action")
            + self.rule("pip", "/.github", "zizmor", '[">=3"]')
        )
        rows = {i.key: i for i in self.ignore_rows(extra)}
        self.assertEqual(
            sorted(rows),
            [
                "ignore-docker-/services/api-node",
                "ignore-github-actions-/-some/action",
                "ignore-gomod-/-example.test/x",
                "ignore-npm-/frontend-left-pad",
                "ignore-pip-/.github-zizmor",
            ],
        )
        row = rows["ignore-npm-/frontend-left-pad"]
        self.assertEqual(
            (row.component, row.current, row.available), ("left-pad", "—", "not checked")
        )
        self.assertEqual(row.where, [".github/dependabot.yml (npm /frontend)"])
        self.assertEqual(
            row.why,
            "held by a Dependabot ignore rule `major`; not checked by the version watch",
        )
        self.assertIn("`>=2; >=3`", rows["ignore-pip-/.github-zizmor"].why)
        self.assertIn("`all versions`", rows["ignore-docker-/services/api-node"].why)
        # Comment once when the rule appears, not on every change.
        self.assertEqual({i.signal for i in rows.values()}, {""})

    def test_unparseable_ignore_rule_is_a_failure_of_its_own_check(self):
        broken = "  - package-ecosystem: npm\n    directory: /frontend\n    ignore:\n      - nope\n"
        with self.assertRaisesRegex(watch.WatchError, "unsupported ignore rule"):
            self.ignore_rows(broken)
        # The compose majors do not depend on it.
        repo = self.repo({watch.COMPOSE_FILE: compose(), watch.DEPENDABOT_FILE: DEPENDABOT})
        answers = {tags_url("library/nats"): self.NATS, tags_url("dxflrs/garage"): self.GARAGE}
        self.assertEqual(watch.check_compose_majors(repo, FakeNet(answers)), [])
        results, failures = watch.run_checks(
            self.repo({watch.DEPENDABOT_FILE: DEPENDABOT + broken}),
            None,
            [("Dependabot ignore rules", watch.check_ignore_rules)],
        )
        self.assertEqual(list(failures), ["Dependabot ignore rules"])

    def test_compose_rule_other_than_a_major_ignore_is_a_failure(self):
        rule = self.rule("docker-compose", "/", "garage")
        with self.assertRaisesRegex(watch.WatchError, "unsupported ignore rule for garage"):
            self.ignore_rows(rule)

    def test_compose_rules_are_validated_for_both_checks(self):
        majors = "version-update:semver-major"
        broken = (
            '      - dependency-name: nats\n        versions: [">=3"]\n',
            '      - dependency-name: nats\n        versions: [">=3"]\n'
            f"        update-types: [{majors}]\n",
            "      - dependency-name: nats\n        update-types: [version-update:semver-minor]\n",
            "      - dependency-name: nats\n",
        )
        head = "updates:\n  - package-ecosystem: docker-compose\n    directory: /\n    ignore:\n"
        for rule in broken:
            repo = self.repo({watch.COMPOSE_FILE: compose(), watch.DEPENDABOT_FILE: head + rule})
            with self.assertRaisesRegex(watch.WatchError, "unsupported ignore rule for nats"):
                watch.check_ignore_rules(repo, None)
            with self.assertRaisesRegex(watch.WatchError, "unsupported ignore rule for nats"):
                watch.check_compose_majors(repo, FakeNet({}))

    def test_compose_rule_that_hides_a_newer_major_is_a_row_and_one_that_hides_nothing_is_not(self):
        self.assertEqual(self.majors("nats:2.15-alpine"), [])
        newer = {"tags": [*self.NATS["tags"], "3.0-alpine"]}
        [item] = self.majors("nats:2.15-alpine", nats=newer)
        self.assertEqual(item.key, "major-nats")

    def test_storage_major(self):
        [item] = self.majors("nats:2-alpine", garage={"tags": ["v2.6.0", "v3.0.0"]})
        self.assertEqual(item.component, "garage major")

    def test_truncated_tag_list_and_server_error_are_failures(self):
        for answer in ({"tags": ["1.0-alpine"]}, (503, "")):
            with self.assertRaises(watch.WatchError):
                self.majors("nats:2-alpine", nats=answer)

    def test_copied_image(self):
        repo = self.repo(
            {
                watch.COMPOSE_FILE: "services:\n  r:\n    image: ghcr.io/a/r:v1.8.0\n",
                "services/api/Dockerfile": (
                    "COPY --from=builder /a /a\nCOPY --from=ghcr.io/a/r:v1.7.8 /r /r\n"
                ),
            }
        )
        net = FakeNet({tags_url("a/r", "ghcr.io"): {"tags": ["v1.7.8", "v1.8.0"]}})
        [item] = watch.check_copied_images(repo, net)
        self.assertEqual((item.current, item.available), ("v1.7.8", "v1.8.0"))
        self.assertIn("docker-compose.yml uses v1.8.0", item.why)

    def test_copy_detects_rebuilt_tag_and_compose_drift(self):
        tag = "ghcr.io/a/r:v1.7.8"
        answers = {
            tags_url("a/r", "ghcr.io"): {"tags": ["v1.7.8"]},
            "https://ghcr.io/v2/a/r/manifests/v1.7.8": {"config": {"digest": "rebuilt"}},
        }
        net = FakeNet(answers)

        def repo(pin):
            return self.repo(
                {
                    watch.COMPOSE_FILE: f"services:\n  r:\n    image: {tag}@{DIGEST}\n",
                    "Dockerfile": f"COPY --from={tag}@{pin} /r /r\n",
                }
            )

        [item] = watch.check_copied_images(repo(DIGEST), net)
        self.assertIn("digest", item.why)
        self.assertNotEqual(item.current, item.available)
        actual = net.manifest("ghcr.io", "a/r", "v1.7.8")[0]
        [drift] = watch.check_copied_images(repo(actual), net)
        self.assertIn("docker-compose.yml", drift.why)

    def test_one_image_copied_at_two_versions_keeps_both_rows(self):
        repo = self.repo(
            {
                watch.COMPOSE_FILE: "services:\n  r:\n    image: ghcr.io/a/r:v1.8.0\n",
                "a/Dockerfile": "COPY --from=ghcr.io/a/r:v1.7.8 /r /r\n",
                "b/Dockerfile": "COPY --from=ghcr.io/a/r:v1.7.0 /r /r\n",
            }
        )
        net = FakeNet({tags_url("a/r", "ghcr.io"): {"tags": ["v1.7.0", "v1.7.8", "v1.8.0"]}})
        results, failures = watch.run_checks(repo, net, [("c", watch.check_copied_images)])
        self.assertEqual(failures, {})
        self.assertEqual(
            sorted((i.current, tuple(i.where)) for i in results["c"]),
            [("v1.7.0", ("b/Dockerfile",)), ("v1.7.8", ("a/Dockerfile",))],
        )

    def test_one_ci_image_at_two_digests_keeps_both_rows(self):
        base = "https://registry-1.docker.io/v2/timescale/db"
        other = "sha256:" + "2" * 64

        def labels(version):
            names = "com.timescaledb.image."
            values = {names + "postgresql.version": "18.3", names + "timescaledb.version": version}
            return {"config": {"Labels": values}}

        net = FakeNet(
            {
                f"{base}/manifests/{DIGEST}": {"config": {"digest": "old"}},
                f"{base}/manifests/{other}": {"config": {"digest": "older"}},
                f"{base}/blobs/old": labels("2.26.4"),
                f"{base}/blobs/older": labels("2.25.0"),
                f"{base}/manifests/pg18": {"config": {"digest": "new"}},
                f"{base}/blobs/new": labels("2.32.3"),
            }
        )
        repo = self.repo(
            {
                watch.COMPOSE_FILE: "services:\n  postgres:\n    image: timescale/db:pg18\n",
                ".github/workflows/a.yml": f"    services:\n        image: timescale/db@{DIGEST}\n",
                ".github/workflows/b.yml": f"    services:\n        image: timescale/db@{other}\n",
            }
        )
        results, failures = watch.run_checks(repo, net, [("c", watch.check_workflow_images)])
        self.assertEqual(failures, {})
        self.assertEqual(len(results["c"]), 2)

    def ci_repo(self, image):
        return self.repo(
            {
                watch.COMPOSE_FILE: "services:\n  postgres:\n    image: timescale/db:pg18\n",
                ".github/workflows/t.yml": f"    services:\n        image: {image}\n",
            }
        )

    def test_digest_only_ci_image_is_compared_by_labels(self):
        base = "https://registry-1.docker.io/v2/timescale/db"

        def labels(version):
            names = "com.timescaledb.image."
            values = {names + "postgresql.version": "18.3", names + "timescaledb.version": version}
            return {"config": {"Labels": values}}

        net = FakeNet(
            {
                f"{base}/manifests/{DIGEST}": {"config": {"digest": "old"}},
                f"{base}/blobs/old": labels("2.26.4"),
                f"{base}/manifests/pg18": {
                    "manifests": [{"platform": {"architecture": "amd64"}, "digest": "m"}]
                },
                f"{base}/manifests/m": {"config": {"digest": "new"}},
                f"{base}/blobs/new": labels("2.32.3"),
            }
        )
        [item] = watch.check_workflow_images(self.ci_repo(f"timescale/db@{DIGEST}"), net)
        self.assertIn("TimescaleDB 2.32.3", item.available)
        self.assertEqual(item.signal, "2.32")

    def test_ci_rebuild_with_unchanged_labels(self):
        base = "https://registry-1.docker.io/v2/timescale/db"
        labels = {
            "com.timescaledb.image.postgresql.version": "18.3",
            "com.timescaledb.image.timescaledb.version": "2.32.3",
        }
        net = FakeNet(
            {
                f"{base}/manifests/{DIGEST}": {"config": {"digest": "old"}},
                f"{base}/manifests/pg18": {"config": {"digest": "new"}},
                f"{base}/blobs/old": {"config": {"Labels": labels}},
                f"{base}/blobs/new": {"config": {"Labels": labels}},
            }
        )
        [item] = watch.check_workflow_images(self.ci_repo(f"timescale/db@{DIGEST}"), net)
        self.assertNotEqual(item.current, item.available)
        actual = net.manifest("docker.io", "timescale/db", "pg18")[0]
        self.assertEqual(
            watch.check_workflow_images(self.ci_repo(f"timescale/db@{actual}"), net), []
        )

    def test_a_check_that_returns_one_key_twice_fails(self):
        twice = lambda repo, net: [item(), item("3.0")]  # noqa: E731
        results, failures = watch.run_checks(None, None, [("c", twice)])
        self.assertEqual(results, {})
        self.assertIn("share the key", failures["c"])

    def test_other_ci_image_pins_are_a_failure(self):
        for image in ("timescale/db:pg18", f"timescale/db:pg18@{DIGEST}", f"other@{DIGEST}"):
            with self.assertRaises(watch.WatchError):
                watch.check_workflow_images(self.ci_repo(image), FakeNet({}))


class ToolTests(RepoCase):
    WORKFLOW = """\
      - uses: raven-actions/actionlint@abc
        with:
          version: v1.7.10
      - env:
          SCAN_VERSION: v3.0.0
        run: curl "https://github.com/o/scan/releases/download/${SCAN_VERSION}/scan-linux"
"""

    def test_workflow_tools(self):
        api = "https://api.github.com/repos/{}/releases/latest"
        net = FakeNet(
            {
                api.format("o/scan"): {"tag_name": "v3.1.0"},
                api.format("rhysd/actionlint"): {"tag_name": "v1.7.10"},
            }
        )
        repo = self.repo({".github/workflows/a.yml": self.WORKFLOW})
        [item] = watch.check_workflow_tools(repo, net)
        self.assertEqual((item.component, item.available), ("scan", "v3.1.0"))

    def test_one_tool_at_two_versions_keeps_both_rows(self):
        newer = self.WORKFLOW.replace("v3.0.0", "v2.9.0").replace("v1.7.10", "v1.7.9")
        repo = self.repo(
            {".github/workflows/a.yml": self.WORKFLOW, ".github/workflows/b.yml": newer}
        )
        api = "https://api.github.com/repos/{}/releases/latest"
        net = FakeNet(
            {
                api.format("o/scan"): {"tag_name": "v3.1.0"},
                api.format("rhysd/actionlint"): {"tag_name": "v1.8.0"},
            }
        )
        results, failures = watch.run_checks(repo, net, [("c", watch.check_workflow_tools)])
        self.assertEqual(failures, {})
        self.assertEqual(
            sorted(i.current for i in results["c"]), ["v1.7.10", "v1.7.9", "v2.9.0", "v3.0.0"]
        )

    def test_unresolvable_tool_version_is_a_failure(self):
        workflow = "      - env:\n          OTHER_VERSION: v1.0.0\n"
        with self.assertRaises(watch.WatchError):
            watch.check_workflow_tools(self.repo({".github/workflows/a.yml": workflow}), None)

    def test_one_module_at_two_versions_is_one_row_that_survives_a_bump(self):
        proxy = "https://proxy.golang.org/example.test/"
        net = FakeNet({proxy + "m/v2/@v/list": "v2.0.0\n", proxy + "m/v3/@v/list": (404, "")})
        repo = self.repo(
            {
                "a/go.mod": "require example.test/m v1.2.0\n",
                "b/go.mod": "require example.test/m v1.5.0\n",
            }
        )
        results, failures = watch.run_checks(repo, net, [("c", watch.check_go_majors)])
        self.assertEqual(failures, {})
        [row] = results["c"]
        self.assertEqual(
            (row.current, row.where), ("v1.2.0, v1.5.0", ["a/go.mod (v1.2.0)", "b/go.mod (v1.5.0)"])
        )
        bumped = self.repo({"a/go.mod": "require example.test/m v1.9.0\n"})
        [again] = watch.check_go_majors(bumped, net)
        self.assertEqual(again.key, row.key)

    def test_go_module_majors_count_final_versions_only(self):
        proxy = "https://proxy.golang.org/example.test/"
        missing = (404, "not found")
        go_mod = "require (\n\texample.test/Ab v1.0.0\n\texample.test/c v0.1.0\n)\n"
        net = FakeNet(
            {
                proxy + "!ab/v2/@v/list": "v2.0.0-beta.1\nv2.1.0\nv2.0.1\n",
                proxy + "!ab/v3/@v/list": "v3.0.0-rc.1\n",
                proxy + "!ab/v3/@latest": {"Version": "v3.0.0-rc.1"},
                proxy + "c/v2/@v/list": "",
                proxy + "c/v2/@latest": {"Version": "v2.0.0-20250101000000-0123456789ab"},
            }
        )
        [item] = watch.check_go_majors(self.repo({"go.mod": go_mod}), net)
        self.assertEqual((item.component, item.available), ("example.test/Ab", "v2.1.0"))
        self.assertEqual(item.signal, "v2")
        # Empty list but a final `@latest`, and a module that does not exist.
        net = FakeNet(
            {
                proxy + "c/v2/@v/list": "",
                proxy + "c/v2/@latest": {"Version": "v2.0.0"},
                proxy + "c/v3/@v/list": missing,
            }
        )
        [item] = watch.check_go_majors(
            self.repo({"go.mod": "require example.test/c v0.1.0\n"}), net
        )
        self.assertEqual(item.available, "v2.0.0")
        with self.assertRaises(watch.WatchError):
            watch.check_go_majors(
                self.repo({"go.mod": "require example.test/c v0.1.0\n"}),
                FakeNet({proxy + "c/v2/@v/list": (503, "")}),
            )


class GoVersionTests(RepoCase):
    RELEASES = {
        "https://go.dev/dl/?mode=json": [
            {"version": "go1.27.5", "stable": True},
            {"version": "go1.28rc1", "stable": False},
        ]
    }

    def go_repo(self, go_mod, image="1.27-alpine"):
        return self.repo(
            {
                ".github/workflows/t.yml": f"          go-version-file: {watch.API_GO_MOD}\n",
                watch.API_GO_MOD: go_mod,
                watch.API_DOCKERFILE: f"FROM golang:{image}@{DIGEST} AS builder\n",
                "tool/go.mod": "go 1.26.0\n",
            }
        )

    def toolchain(self, go_mod):
        return watch.check_go_toolchain(self.go_repo(go_mod), FakeNet(self.RELEASES))

    def test_toolchain_line_replaces_the_minimum_go_line(self):
        self.assertEqual(self.toolchain("go 1.27.0\n\ntoolchain go1.27.5\n"), [])
        [item] = self.toolchain("go 1.26.0\ntoolchain go1.27.1\n")
        self.assertEqual((item.current, item.available), ("1.27.1", "1.27.5"))

    def test_row_is_stable_across_versions_and_every_patch_is_a_signal(self):
        [old] = self.toolchain("go 1.27.0\n")
        releases = {"https://go.dev/dl/?mode=json": [{"version": "go1.27.6", "stable": True}]}
        [new] = watch.check_go_toolchain(self.go_repo("go 1.27.0\n"), FakeNet(releases))
        self.assertEqual((old.key, old.component), (new.key, "Go build version"))
        self.assertEqual((old.signal, new.signal), ("1.27.5", "1.27.6"))

    def test_patch_of_the_current_line_comes_before_a_newer_minor(self):
        releases = [
            {"version": "go1.28.0", "stable": True},
            {"version": "go1.27.5", "stable": True},
            {"version": "go1.26.9", "stable": True},
        ]
        net = FakeNet({"https://go.dev/dl/?mode=json": releases})
        [item] = watch.check_go_toolchain(self.go_repo("go 1.27.0\ntoolchain go1.27.2\n"), net)
        self.assertEqual((item.available, item.signal), ("1.27.5", "1.27.5"))
        self.assertIn("1.28.0 is the newest release, a newer minor line", item.why)
        # On the newest patch of its line, the newer minor is the update.
        [item] = watch.check_go_toolchain(self.go_repo("go 1.27.0\ntoolchain go1.27.5\n"), net)
        self.assertEqual((item.available, item.why.count("newer minor")), ("1.28.0", 0))

    def test_go_line_counts_without_a_toolchain_line(self):
        [item] = self.toolchain("go 1.27.0\n")
        self.assertEqual((item.current, item.where), ("1.27.0", [watch.API_GO_MOD]))

    def test_builder_image_is_compared_as_far_as_its_tag_goes(self):
        go_mod = "go 1.27.0\ntoolchain go1.27.5\n"
        for image in ("1.27-alpine", "1.27.5-alpine", "1"):
            self.assertEqual(watch.check_go_builder(self.go_repo(go_mod, image), None), [], image)
        for image in ("1.26-alpine", "1.28", "1.27.4-alpine"):
            [item] = watch.check_go_builder(self.go_repo(go_mod, image), None)
            self.assertEqual(item.available, "1.27.5", image)

    def test_builder_image_without_a_version_is_a_failure(self):
        with self.assertRaises(watch.WatchError):
            watch.check_go_builder(self.go_repo("go 1.27.0\n", "alpine"), None)


def item(available="2.0", signal="", key="k"):
    return watch.Item(key, "thing", "1.0", available, ["file"], "why | not", signal)


def state_of(**checks):
    return {name: {i.key: i.entry() for i in items} for name, items in checks.items()}


def issue(state, open_=True, failures=None):
    body = watch.render(state, failures or {})
    return {"number": 7, "state": "open" if open_ else "closed", "body": body}


class IssueTests(TestCase):
    def sync(self, results, failures=None, existing=None):
        """Run sync against a repository with at most one issue; return the writes."""
        net = FakeNet({ISSUE_LIST: [existing] if existing else []})
        watch.sync(net, "o/r", results, failures or {})
        return net.sent

    def test_creates_one_issue_with_state(self):
        [(method, url, payload)] = self.sync({"c": [item()]})
        self.assertEqual((method, url), ("POST", ISSUES))
        self.assertEqual(payload["labels"], ["dependencies", "chore", "ci"])
        self.assertIn("why \\| not", payload["body"])
        self.assertEqual(watch.previous_state(payload), state_of(c=[item()]))

    def test_nothing_to_report_creates_nothing(self):
        self.assertEqual(self.sync({"c": []}), [])
        self.assertEqual(self.sync({"c": []}, {"d": "boom"}), [])

    def test_unchanged_issue_is_not_written(self):
        self.assertEqual(self.sync({"c": [item()]}, existing=issue(state_of(c=[item()]))), [])
        crlf = issue(state_of(c=[item()]))
        crlf["body"] = crlf["body"].replace("\n", "\r\n")
        self.assertEqual(self.sync({"c": [item()]}, existing=crlf), [])

    def test_known_item_with_a_new_release_refreshes_the_body_without_a_comment(self):
        sent = self.sync({"c": [item("3.0")]}, existing=issue(state_of(c=[item()])))
        self.assertEqual([s[0] for s in sent], ["PATCH"])
        self.assertEqual(list(sent[0][2]), ["body"])
        self.assertIn("| 3.0 |", sent[0][2]["body"])

    def test_newly_outdated_item_stores_the_state_then_comments_and_reopens(self):
        existing = issue(state_of(c=[item(key="old")]), open_=False)
        sent = self.sync({"c": [item(key="old"), item("3.0")]}, existing=existing)
        self.assertEqual([s[1] for s in sent], [ISSUES + "/7", ISSUES + "/7/comments"])
        self.assertIn("thing: 1.0 → 3.0", sent[1][2]["body"])
        self.assertEqual(sent[0][2]["state"], "open")

    def test_failing_write_does_not_repeat_the_comment(self):
        existing = issue(state_of(c=[item(key="old")]))
        for _ in range(2):
            net = FakeNet({ISSUE_LIST: [existing]}, write_status={"PATCH": 422})
            with self.assertRaises(watch.WatchError):
                watch.sync(net, "o/r", {"c": [item(key="old"), item("3.0")]}, {})
            self.assertEqual([s[0] for s in net.sent], ["PATCH"])

    def test_failing_comment_names_the_items_that_were_not_announced(self):
        existing = issue(state_of(c=[item(key="old")]))
        results = {"c": [item(key="old"), item("3.0", key="new-a"), item("4.0", key="new-b")]}
        net = FakeNet({ISSUE_LIST: [existing]}, write_status={"POST": 403})
        with self.assertRaisesRegex(watch.WatchError, "HTTP 403.*new-a, new-b") as caught:
            watch.sync(net, "o/r", results, {})
        self.assertNotIn("old", str(caught.exception).split("announced")[1])
        # The state was stored first, so the next run does not announce them either.
        self.assertEqual([s[0] for s in net.sent], ["PATCH", "POST"])
        stored = {**existing, "body": net.sent[0][2]["body"]}
        self.assertEqual(self.sync(results, existing=stored), [])

    def test_failing_comment_error_reaches_the_workflow_log(self):
        env = {"GITHUB_TOKEN": "t", "GITHUB_REPOSITORY": "o/r"}
        existing = issue(state_of(c=[item(key="old")]))
        net = FakeNet({ISSUE_LIST: [existing]}, write_status={"POST": 500})
        err = io.StringIO()
        with (
            mock.patch.dict(watch.os.environ, env),
            mock.patch.object(watch, "Net", return_value=net),
            mock.patch.object(watch.time, "sleep"),
            mock.patch.object(
                watch, "run_checks", return_value=({"c": [item(key="old"), item(key="fresh")]}, {})
            ),
            contextlib.redirect_stdout(io.StringIO()),
            contextlib.redirect_stderr(err),
        ):
            self.assertEqual(watch.main(["--update-issue"]), 1)
        self.assertIn("::error::version watch could not update the tracking issue", err.getvalue())
        self.assertIn("not announced by a comment: fresh", err.getvalue())

    def test_long_comment_lists_a_limited_number_of_rows(self):
        items = [item(key=f"k{n}") for n in range(60)]
        sent = self.sync({"c": items}, existing=issue(state_of(c=[])))
        comment = sent[-1][2]["body"]
        self.assertEqual(comment.count("\n- "), watch.COMMENT_ROWS + 1)
        self.assertIn("and 10 more", comment)

    def test_body_over_the_size_limit_drops_rows_but_keeps_the_state(self):
        items = [watch.Item(f"k{n}", "thing", "1", "2", ["f"], "w" * 100) for n in range(40)]
        state = state_of(c=items)
        body = watch.render(state, {}, limit=len(watch.render(state, {})) - 500)
        self.assertLessEqual(len(body), len(watch.render(state, {})) - 500)
        self.assertIn("more rows do not fit into an issue.", body)
        self.assertEqual(watch.previous_state({"body": body}), state)
        with self.assertRaises(watch.WatchError):
            watch.render(state, {}, limit=100)

    def test_changed_signal_comments(self):
        existing = issue(state_of(c=[item("1.1", signal="1.1")]))
        sent = self.sync({"c": [item("1.2", signal="1.2")]}, existing=existing)
        self.assertEqual([s[1] for s in sent], [ISSUES + "/7", ISSUES + "/7/comments"])
        self.assertNotIn("state", sent[0][2])

    def test_closed_by_hand_stays_closed_without_news(self):
        existing = issue(state_of(c=[item()]), open_=False)
        self.assertEqual(self.sync({"c": [item()]}, existing=existing), [])
        [(_, _, payload)] = self.sync({"c": [item("3.0")]}, existing=existing)
        self.assertNotIn("state", payload)

    def test_all_current_closes_the_issue(self):
        [(_, _, payload)] = self.sync({"c": []}, existing=issue(state_of(c=[item()])))
        self.assertEqual((payload["state"], payload["state_reason"]), ("closed", "completed"))
        self.assertIn("Nothing is outdated.", payload["body"])

    def test_closed_issue_refreshes_a_stale_body_only(self):
        stale = issue(state_of(c=[item()]), open_=False)
        [(_, _, payload)] = self.sync({"c": []}, existing=stale)
        self.assertEqual(list(payload), ["body"])
        self.assertEqual(self.sync({"c": []}, existing=issue({}, open_=False)), [])

    def test_incomplete_run_keeps_the_previous_rows_and_state(self):
        existing = issue(state_of(c=[item()]))
        [(method, _, payload)] = self.sync({"d": []}, {"c": "boom"}, existing)
        self.assertEqual(method, "PATCH")
        self.assertEqual(list(payload), ["body"])
        self.assertIn("**Incomplete:**", payload["body"])
        self.assertIn("_from the last successful run of this check_", payload["body"])
        self.assertEqual(watch.previous_state(payload)["c"], state_of(c=[item()])["c"])
        # Checks that did run still report what is new.
        sent = self.sync({"d": [item(key="other")]}, {"c": "boom"}, existing)
        self.assertEqual([s[1] for s in sent], [ISSUES + "/7", ISSUES + "/7/comments"])
        self.assertEqual(sorted(watch.previous_state(sent[0][2])), ["c", "d"])

    def test_incomplete_run_with_nothing_known_marks_the_issue_but_keeps_it(self):
        for open_ in (True, False):
            existing = issue(state_of(c=[item()]), open_=open_)
            [(_, _, payload)] = self.sync({"c": []}, {"d": "boom"}, existing)
            self.assertEqual(list(payload), ["body"])
            self.assertIn("**Incomplete:**", payload["body"])
            self.assertNotIn("thing", payload["body"])

    def test_state_survives_markup_in_values(self):
        tricky = watch.Item("k", "c", "1", "2", ["f"], "a --> b <br> | c")
        body = watch.render(state_of(c=[tricky]), {})
        self.assertEqual(body.splitlines()[1].count("-->"), 1)
        self.assertEqual(watch.previous_state({"body": body}), state_of(c=[tricky]))

    def test_unreadable_previous_state_counts_as_empty(self):
        for state in ('{"c": {"k": "2.0"}}', "[]", "{"):
            body = f"{watch.MARKER}\n<!-- version-watch-state: {state} -->"
            self.assertEqual(watch.previous_state({"body": body}), {})

    def test_finds_only_the_marked_issue(self):
        net = FakeNet(
            {
                ISSUE_LIST: [
                    {"number": 1, "body": None},
                    {"number": 2, "body": watch.MARKER, "pull_request": {}},
                    {"number": 3, "body": watch.MARKER},
                ]
            }
        )
        self.assertEqual(watch.tracking_issue(net, ISSUES)["number"], 3)

    def test_finds_the_issue_on_a_later_page(self):
        page = ISSUE_LIST[:-1] + "{}"
        net = FakeNet(
            {
                page.format(1): [{"number": n, "body": ""} for n in range(100)],
                page.format(2): [{"number": 200, "body": watch.MARKER}],
            }
        )
        self.assertEqual(watch.tracking_issue(net, ISSUES)["number"], 200)
        net = FakeNet({page.format(1): [{"number": 1, "body": ""}] * 100, page.format(2): []})
        self.assertIsNone(watch.tracking_issue(net, ISSUES))


class CheckTests(RepoCase):
    def test_node_major_and_lts(self):
        def check(nvmrc, *entries):
            repo = self.repo({watch.NVMRC: nvmrc})
            net = FakeNet({"https://nodejs.org/dist/index.json": list(entries)})
            return watch.check_node(repo, net)

        entry = json.loads
        old = entry('{"version": "v24.9.0", "lts": "Krypton"}')
        new = entry('{"version": "v25.1.0", "lts": false}')
        self.assertEqual(check("24\n", old), [])
        [item] = check("24\n", old, new)
        self.assertEqual((item.available, item.signal), ("25", "25 lts=False"))
        self.assertIn("not yet an LTS", item.why)
        new["lts"] = "Lithium"
        [item] = check("24\n", old, new)
        self.assertNotIn("LTS", item.why)
        with self.assertRaises(watch.WatchError):
            check("26\n", old, new)

    README = """\
| Image | Architecture | YAML Label | Included Software |
| ---- | ---- | ---- | ---- |
| Ubuntu 26.04<br>![Endpoint Badge](https://img.example.test/a?x=1) | x64 | \
`ubuntu-latest` or `ubuntu-26.04` | [u] |
| Ubuntu 28.04 <sup>beta</sup> | x64 | `ubuntu-28.04` | [u] |
| Ubuntu 26.04 Arm64 | arm64 | `ubuntu-26.04-arm` | [u] |
| Ubuntu Slim | x64 | `ubuntu-slim` | [u] |
| macOS 15 | x64 | `macos-15` | [m] |
"""

    def runner(self, readme, current="24.04"):
        repo = self.repo({".github/workflows/a.yml": f"    runs-on: ubuntu-{current}\n"})
        return watch.check_runner(repo, FakeNet({watch.RUNNER_IMAGES_README: readme}))

    def test_runner_follows_ubuntu_latest_and_ignores_beta_and_arm_images(self):
        [item] = self.runner(self.README)
        self.assertEqual((item.current, item.available), ("ubuntu-24.04", "ubuntu-26.04"))
        self.assertEqual(self.runner(self.README, "26.04"), [])

    def test_runner_without_a_latest_row_uses_rows_not_marked_beta_or_preview(self):
        readme = self.README.replace("`ubuntu-latest` or ", "")
        readme = readme.replace(
            "| x64 | `ubuntu-26.04` |", "| x64 <sup>preview</sup> | `ubuntu-26.04` |"
        )
        readme += "| Ubuntu 24.04 | x64 | `ubuntu-24.04` | [u] |\n"
        [item] = self.runner(readme, "22.04")
        self.assertEqual(item.available, "ubuntu-24.04")

    def test_runner_table_in_an_unknown_format_is_a_failure(self):
        for readme in (
            "no table",
            "| Image | Label |\n| - | - |\n| Ubuntu 26.04 | `ubuntu-26.04` |",
            "| Image | YAML Label |\n| - | - |\n| Ubuntu | `ubuntu-slim` |",
            "| Image | YAML Label |\n| - | - |\n| Ubuntu <sup>beta</sup> | `ubuntu-30.04` |",
        ):
            with self.assertRaises(watch.WatchError, msg=readme):
                self.runner(readme)

    def test_debian_release(self):
        repo = self.repo({"services/api/Dockerfile": f"FROM debian:trixie-slim@{DIGEST}\n"})
        url = "https://deb.debian.org/debian/dists/stable/Release"
        self.assertEqual(watch.check_debian(repo, FakeNet({url: "Codename: trixie\n"})), [])
        [item] = watch.check_debian(repo, FakeNet({url: "Codename: forky\n"}))
        self.assertEqual((item.current, item.available), ("trixie", "forky"))

    def test_image_variant_ignores_tags_of_another_shape(self):
        compose_text = "services:\n  s:\n    image: o/s:2.0.0-legacycpu@" + DIGEST + "\n"
        repo = self.repo({watch.COMPOSE_FILE: compose_text})
        tags = ["2.0.0", "2.0.0-legacycpu", "20261201", "2.1", "3.0.0-rc1", "latest", "1.9.9"]
        self.assertEqual(
            watch.check_tag_variants(repo, FakeNet({tags_url("o/s"): {"tags": tags}})), []
        )
        tags.append("2.0.1")
        [item] = watch.check_tag_variants(repo, FakeNet({tags_url("o/s"): {"tags": tags}}))
        self.assertEqual((item.key, item.available), ("variant-s", "2.0.1"))

    def test_image_variant_missing_for_the_newest_release(self):
        compose_text = "services:\n  s:\n    image: o/s:v1.2-legacycpu\n  t:\n    image: o/t:v1\n"
        repo = self.repo({watch.COMPOSE_FILE: compose_text})
        answers = {tags_url("o/s"): {"tags": ["v1.2", "v1.2-legacycpu", "v1.3", "latest"]}}
        [item] = watch.check_tag_variants(repo, FakeNet(answers))
        self.assertEqual((item.current, item.available), ("v1.2-legacycpu", "v1.3"))
        answers = {tags_url("o/s"): {"tags": ["v1.3", "v1.3-legacycpu", "v1.2-legacycpu"]}}
        self.assertEqual(watch.check_tag_variants(repo, FakeNet(answers)), [])

    def test_invalid_copied_sources(self):
        header = "module\tversion\tdirectory\n"
        row = "example.org/m\tv1.0.0\tinternal/m\n"
        for text, error in [
            ("wrong\n" + row, "header"),
            (header, "no copied"),
            (header + "a\tb\n", "expected"),
            (header + "a\t\tc\n", "expected"),
            (header + row * 2, "duplicate"),
            (header + row.replace("internal", ".."), "invalid repository"),
            (header + row.replace("internal", ""), "invalid repository"),
        ]:
            with self.subTest(text=text), self.assertRaisesRegex(watch.WatchError, error):
                watch.copied_go_pins(self.repo({watch.COPIED_SOURCES: text}))

    def test_copied_go_source_tracks_same_path_and_new_majors(self):
        module = "example.org/m"
        directory = "internal/m"
        repo = self.repo(
            {
                watch.COPIED_SOURCES: f"module\tversion\tdirectory\n{module}\tv1.1.0\t{directory}\n",
                "internal/m/a.go": f"// Copied from {module} v1.1.0 (file)\n",
            }
        )
        base = "https://proxy.golang.org/example.org/m"
        answers = {base + "/@v/list": "v1.1.0\nv1.2.0\n", base + "/v2/@v/list": (404, "")}
        [item] = watch.check_copied_go(repo, FakeNet(answers))
        self.assertEqual(item.available, "v1.2.0")
        answers[base + "/v2/@v/list"] = "v2.0.0\n"
        answers[base + "/v3/@v/list"] = (404, "")
        [item] = watch.check_copied_go(repo, FakeNet(answers))
        self.assertEqual(item.available, "v2.0.0")

    def test_visualizer_requires_matching_script_and_stylesheet(self):
        text = " ".join(
            f"https://unpkg.com/leaflet@1.2.3/dist/leaflet.{ext}" for ext in ("css", "js")
        )
        net = FakeNet({"https://registry.npmjs.org/leaflet/latest": {"version": "1.3.0"}})
        [item] = watch.check_visualizer(self.repo({watch.VISUALIZER: text}), net)
        self.assertEqual((item.current, item.available), ("1.2.3", "1.3.0"))
        with self.assertRaises(watch.WatchError):
            watch.check_visualizer(
                self.repo({watch.VISUALIZER: text.replace("1.2.3", "1.2.4", 1)}), net
            )

    def test_basemap_assets(self):
        manifest = {"upstreamRepo": "o/assets", "commit": SHA_PINNED, "spriteVersion": "v9"}
        repo = self.repo({watch.BASEMAP_MANIFEST: json.dumps(manifest)})
        api = "https://api.github.com/repos/o/assets/"
        answers = {
            api + "contents/sprites": [{"type": "dir", "name": "v9"}],
            api + "commits?path=fonts&per_page=1": [{"sha": SHA_PINNED}],
            api + "commits?path=sprites/v9&per_page=1": [{"sha": SHA_NEXT}],
            api + f"compare/{SHA_PINNED}...{SHA_PINNED}": {"status": "identical"},
            api + f"compare/{SHA_NEXT}...{SHA_PINNED}": {"status": "behind"},
        }
        [item] = watch.check_basemap_assets(repo, FakeNet(answers))
        self.assertEqual(item.available, f"{SHA_NEXT[:7]} (sprites/v9)")
        answers[api + f"compare/{SHA_NEXT}...{SHA_PINNED}"] = {"status": "ahead"}
        self.assertEqual(watch.check_basemap_assets(repo, FakeNet(answers)), [])
        answers[api + "contents/sprites"].extend(
            [{"type": "dir", "name": "v10"}, {"type": "dir", "name": "v11-beta"}]
        )
        [item] = watch.check_basemap_assets(repo, FakeNet(answers))
        self.assertEqual((item.current, item.available), ("v9", "v10"))
        answers[api + "contents/sprites"].pop(0)
        answers[api + "commits?path=sprites/v9&per_page=1"] = []
        answers[api + f"compare/{SHA_PINNED}...{SHA_PINNED}"] = {"status": "behind"}
        changes, successor = watch.check_basemap_assets(repo, FakeNet(answers))
        self.assertIn("fonts", changes.available)
        self.assertIn("removed", successor.why)
        answers[api + "commits?path=fonts&per_page=1"] = []
        with self.assertRaises(watch.WatchError):
            watch.check_basemap_assets(repo, FakeNet(answers))

    def test_workflow_python(self):
        workflow = (
            '      - with:\n          python-version: "3.12"\n          python-version: 3.15\n'
        )
        repo = self.repo({".github/workflows/a.yml": workflow})
        [item] = watch.check_workflow_python(repo, FakeNet(python_answers()))
        self.assertEqual(
            (item.key, item.current, item.available), ("ci-python-3.12", "3.12", "3.15")
        )
        self.assertEqual(watch.check_workflow_python(self.repo({"a.txt": ""}), None), [])

    def test_pin_formats_tolerate_common_spellings(self):
        dockerfile = (
            "from --platform=$BUILDPLATFORM debian:trixie-slim AS a\n"
            "FROM --platform=linux/amd64 python:3.13-slim\n"
            "copy --from=o/r:v1 /a /a\n"
            "COPY --chown=1:1 \\\n  --from=o/s:v2 /b /b\n"
        )
        repo = self.repo({"Dockerfile": dockerfile})
        self.assertEqual(sorted(repo.occurrences(watch.DOCKERFILES, watch.DEBIAN_RE)), ["trixie"])
        self.assertEqual(watch.ml_python(dockerfile), "3.13")
        self.assertEqual(
            sorted(repo.occurrences(watch.DOCKERFILES, watch.COPY_FROM_RE)), ["o/r:v1", "o/s:v2"]
        )
        workflow = (
            "    runs-on: ubuntu-22.04\n"
            "    runs-on: [ubuntu-24.04]\n"
            "    runs-on: [self-hosted, ubuntu-26.04, x]\n"
            '    runs-on: "ubuntu-28.04"\n'
            "    # runs-on: ubuntu-30.04\n"
            "    runs-on: macos-15\n"
        )
        repo = self.repo({".github/workflows/a.yml": workflow})
        self.assertEqual(
            sorted(repo.occurrences(watch.WORKFLOWS, watch.RUNNER_RE)),
            ["22.04", "24.04", "26.04", "28.04"],
        )

    def test_arm_and_other_suffixed_runner_labels_are_not_read_as_the_x64_label(self):
        workflow = (
            "    runs-on: ubuntu-24.04-arm\n"
            "    runs-on: [ubuntu-22.04-arm, self-hosted]\n"
            '    runs-on: "ubuntu-24.04-arm"\n'
            "    runs-on: ubuntu-26.04  # newest\n"
            "    runs-on: [ubuntu-22.04, ubuntu-24.04-arm]\n"
        )
        repo = self.repo({".github/workflows/a.yml": workflow})
        self.assertEqual(
            sorted(repo.occurrences(watch.WORKFLOWS, watch.RUNNER_RE)), ["22.04", "26.04"]
        )

    def test_debian_images_by_their_full_name(self):
        dockerfile = (
            "FROM docker.io/library/debian:trixie-slim\n"
            "FROM library/debian:bookworm\n"
            "FROM docker.io/debian:bullseye AS b\n"
            "FROM example.test/debian:forky\n"
            "FROM debian:sid@sha256:abc\n"
        )
        repo = self.repo({"Dockerfile": dockerfile})
        self.assertEqual(
            sorted(repo.occurrences(watch.DOCKERFILES, watch.DEBIAN_RE)),
            ["bookworm", "bullseye", "sid", "trixie"],
        )

    def test_a_variable_in_copy_from_is_a_failure_not_a_skip(self):
        for ref in ("${BROUTER_IMAGE}", "$IMAGE", "ghcr.io/a/r:${VERSION}", "${REGISTRY}/a/r:v1"):
            repo = self.repo(
                {
                    watch.COMPOSE_FILE: "services:\n  r:\n    image: ghcr.io/a/r:v1.8.0\n",
                    "services/api/Dockerfile": f"COPY --link --from={ref} /r /r\n",
                }
            )
            with self.assertRaisesRegex(watch.WatchError, "holds a variable"):
                watch.check_copied_images(repo, FakeNet({}))
        # A build stage name is no image and stays out.
        stage = self.repo(
            {
                watch.COMPOSE_FILE: "services:\n  r:\n    image: ghcr.io/a/r:v1.8.0\n",
                "Dockerfile": "COPY --from=builder /a /a\n",
            }
        )
        self.assertEqual(watch.check_copied_images(stage, FakeNet({})), [])

    def test_copy_from_flags_are_accepted(self):
        text = (
            "COPY --link --from=o/r:v1 /a /a\n"
            "COPY --from=o/s:v2 --link /b /b\n"
            "COPY --from=x /c /c\n"
        )
        repo = self.repo({"Dockerfile": text})
        self.assertEqual(
            sorted(repo.occurrences(watch.DOCKERFILES, watch.COPY_FROM_RE)), ["o/r:v1", "o/s:v2"]
        )


class NetTests(TestCase):
    class Response:
        status = 200
        headers = {}

        def __init__(self, body=b"{}"):
            self.body = body

        def read(self):
            return self.body

        def __enter__(self):
            return self

        def __exit__(self, *exc):
            return False

    def test_rate_limit_and_server_errors_are_retried(self):
        net = watch.Net()
        calls = [
            urllib.error.HTTPError("u", 429, "slow down", {}, None),
            urllib.error.HTTPError("u", 503, "later", {}, None),
            self.Response(b"ok"),
        ]
        with (
            mock.patch.object(urllib.request, "urlopen", side_effect=calls) as opened,
            mock.patch.object(watch.time, "sleep") as sleep,
        ):
            self.assertEqual(net.request("https://example.test/")[2], b"ok")
        self.assertEqual((opened.call_count, sleep.call_count), (3, 2))

    def test_lookups_give_up_and_client_errors_are_returned(self):
        net = watch.Net()
        failing = urllib.error.HTTPError("u", 503, "later", {}, None)
        with (
            mock.patch.object(urllib.request, "urlopen", side_effect=failing) as opened,
            mock.patch.object(watch.time, "sleep"),
            self.assertRaises(watch.WatchError),
        ):
            net.request("https://example.test/")
        self.assertEqual(opened.call_count, 3)
        missing = urllib.error.HTTPError("u", 404, "no", {}, None)
        with mock.patch.object(urllib.request, "urlopen", side_effect=missing):
            self.assertEqual(net.request("https://example.test/")[0], 404)

    def throttled(self, code, retry_after=None):
        headers = {} if retry_after is None else {"Retry-After": retry_after}
        return urllib.error.HTTPError("u", code, "slow down", headers, None)

    def test_retry_after_is_honoured_for_rate_limits(self):
        for code in (429, 403):
            net = watch.Net()
            calls = [self.throttled(code, "7"), self.Response(b"ok")]
            with (
                mock.patch.object(urllib.request, "urlopen", side_effect=calls),
                mock.patch.object(watch.time, "sleep") as sleep,
            ):
                self.assertEqual(net.request("https://example.test/")[2], b"ok")
            sleep.assert_called_once_with(7)

    def test_a_403_without_retry_after_is_final(self):
        with (
            mock.patch.object(
                urllib.request, "urlopen", side_effect=self.throttled(403)
            ) as opened,
            mock.patch.object(watch.time, "sleep") as sleep,
        ):
            self.assertEqual(watch.Net().request("https://example.test/")[0], 403)
        self.assertEqual((opened.call_count, sleep.call_count), (1, 0))

    def test_a_retry_after_beyond_the_cap_is_not_waited_for(self):
        wait = str(watch.RETRY_AFTER_CAP_SECONDS + 1)
        with (
            mock.patch.object(
                urllib.request, "urlopen", side_effect=self.throttled(429, wait)
            ) as opened,
            mock.patch.object(watch.time, "sleep") as sleep,
            self.assertRaisesRegex(watch.WatchError, f"HTTP 429, retry after {wait} s"),
        ):
            watch.Net().request("https://example.test/")
        self.assertEqual((opened.call_count, sleep.call_count), (1, 0))
        self.assertEqual(watch.retry_after({"Retry-After": "Wed, 21 Oct 2026 07:28:00 GMT"}), None)
        self.assertEqual(watch.retry_after({"Retry-After": "\u00b2"}), None)
        self.assertEqual(watch.retry_after(None), None)

    def test_no_sleep_before_a_retry_that_would_end_after_the_deadline(self):
        net = watch.Net()
        net.deadline = 100.0
        failing = urllib.error.HTTPError("u", 503, "later", {}, None)
        with (
            mock.patch.object(watch.time, "monotonic", return_value=98.0),
            mock.patch.object(urllib.request, "urlopen", side_effect=failing) as opened,
            mock.patch.object(watch.time, "sleep") as sleep,
            self.assertRaises(watch.WatchError) as caught,
        ):
            net.request("https://example.test/")
        self.assertEqual((opened.call_count, sleep.call_count), (1, 0))
        # The real last error stays visible next to the note about the budget.
        self.assertIn("HTTP 503", str(caught.exception))
        self.assertIn("time budget", str(caught.exception))
        # A retry that still fits is made.
        with (
            mock.patch.object(watch.time, "monotonic", return_value=90.0),
            mock.patch.object(
                urllib.request, "urlopen", side_effect=[failing, self.Response(b"ok")]
            ),
            mock.patch.object(watch.time, "sleep") as sleep,
        ):
            self.assertEqual(net.request("https://example.test/")[2], b"ok")
        sleep.assert_called_once_with(5)

    def test_posts_are_not_retried_but_patches_are(self):
        failing = urllib.error.HTTPError("u", 503, "later", {}, None)
        for method, calls in (("POST", 1), ("PATCH", 3)):
            with (
                mock.patch.object(urllib.request, "urlopen", side_effect=failing) as opened,
                mock.patch.object(watch.time, "sleep"),
                self.assertRaises(watch.WatchError),
            ):
                watch.Net().request("https://example.test/", method=method, body=b"{}")
            self.assertEqual(opened.call_count, calls, method)

    def test_lookups_stop_when_the_time_budget_is_used_up(self):
        net = watch.Net()
        net.deadline = 100.0
        with (
            mock.patch.object(watch.time, "monotonic", side_effect=[99.0, 101.0]),
            mock.patch.object(
                urllib.request, "urlopen", side_effect=urllib.error.URLError("down")
            ) as opened,
            mock.patch.object(watch.time, "sleep"),
            self.assertRaisesRegex(watch.WatchError, "time budget"),
        ):
            net.request("https://example.test/")
        self.assertEqual(opened.call_count, 1)

    def test_the_network_guard_stops_every_way_in(self):
        with self.assertRaises(NetworkAccess):
            socket.create_connection(("example.test", 80))
        with self.assertRaises(NetworkAccess):
            socket.socket().connect_ex(("127.0.0.1", 9))
        # A failure row must not hide the access.
        with self.assertRaises(NetworkAccess):
            watch.run_checks(None, None, [("c", lambda repo, net: socket.getaddrinfo("x", 80))])

    def test_authorization_is_not_forwarded_on_redirect(self):
        with mock.patch.object(
            urllib.request, "urlopen", return_value=self.Response()
        ) as opened:
            watch.Net().request("https://example.test/", auth="secret")
        request = opened.call_args.args[0]
        self.assertNotIn("Authorization", request.headers)
        self.assertEqual(request.unredirected_hdrs["Authorization"], "Bearer secret")

    def test_github_token_goes_to_the_github_api_only(self):
        net = watch.Net("secret")
        with mock.patch.object(
            urllib.request, "urlopen", return_value=self.Response()
        ) as opened:
            net.text("https://api.github.com/x")
            net.text("https://raw.githubusercontent.com/x")
        requests = [c.args[0] for c in opened.call_args_list]
        self.assertEqual([r.has_header("Authorization") for r in requests], [True, False])

    def test_expired_registry_token_is_renewed_once(self):
        net = FakeNet({})
        net.tokens["docker.io", "o/r"] = "expired"
        seen = []

        def respond(url, headers=None, auth=None, method="GET", body=None):
            seen.append(auth)
            if "/token?" in url:
                return 200, {}, b'{"token": "fresh"}'
            return (200, {}, b'{"tags": ["v1"]}') if auth == "fresh" else (401, {}, b"")

        with mock.patch.object(net, "request", respond):
            self.assertEqual(net.tags("docker.io", "o/r"), ["v1"])
        self.assertEqual(seen, ["expired", None, "fresh"])
        with mock.patch.object(net, "request", lambda *a, **k: (401, {}, b"")):
            with self.assertRaises(watch.WatchError):
                net.registry_get("docker.io", "o/other", "/v2/o/other/tags/list")


class MainTests(TestCase):
    def run_main(self, failures):
        out, err = io.StringIO(), io.StringIO()
        with (
            mock.patch.object(watch, "run_checks", return_value=({"c": [item()]}, failures)),
            contextlib.redirect_stdout(out),
            contextlib.redirect_stderr(err),
        ):
            return watch.main([]), out.getvalue(), err.getvalue()

    def test_failed_checks_turn_the_run_red(self):
        code, out, err = self.run_main({"d": "WatchError: boom"})
        self.assertEqual(code, 1)
        self.assertIn("::error::version watch check 'd' failed: WatchError: boom", err)
        self.assertIn("**Incomplete:**", out)

    def test_failing_issue_update_prints_an_error_line_not_a_traceback(self):
        out, err = io.StringIO(), io.StringIO()
        env = {"GITHUB_TOKEN": "t", "GITHUB_REPOSITORY": "o/r"}
        with (
            mock.patch.dict(watch.os.environ, env),
            mock.patch.object(watch, "run_checks", return_value=({"c": [item()]}, {})),
            mock.patch.object(
                watch, "sync", side_effect=watch.WatchError("PATCH failed: HTTP 422")
            ),
            contextlib.redirect_stdout(out),
            contextlib.redirect_stderr(err),
        ):
            code = watch.main(["--update-issue"])
        self.assertEqual(code, 1)
        self.assertIn("::error::version watch could not update the tracking issue", err.getvalue())
        self.assertIn("HTTP 422", err.getvalue())
        self.assertNotIn("Traceback", err.getvalue())

    def test_failed_checks_keep_their_position_in_the_table(self):
        first, last = watch.CHECKS[0][0], watch.CHECKS[-1][0]
        previous = state_of(**{first: [item(key="a")], last: [item(key="z")]})
        state = watch.merged_state({last: [item(key="z")]}, {first: "boom"}, previous)
        self.assertEqual(list(state), [first, last])

    def test_help_names_the_creator_filter(self):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), self.assertRaises(SystemExit):
            watch.main(["--help"])
        self.assertIn("github-actions[bot]", out.getvalue().replace("\n", " "))

    def test_complete_run_is_green(self):
        code, out, err = self.run_main({})
        self.assertEqual((code, err), (0, ""))
        self.assertIn("| thing | 1.0 | 2.0 |", out)


class TrackedFilesTests(TestCase):
    """A changed pin format has to fail here, not in the weekly run."""

    def test_pins_are_readable(self):
        repo = watch.Repo(REPO_ROOT)
        dockerfile = repo.read(watch.ML_DOCKERFILE)
        watch.ml_python(dockerfile)
        watch.torch_pins(repo)
        requirements = repo.read(watch.ML_REQUIREMENTS)
        watch.granite_pin(requirements)
        images = watch.compose_images(repo)
        tags = {name.removeprefix("library/"): tag for _, name, tag, _ in images.values()}
        for rule in watch.parse_ignores(repo):
            if rule["ecosystem"] == "docker-compose":
                self.assertRegex(tags[rule["name"]], watch.TAG_RE)
        # An empty list would let the loop below pass without checking anything.
        self.assertTrue(watch.ml_ignores(repo))
        for rule in watch.ml_ignores(repo):
            watch.requirement(requirements, rule["name"])
        for service in watch.MANUAL_MAJOR_SERVICES:
            self.assertRegex(images[service][2], watch.TAG_RE)
        self.assertTrue(watch.workflow_tool_pins(repo))
        manifest = json.loads(repo.read(watch.BASEMAP_MANIFEST))
        self.assertLessEqual({"upstreamRepo", "commit", "spriteVersion"}, set(manifest))
        watch.require_release(repo.read(watch.NVMRC).strip(), watch.NVMRC)
        # Reads both Go pins; needs no lookup.
        watch.check_go_builder(repo, None)
        watch.visualizer_version(repo)
        self.assertTrue(watch.copied_go_pins(repo))
        go_mods = repo.matching(watch.GO_MODS)
        self.assertTrue(any(watch.go_direct_requirements(repo.read(f)) for f in go_mods))

    def test_every_ignore_rule_is_looked_up_or_listed(self):
        repo = watch.Repo(REPO_ROOT)
        rules = watch.parse_ignores(repo)
        self.assertTrue(rules)
        ml, compose = ("pip", "/services/ml"), ("docker-compose", "/")
        by_scope = {}
        for rule in rules:
            by_scope.setdefault((rule["ecosystem"], rule["directory"]), []).append(rule["name"])
        # The rules the lookups read are exactly the rules of their scope ...
        self.assertTrue(by_scope[ml] and by_scope[compose])
        self.assertEqual([r["name"] for r in watch.ml_ignores(repo)], by_scope[ml])
        self.assertEqual([r["name"] for r in watch.compose_ignores(repo)], by_scope[compose])
        # ... and every other rule is a row, while those two scopes are not.
        listed = {i.key for i in watch.check_ignore_rules(repo, None)}
        expected = {
            f"ignore-{ecosystem}-{directory}-{name}"
            for (ecosystem, directory), names in by_scope.items()
            if (ecosystem, directory) not in (ml, compose)
            for name in names
        }
        self.assertEqual(listed, expected)

    def test_update_types_of_the_ml_rules_have_a_version_to_work_on(self):
        requirements = watch.Repo(REPO_ROOT).read(watch.ML_REQUIREMENTS)
        for rule in watch.ml_ignores(watch.Repo(REPO_ROOT)):
            if rule.get("update-types"):
                spec = watch.requirement(requirements, rule["name"])[0]
                self.assertTrue(watch.pinned_version(spec), rule)

    def test_every_watched_pin_format_still_matches_something(self):
        repo = watch.Repo(REPO_ROOT)
        ci_images = repo.occurrences(watch.WORKFLOWS, watch.CI_IMAGE_RE)
        self.assertTrue(ci_images)
        for ref in ci_images:
            self.assertRegex(watch.split_image(ref)[3] or "", r"^sha256:[0-9a-f]{64}$", ref)
        for pattern, files in (
            (watch.COPY_FROM_RE, watch.DOCKERFILES),
            (watch.DEBIAN_RE, watch.DOCKERFILES),
            (watch.GO_VERSION_FILE_RE, watch.WORKFLOWS),
            (watch.PYTHON_VERSION_RE, watch.WORKFLOWS),
            (watch.RUNNER_RE, watch.WORKFLOWS),
        ):
            self.assertTrue(repo.occurrences(files, pattern), pattern)
        for path in repo.occurrences(watch.WORKFLOWS, watch.GO_VERSION_FILE_RE):
            watch.go_version(repo, path)


if __name__ == "__main__":
    main()

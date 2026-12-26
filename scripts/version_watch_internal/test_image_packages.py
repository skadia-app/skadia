"""Offline checks for package snapshots from the image builds."""

import contextlib
import io
import sys
import tempfile
from pathlib import Path
from unittest import TestCase, mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from version_watch_internal import image_packages as packages  # noqa: E402
from version_watch_internal.checks import run_checks  # noqa: E402
from version_watch_internal.report import merged_state, render, sync  # noqa: E402
from version_watch_internal.policy import WatchError  # noqa: E402


def release_listing(*versions):
    return " ".join(f'href="ffmpeg-{version}.tar.xz"' for version in versions)


def policy(name, current, available):
    return f"{name}:\n  Installed: {current}\n  Candidate: {available}\n  Version table:\n *** {current} 100\n"


SAMPLE = (
    "3\n"
    + policy("ffmpeg", "7:7.1.6-1", "7:7.1.6-1")
    + policy("libjxl0.11", "0.11.2-0.1~deb13u3", "0.11.2-0.1~deb13u4")
    + policy("liba", "1:1.0", "2.0")
    + "END\n"
)


class PackageTests(TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        for service in ("api", "ml"):
            (self.root / f"{service}.txt").write_text(SAMPLE)

    def test_debian_revision_but_neither_same_version_nor_epoch_downgrade(self):
        [row] = packages.updates(self.root, "api")
        self.assertIn("libjxl0.11", row.component)
        self.assertEqual(row.current, "0.11.2-0.1~deb13u3")
        self.assertEqual(row.available, "0.11.2-0.1~deb13u4")
        self.assertNotEqual(row.key, packages.updates(self.root, "ml")[0].key)

    def test_incomplete_duplicate_or_unsafe_input_is_not_current(self):
        for bad in (
            "",
            "0\n",
            SAMPLE[:-80],
            SAMPLE.split("Candidate: 2.0")[0] + "Candidate: 2",
            SAMPLE.replace("liba:", "ffmpeg:"),
            SAMPLE.replace("2.0", "2.0|bad"),
            SAMPLE.replace("Candidate:", "Missing:"),
        ):
            with self.subTest(bad=bad), self.assertRaises(WatchError):
                packages.parse(bad)

    def test_stable_releases_only_and_unchanged_series_stays_quiet(self):
        listing = release_listing("17.3", "17.3.1", "18.0-rc1")
        [row] = packages.series(self.root, "ffmpeg", packages.latest_ffmpeg(listing))
        self.assertEqual((row.current, row.available, row.signal), ("7.1", "17.3", "17.3"))
        self.assertEqual(len(row.where), 2)
        self.assertEqual(packages.series(self.root, "libjxl", "v0.11.9"), [])
        with self.assertRaises(WatchError):
            packages.latest_ffmpeg("no releases")

    def test_codec_versions_are_independent_of_debian_updates(self):
        (self.root / "ml.txt").write_text(SAMPLE.replace("0.11.2", "0.12.0"))
        rows = packages.series(self.root, "libjxl", "v0.13.0")
        self.assertEqual({row.current for row in rows}, {"0.11", "0.12"})
        self.assertTrue(all(row.signal == "0.13" for row in rows))
        (self.root / "ml.txt").write_text(SAMPLE.replace("libjxl0.11", "libjxl-dev"))
        with self.assertRaises(WatchError):
            packages.series(self.root, "libjxl", "v0.13.0")

    def test_missing_inventory_preserves_previous_results_and_other_service(self):
        net = mock.Mock()
        net.text.return_value = release_listing("17.3")
        net.github.return_value = {"tag_name": "v0.13.0"}
        checks = packages.checks(self.root)
        results, failures = run_checks(None, net, checks)
        self.assertFalse(failures)
        previous = merged_state(results, failures, {})
        (self.root / "ml.txt").unlink()
        results, failures = run_checks(None, net, checks)
        self.assertEqual(set(results), {"API Debian packages"})
        self.assertEqual(set(failures), {"ML Debian packages", "FFmpeg series", "libjxl series"})
        self.assertEqual(merged_state(results, failures, previous), previous)

    def test_report_bounds_the_table_and_logs_every_update(self):
        count = packages.MAX_ROWS + 2
        (self.root / "api.txt").write_text(
            f"{count}\n" + "".join(policy(f"pkg{i:03}", "1", "2") for i in range(count)) + "END\n"
        )
        log = io.StringIO()
        with contextlib.redirect_stderr(log):
            rows = packages.updates(self.root, "api")
        self.assertEqual(len(rows), packages.MAX_ROWS + 1)
        self.assertEqual(rows[-1].available, "2")
        self.assertEqual(len(log.getvalue().splitlines()), count)

        snapshot = self.root / "api.txt"
        newer = snapshot.read_text().replace(
            policy(f"pkg{count - 1:03}", "1", "2"), policy(f"pkg{count - 1:03}", "1", "3")
        )
        snapshot.write_text(newer)
        with contextlib.redirect_stderr(io.StringIO()):
            changed = packages.updates(self.root, "api")
        self.assertEqual(changed[:-1], rows[:-1])
        self.assertNotEqual(changed[-1].signal, rows[-1].signal)

    def test_only_new_candidates_reopen_an_issue_across_the_display_limit(self):
        def results(candidates):
            text = "".join(policy(name, "1", version) for name, version in candidates.items())
            (self.root / "api.txt").write_text(f"{len(candidates)}\n{text}END\n")
            with contextlib.redirect_stderr(io.StringIO()):
                return {"api": packages.updates(self.root, "api")}

        candidates = {"aaa": "2", "bbb": "2", "ccc": "2"}
        with mock.patch.object(packages, "MAX_ROWS", 1):
            state = merged_state(results(candidates), {}, {})
            for changes, reopen in (
                ({"aaa": "1"}, False),  # bbb moves into the table
                ({"ccc": "1"}, False),  # only the hidden count drops
                ({"ccc": "3"}, True),
                ({"ddd": "2"}, True),
            ):
                net = mock.Mock()
                net.pages.return_value = [
                    {"number": 7, "state": "closed", "body": render(state, {})}
                ]
                sync(net, "o/r", results(candidates | changes), {})
                patch = net.send.call_args_list[0].args[2]
                self.assertEqual(patch.get("state") == "open", reopen, changes)
                self.assertEqual(net.send.call_count, 2 if reopen else 1)

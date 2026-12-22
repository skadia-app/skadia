#!/usr/bin/env python3
"""Regression tests for coverage diff parsing; no repository changes required."""

import runpy
import subprocess
import sys
import unittest
from pathlib import Path
from unittest.mock import patch


changed_lines = runpy.run_path(
    str(Path(__file__).with_name("coverage-report.py"))
)["changed_lines"]


class ChangedLinesTest(unittest.TestCase):
    def parse_diff(self, data: bytes) -> dict[str, set[int]]:
        run = subprocess.run

        def git_diff_fixture(args, **kwargs):
            self.assertEqual(args[0], "git")
            self.assertIn("--unified=0", args)
            # Keep subprocess's real decoding, without Git or filesystem writes.
            return run(
                [sys.executable, "-c", f"import sys; sys.stdout.buffer.write({data!r})"],
                **kwargs,
            )

        with patch("subprocess.run", side_effect=git_diff_fixture):
            return changed_lines("base")

    def test_non_utf8_removed_line_keeps_changed_code_lines(self):
        data = (
            b"diff --git a/config/lookup.dat b/config/lookup.dat\n"
            b"--- a/config/lookup.dat\n+++ b/config/lookup.dat\n"
            b"@@ -1 +1 @@\n-angle 10\xb0\n+angle 10 degrees\n"
            b"diff --git a/example.go b/example.go\n"
            b"--- a/example.go\n+++ b/example.go\n"
            b"@@ -4 +4,2 @@\n-old\n+first\n+second\n"
        )
        self.assertEqual(
            self.parse_diff(data),
            {"config/lookup.dat": {1}, "example.go": {4, 5}},
        )

    def test_binary_diff_and_utf8_name_keep_text_hunks(self):
        data = (
            b"diff --git a/image.bin b/image.bin\n"
            b"Binary files a/image.bin and b/image.bin differ\n"
            + "diff --git a/café.py b/café.py\n"
            "--- a/café.py\n+++ b/café.py\n"
            "@@ -2 +2 @@\n-old\n+new\n".encode("utf-8")
        )
        self.assertEqual(self.parse_diff(data), {"café.py": {2}})


if __name__ == "__main__":
    unittest.main()

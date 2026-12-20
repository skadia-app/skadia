"""Exercise the actual tool outputs on small, synthetic pull request trees."""

import io
import os
import shutil
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

from report import Hint, new_findings, report


class ReportTest(unittest.TestCase):
    def test_compare(self):
        with tempfile.TemporaryDirectory() as tmp:
            base, head = Path(tmp) / "base", Path(tmp) / "head"
            for folder in ("frontend/src", "services/ml", "services/api"):
                (base / folder).mkdir(parents=True)
            (base / "frontend/package.json").write_text('{"name":"sample","private":true}')
            (base / "frontend/tsconfig.app.json").write_text('{"include":["src"]}')
            (base / "frontend/src/main.ts").write_text(
                "import { value } from './values'\nconsole.log(value)\n"
            )
            (base / "frontend/src/values.ts").write_text("export const value = 1\n")
            old = "def old(flag):\n    if flag:\n        return True\n    else:\n        return False\n"
            complex_body = "".join(f"    if x == {i}: return {i}\n" for i in range(12))
            (base / "services/ml/branch.py").write_text("def branch(x):\n" + complex_body)
            (base / "services/ml/example.py").write_text(old)
            body = "".join(f"    x += {i} * (x + {i + 1})\n" for i in range(24))
            (base / "services/api/source.go").write_text(
                "package example\nfunc Source(x int) int {\n" + body + "    return x\n}\n"
            )
            shutil.copytree(base, head)
            (head / "frontend/src/values.ts").write_text(
                "export const value = 1\nexport const spare = value ? true : false\n"
            )
            (head / "frontend/src/generatedExample.ts").write_text("export const ignored = 1\n")
            (head / "services/ml/branch.py").write_text("def branch(x, y=None):\n" + complex_body)
            (head / "services/ml/example.py").write_text(
                old.replace("old", "new") + old + old.replace("old", "last")
            )
            (head / "services/api/copy.go").write_text(
                "package example\nfunc Copy(x int) int {\n" + body + "    return x\n}\n"
            )
            conditions = "".join(f"    if x == {i} {{ return {i} }}\n" for i in range(25))
            (head / "services/api/branch.go").write_text(
                "package example\nfunc Branch(x int) int {\n" + conditions + "    return x\n}\n"
            )
            hints = list(new_findings(base, head))
            self.assertCountEqual(
                [h.rule for h in hints],
                [
                    "Duplicate",
                    "gocognit",
                    "gocyclo",
                    "Unused export",
                    "noUselessTernary",
                    "SIM103",
                    "SIM103",
                ],
            )
            clone = next(h for h in hints if h.other)
            self.assertEqual(
                (clone.path, clone.other[0]), ("services/api/copy.go", "services/api/source.go")
            )
            self.assertCountEqual([h.line for h in hints if h.rule == "SIM103"], [2, 12])

            # A third copy in the first file must link to the appended range.
            shutil.copyfile(head / "services/api/copy.go", base / "services/api/copy.go")
            with (head / "services/api/copy.go").open("a") as out:
                out.write("\nfunc Third(x int) int {\n" + body + "    return x\n}\n")
            copies = [h for h in new_findings(base, head) if h.other]
            self.assertEqual([(h.path, h.line) for h in copies], [("services/api/copy.go", 30)])

    def test_annotations_and_links(self):
        with tempfile.TemporaryDirectory() as tmp:
            summary = Path(tmp) / "summary"
            hint = Hint("Duplicate", "a,b:c%.go", 4, "line\n::error::", other=("b).go", 7))
            out = io.StringIO()
            with patch.dict(os.environ, GITHUB_STEP_SUMMARY=str(summary)), redirect_stdout(out):
                report([hint])
            self.assertEqual(
                out.getvalue().splitlines(),
                ["::warning file=a%2Cb%3Ac%25.go,line=4,title=Duplicate::line%0A::error::"],
            )
            self.assertIn("1 new finding\n", summary.read_text())
            self.assertIn("a%2Cb%3Ac%25.go#L4", summary.read_text())
            self.assertIn("b%29.go#L7", summary.read_text())

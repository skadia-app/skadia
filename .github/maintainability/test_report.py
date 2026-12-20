"""Exercise the actual tool outputs on small, synthetic pull request trees."""

import io
import os
import shutil
import subprocess
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

from report import Hint, analyze, changes, clones, compare, report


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
            (head / "services/ml/more.py").write_text(
                "def another(x):\n" + "".join(f"    if x: x -= {i}\n" for i in range(12))
            )
            hints, failures = analyze(base, head)
            self.assertEqual(failures, [])
            self.assertEqual([h.rule for h in hints[:3]], ["Duplicate", "gocognit", "C901"])
            self.assertEqual([h.score for h in hints[1:3]], [25, 13])
            self.assertCountEqual(
                [h.rule for h in hints],
                [
                    "Duplicate",
                    "gocognit",
                    "C901",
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

            def broken_knip(root):
                raise subprocess.CalledProcessError(-4, "knip")

            with patch("report.knip", broken_knip):
                remaining, failures = analyze(base, head)
            self.assertEqual(len(failures), 1)
            self.assertIn("knip", failures[0])
            self.assertIn("SIM103", [h.rule for h in remaining])
            copies = [h for h in remaining if h.other]
            self.assertEqual([(h.path, h.line) for h in copies], [("services/api/copy.go", 30)])

    def test_multiple_new_copies(self):
        with tempfile.TemporaryDirectory() as tmp:
            base, head = Path(tmp) / "base", Path(tmp) / "head"
            body = "".join(f"    x += {i} * (x + {i + 1})\n" for i in range(24))
            for root, letters in [(base, "BC"), (head, "ABCD")]:
                for folder in ("frontend/src", "services/ml", "services/api"):
                    (root / folder).mkdir(parents=True)
                for name in letters:
                    (root / f"services/api/{name}.go").write_text(
                        f"package example\nfunc {name}(x int) int {{\n" + body + "    return x\n}\n"
                    )
            copies = list(clones(base, head, lambda path: changes(base, head, path)))
            self.assertCountEqual(
                [h.path for h in copies], ["services/api/A.go", "services/api/D.go"]
            )
            for hint in copies:
                self.assertIn(hint.other[0], ["services/api/B.go", "services/api/C.go"])

    def test_annotations_and_links(self):
        with tempfile.TemporaryDirectory() as tmp:
            summary = Path(tmp) / "summary"
            hint = Hint("Duplicate", "a,b:c%.go", 4, "line\n::error::", other=("b).go", 7))
            out = io.StringIO()
            with patch.dict(os.environ, GITHUB_STEP_SUMMARY=str(summary)), redirect_stdout(out):
                report([hint], [])
            self.assertEqual(
                out.getvalue().splitlines(),
                ["::warning file=a%2Cb%3Ac%25.go,line=4,title=Duplicate::line%0A::error::"],
            )
            self.assertIn("1 new finding\n", summary.read_text())
            self.assertIn("a%2Cb%3Ac%25.go#L4", summary.read_text())
            self.assertIn("b%29.go#L7", summary.read_text())

    def test_move_growth_and_local_edits(self):
        with tempfile.TemporaryDirectory() as tmp:
            base, head = Path(tmp) / "base", Path(tmp) / "head"
            for tree, count in [(base, 21), (head, 26)]:
                for folder in ("frontend/src", "services/ml", "services/api"):
                    (tree / folder).mkdir(parents=True)

                def branches(n):
                    return "".join(f"    if x == {i} {{ return {i} }}\n" for i in range(n))

                (tree / "services/api" / f"{tree.name}.go").write_text(
                    "package example\nfunc Move(x int) int {\n"
                    + branches(24)
                    + " return x\n}\nfunc Grow(x int) int {\n"
                    + branches(count)
                    + " return x\n}\n"
                )
                note = "" if tree == base else " // note"
                (tree / "frontend/src/check.ts").write_text(
                    "export const test = (flag: boolean) => flag ? true : false" + note + "\n"
                )
                (tree / "frontend/src" / f"{tree.name}.ts").write_text(
                    "export function score(x: number) {"
                    + note
                    + "\n"
                    + "".join(f"  if (x === {i}) return {i}\n" for i in range(20))
                    + "  return 42\n}\n"
                )
                with (tree / "frontend/src" / f"{tree.name}.ts").open("a") as out:
                    body = "".join(f"  if (x === {i}) return {i}\n" for i in range(20))
                    out.write("export const arrow = (\n  x: number\n) => {\n" + body + "}\n")
                    out.write("class Item {\n  getScore(x:number) {\n" + body + "}\n}\n")
                (tree / "services/ml/check.py").write_text(
                    "def test(x):\n    if x:"
                    + note.replace("//", "#")
                    + "\n        return True\n    else:\n        return False\n"
                )
            with patch("report.knip", lambda root: ()), patch("report.clones", lambda *args: ()):
                hints, failures = analyze(base, head)
            self.assertEqual(failures, [])
            self.assertEqual([(h.identity, h.score) for h in hints], [("example.Grow", 26)])
            self.assertIn("Previously 21", hints[0].message)

    def test_only_annotations_are_limited(self):
        hints = [Hint("Example", "src/a.ts", i, f"line {i}") for i in range(1, 14)]
        with patch.dict(os.environ, {}, clear=True), redirect_stdout(io.StringIO()) as out:
            report(hints, [])
            self.assertIn("line 13", out.getvalue())
        with tempfile.TemporaryDirectory() as tmp:
            summary = Path(tmp) / "summary"
            with (
                patch.dict(os.environ, GITHUB_STEP_SUMMARY=str(summary)),
                redirect_stdout(io.StringIO()) as out,
            ):
                report(hints, [])
                self.assertEqual(out.getvalue().count("::warning"), 10)
            self.assertIn("a.ts#L13", summary.read_text())
            with (
                patch.dict(os.environ, GITHUB_STEP_SUMMARY=str(summary)),
                redirect_stdout(io.StringIO()) as out,
            ):
                report(hints, ["knip failed", "ruff failed"])
                self.assertEqual(out.getvalue().count("::warning"), 10)
                self.assertIn("knip failed", out.getvalue())
                self.assertIn("ruff failed", out.getvalue())


class RenameComparisonTest(unittest.TestCase):
    def compare_trees(self, before, after, old_hints, new_hints, *, global_scan=False):
        with tempfile.TemporaryDirectory() as tmp:
            base, head = Path(tmp) / "base", Path(tmp) / "head"
            for root, files in ((base, before), (head, after)):
                root.mkdir()
                for name, content in files.items():
                    path = root / name
                    path.parent.mkdir(parents=True, exist_ok=True)
                    path.write_bytes(content)

            def scan(root):
                return old_hints if root == base else new_hints

            if global_scan:
                with patch.multiple(
                    "report",
                    clones=lambda *args: (),
                    go=lambda root: (),
                    biome=lambda root: (),
                    ruff=lambda root: (),
                    knip=scan,
                ):
                    hints, failures = analyze(base, head)
                self.assertEqual(failures, [])
                return hints

            return list(
                compare(scan, base, head, lambda path: changes(base, head, path), rename_scope=".")
            )

    def test_unchanged_rename_keeps_existing_lint_out_of_new_findings(self):
        cases = (
            (
                "services/ml",
                "py",
                "SIM103",
                b"def check(flag):\n    if flag:\n        return True\n    return False\n",
            ),
            (
                "frontend/src",
                "ts",
                "noUselessTernary",
                b"const result = flag ? true : false\n",
            ),
        )
        for folder, suffix, rule, content in cases:
            with self.subTest(rule=rule):
                old, moved, added = (
                    f"{folder}/{name}.{suffix}" for name in ("old", "moved", "added")
                )
                hints = self.compare_trees(
                    {old: content},
                    {moved: content, added: content + b"\n"},
                    [Hint(rule, old, 1, "Existing simplification")],
                    [
                        Hint(rule, moved, 1, "Existing simplification"),
                        Hint(rule, added, 1, "New simplification"),
                    ],
                )
                self.assertEqual([(h.rule, h.path) for h in hints], [(rule, added)])

    def test_new_rule_in_unchanged_renamed_file_is_still_reported(self):
        hints = self.compare_trees(
            {"old.py": b"source\n"},
            {"moved.py": b"source\n"},
            [Hint("SIM103", "old.py", 1, "Existing simplification")],
            [
                Hint("SIM103", "moved.py", 1, "Existing simplification"),
                Hint("SIM102", "moved.py", 1, "New simplification"),
            ],
        )
        self.assertEqual([(h.rule, h.path) for h in hints], [("SIM102", "moved.py")])

    def test_copied_file_keeps_its_new_finding(self):
        hints = self.compare_trees(
            {"old.py": b"source\n"},
            {"old.py": b"source\n", "copy.py": b"source\n"},
            [Hint("SIM103", "old.py", 1, "Existing simplification")],
            [
                Hint("SIM103", "old.py", 1, "Existing simplification"),
                Hint("SIM103", "copy.py", 1, "New simplification"),
            ],
        )
        self.assertEqual([h.path for h in hints], ["copy.py"])

    def test_ambiguous_renames_keep_all_new_findings(self):
        for old_names, new_names in (
            (["a.py", "b.py"], ["c.py"]),
            (["a.py"], ["b.py", "c.py"]),
        ):
            with self.subTest(old=old_names, new=new_names):
                hints = self.compare_trees(
                    {name: b"source\n" for name in old_names},
                    {name: b"source\n" for name in new_names},
                    [Hint("SIM103", name, 1, "Existing simplification") for name in old_names],
                    [Hint("SIM103", name, 1, "New simplification") for name in new_names],
                )
                self.assertCountEqual([h.path for h in hints], new_names)

    def test_changed_content_is_not_treated_as_unchanged_rename(self):
        hints = self.compare_trees(
            {"old.py": b"source\n"},
            {"moved.py": b"source\r\n"},
            [Hint("SIM103", "old.py", 1, "Existing simplification")],
            [Hint("SIM103", "moved.py", 1, "New simplification")],
        )
        self.assertEqual([h.path for h in hints], ["moved.py"])

    def test_existing_destination_is_not_treated_as_rename(self):
        hints = self.compare_trees(
            {"old.py": b"source\n", "destination.py": b"other\n"},
            {"destination.py": b"source\n"},
            [Hint("SIM103", "old.py", 1, "Existing simplification")],
            [Hint("SIM103", "destination.py", 1, "New simplification")],
        )
        self.assertEqual([h.path for h in hints], ["destination.py"])

    def test_unreported_duplicate_prevents_ambiguous_match(self):
        for before, after in (
            (["old.py", "clean.py"], ["moved.py"]),
            (["old.py"], ["moved.py", "clean.py"]),
        ):
            with self.subTest(before=before, after=after):
                hints = self.compare_trees(
                    {name: b"source\n" for name in before},
                    {name: b"source\n" for name in after},
                    [Hint("SIM103", "old.py", 1, "Existing simplification")],
                    [Hint("SIM103", "moved.py", 1, "New simplification")],
                )
                self.assertEqual([h.path for h in hints], ["moved.py"])

    def test_unused_export_stays_new_when_references_change_across_rename(self):
        content = b"export const value = 1\n"
        hints = self.compare_trees(
            {"frontend/src/old.ts": content, "frontend/src/main.ts": b"import './old'\n"},
            {"frontend/src/moved.ts": content, "frontend/src/main.ts": b"export {}\n"},
            [Hint("Unused export", "frontend/src/old.ts", 1, "Unused value", "value")],
            [Hint("Unused export", "frontend/src/moved.ts", 1, "Unused value", "value")],
            global_scan=True,
        )
        self.assertEqual(
            [(h.rule, h.path) for h in hints], [("Unused export", "frontend/src/moved.ts")]
        )

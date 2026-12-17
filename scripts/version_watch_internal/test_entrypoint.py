"""The version-watch command and import paths are independent of the working directory."""

import contextlib
import io
import os
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest import TestCase, mock

REPO_ROOT = Path(__file__).resolve().parents[2]
SCRIPT = REPO_ROOT / "scripts" / "version_watch.py"


class EntrypointTests(TestCase):
    def run_python(self, *args):
        env = {**os.environ, "PYTHONDONTWRITEBYTECODE": "1"}
        env.pop("PYTHONPATH", None)
        with tempfile.TemporaryDirectory() as cwd:
            return subprocess.run(
                [sys.executable, *args],
                cwd=cwd,
                env=env,
                text=True,
                capture_output=True,
                check=True,
                timeout=10,
            )

    def test_direct_command_from_another_directory(self):
        result = self.run_python(str(SCRIPT), "--help")
        self.assertIn("--update-issue", result.stdout)
        self.assertEqual(result.stderr, "")

    def test_import_by_path_from_another_directory(self):
        code = (
            "import importlib.util, sys; "
            "spec = importlib.util.spec_from_file_location('watch_by_path', sys.argv[1]); "
            "watch = importlib.util.module_from_spec(spec); "
            "sys.modules[spec.name] = watch; spec.loader.exec_module(watch); "
            "assert watch.release('v1.2.3') == (1, 2, 3); watch.main(['--help'])"
        )
        result = self.run_python("-c", code, str(SCRIPT))
        self.assertIn("--update-issue", result.stdout)

    def test_package_import_from_another_directory(self):
        code = (
            "import sys; sys.path.insert(0, sys.argv[1]); "
            "from scripts import version_watch as watch; "
            "assert watch.release('v1.2.3') == (1, 2, 3); watch.main(['--help'])"
        )
        result = self.run_python("-c", code, str(REPO_ROOT))
        self.assertIn("--update-issue", result.stdout)

    def test_main_keeps_the_checkout_root(self):
        sys.path.insert(0, str(SCRIPT.parent))
        self.addCleanup(sys.path.pop, 0)
        import version_watch as watch

        with (
            mock.patch.object(watch, "Repo") as repo,
            mock.patch.object(watch, "run_checks", return_value=({}, {})) as checks,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            self.assertEqual(watch.main([]), 0)
        repo.assert_called_once_with(REPO_ROOT)
        checks.assert_called_once_with(repo.return_value, mock.ANY)

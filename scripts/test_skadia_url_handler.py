"""Exercise the desktop registration without changing the user's desktop."""

import shlex
import subprocess
import tempfile
import unittest
from pathlib import Path
from urllib.parse import quote, urlencode

SCRIPT = Path(__file__).with_name("skadia-url-handler.sh").resolve()
ORIGIN = "https://app.example.invalid:8443"


class URLHandlerTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="skadia test ")
        self.addCleanup(temporary.cleanup)
        home = Path(temporary.name)
        self.desktop = home / ".local/share/applications/skadia-import.desktop"
        self.env = {"HOME": str(home), "PATH": f"{home}:/usr/bin:/bin"}
        for name in ("xdg-mime", "update-desktop-database", "xdg-open"):
            stub = home / name
            stub.write_text(f'#!/bin/sh\nprintf "%s\\n" "$@" >> "$HOME/{name}.log"\n')
            stub.chmod(0o700)
        self.opened = home / "xdg-open.log"
        self.registration = home / "xdg-mime.log"

    def invoke(self, *args, valid=True):
        result = subprocess.run(args, env=self.env, capture_output=True, text=True)
        self.assertEqual(result.returncode == 0, valid, result.stderr)
        self.assertNotIn("private", result.stderr + result.stdout)

    def install(self, origin=ORIGIN):
        self.invoke(SCRIPT, "install", origin)
        entry = self.desktop.read_text().splitlines()
        self.assertIn("MimeType=x-scheme-handler/skadia;", entry)
        command = shlex.split(next(s[5:] for s in entry if s.startswith("Exec=")))
        self.assertEqual(command[:2], ["python3", "-I"])
        self.assertEqual(command[3:], [origin.rstrip("/"), "%u"])
        return command[:-1]

    def test_registration_and_removal(self):
        command = self.install("http://localhost:5173/")
        self.assertEqual(
            self.registration.read_text().splitlines(),
            [
                "default",
                self.desktop.name,
                "x-scheme-handler/skadia",
            ],
        )
        self.assertTrue(Path(command[2]).is_file())
        self.invoke(SCRIPT, "uninstall")
        self.assertFalse(self.desktop.exists())
        self.assertFalse(Path(command[2]).exists())

    def test_install_replaces_previous_registration(self):
        self.desktop.parent.mkdir(parents=True)
        self.desktop.write_text("[Desktop Entry]\nExec=previous-handler %u\n")
        command = self.install()
        self.assertNotIn("previous-handler", self.desktop.read_text())
        self.invoke(*command, "skadia://import?url=HTTPS://example.invalid/a%20b")
        self.assertEqual(
            self.opened.read_text().splitlines(),
            [
                ORIGIN
                + "/import/url?"
                + urlencode({"url": "HTTPS://example.invalid/a%20b"})
            ],
        )

    def test_target_is_an_explicit_trusted_origin(self):
        self.invoke(SCRIPT, "install", valid=False)
        self.assertFalse(self.desktop.exists())
        for origin in (
            "",
            "http://app.example.invalid",
            ORIGIN + "/private",
            ORIGIN + "?private",
            "https://private@example.invalid",
            "https://example.invalid:99999",
        ):
            with self.subTest(origin=origin):
                self.invoke(SCRIPT, "install", origin, valid=False)
                self.assertFalse(self.desktop.exists())

    def test_one_data_argument_and_one_nested_url(self):
        command = self.install()
        for source in (
            "https://example.invalid/private",
            "https://example.invalid/ä%20b?part=a+b&other=%2F#private",
        ):
            link = "skadia://import?url=" + quote(source, safe="")
            self.invoke(*command, link)
            self.assertEqual(
                self.opened.read_text().splitlines(),
                [ORIGIN + "/import/url?" + urlencode({"url": source})],
            )
            self.opened.unlink()
        legacy = "https://example.invalid/private%20ride?part=a+b"
        self.invoke(*command, "skadia://import?url=" + legacy)
        self.assertEqual(
            self.opened.read_text().splitlines(),
            [ORIGIN + "/import/url?" + urlencode({"url": legacy})],
        )

    def test_other_actions_and_ambiguous_links_do_not_open(self):
        command = self.install()
        query = "?url=https://example.invalid/private"
        for link in (
            "skadia://other" + query,
            "skadia://import/path" + query,
            "skadia://import" + query + "&url=abc",
            "skadia://import?url=",
            "skadia://import?url=file:///private",
            "skadia://import?url=https%3A%2F%2F",
            "skadia://import?url=https://example.invalid/%zz",
            "skadia://import?url=https://private@example.invalid",
            "skadia://import?url=https://example.invalid:99999",
            "skadia://import" + query + "#private",
        ):
            with self.subTest(link=link):
                self.invoke(*command, link, valid=False)
                self.assertFalse(self.opened.exists())


if __name__ == "__main__":
    unittest.main()

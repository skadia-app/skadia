"""Offline checks for final web output, including the repository policy process."""

import contextlib
import io
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import verify_web as web


def component(name, kind="package", version="1.0.0"):
    return {
        "id": web.digest(name.encode()),
        "name": name,
        "version": version,
        "license": "MIT",
        "kind": kind,
        "carriers": [],
        "texts": [{"role": "license", "hash": web.digest(b"text"), "label": "LICENSE"}],
    }


class VerificationTests(unittest.TestCase):
    def test_reference_and_text_integrity(self):
        item = component("sample")
        obj = {
            "schemaVersion": 1,
            "components": [item],
            "texts": {web.digest(b"text"): "text"},
        }
        download = b"sample 1.0.0 MIT\n\nLICENSE\ntext\n"
        self.assertIn(item["id"], web.check_catalog(obj, download))
        with self.assertRaises(ValueError):
            web.check_catalog(obj, download.rstrip())
        for key, value in [
            ("carriers", [item["id"]]),
            ("texts", []),
            ("name", "sample\tMIT"),
            ("kind", "other"),
        ]:
            with self.subTest(key=key), self.assertRaises(ValueError):
                web.check_catalog(
                    dict(obj, components=[dict(item, **{key: value})]), download
                )
        with self.assertRaises(ValueError):
            web.check_catalog(
                dict(obj, texts={web.digest(b"text"): "altered"}), download
            )

    def test_consistent_download_cannot_omit_a_contributor(self):
        roots = [
            "node_modules/@scope/lib",
            "node_modules/parent/node_modules/@scope/lib",
        ]
        lock = {
            root: {"integrity": pin, "license": "MIT", "version": "1.0.0"}
            for root, pin in zip(roots, ["first", "second"])
        }
        items = [
            dict(
                component("@scope/lib"),
                id=web.digest(b'["@scope/lib","1.0.0",null,"' + pin.encode() + b'"]'),
            )
            for pin in ["first", "second"]
        ]
        catalog = {
            "schemaVersion": 1,
            "components": items,
            "texts": {web.digest(b"text"): "text"},
        }
        line = b"@scope/lib 1.0.0 MIT\n\nLICENSE\ntext\n"
        complete = web.check_catalog(catalog, line + b"\n" + line)
        web.check_packages(complete, roots, lock)
        partial = web.check_catalog(dict(catalog, components=items[:1]), line)
        with self.assertRaises(ValueError):
            web.check_packages(partial, roots, lock)
        lock[roots[1]]["integrity"] = "first"
        web.check_packages(partial, roots, lock)
        with self.assertRaises(ValueError):
            web.check_packages(complete, roots, lock)

    def test_embedded_parts_with_distinct_content_and_the_same_metadata(self):
        text = web.digest(b"text")
        manifest = {
            "version": "v1",
            "fontsLicenseSha256": text,
            "spritesLicenseSha256": text,
        }
        parent = web.json_digest(["carrier", "1.0.0", None, "pin"])
        rules, items = [], {}
        for name, kind, license_name in [
            ("Noto Sans", "font", "OFL-1.1"),
            ("Map sprites", "icon", "MIT"),
        ]:
            key = web.json_digest([name, "v1", None, text])
            items[key] = dict(component(name, kind, "v1"), id=key, license=license_name)
        for data in [b"one", b"two"]:
            source = "https://example.org/source"
            sha = web.digest(data)
            rules.append(
                {
                    "carrier": "carrier@1.0.0",
                    "integrity": "pin",
                    "part": "child",
                    "version": None,
                    "license": "MIT",
                    "source": source,
                    "sources": [
                        {"path": "a", "sha256": sha},
                        {"path": "b", "sha256": sha},
                    ],
                    "texts": [text],
                }
            )
            key = web.json_digest(["child", None, source, web.digest(sha.encode())])
            items[key] = dict(
                component("child", "embedded", None),
                id=key,
                carriers=[parent],
                source=source,
            )
        web.check_parts(items, {}, {}, manifest, rules)
        del items[key]
        with self.assertRaises(ValueError):
            web.check_parts(items, {}, {}, manifest, rules)

    def test_reviewed_parts_follow_the_installed_version(self):
        text = web.digest(b"text")
        manifest = {
            "version": "v1",
            "fontsLicenseSha256": text,
            "spritesLicenseSha256": text,
        }
        part = {
            "name": "child",
            "license": "MIT",
            "kind": "embedded",
            "source": "https://example.org/v{version}/child",
            "texts": {"legal/child.txt": text},
        }
        rule = {
            "license": "MIT",
            "entry": "index.js",
            "files": {"LICENSE": text},
            "parts": [part],
        }
        roots = ["node_modules/sample"]
        for version, integrity in [("1.0.0", "first"), ("1.1.0", "second")]:
            lock = {roots[0]: {"version": version, "integrity": integrity}}
            with self.assertRaises(ValueError):
                web.package_pins({"other": rule}, roots, lock)
            reviewed = {"sample": rule}
            pins = web.package_pins(reviewed, roots, lock)
            parent = web.json_digest(["sample", version, None, integrity])
            items = {parent: dict(component("sample", version=version), id=parent)}
            for name, kind, license_name in [
                ("Noto Sans", "font", "OFL-1.1"),
                ("Map sprites", "icon", "MIT"),
            ]:
                key = web.json_digest([name, "v1", None, text])
                items[key] = dict(
                    component(name, kind, "v1"), id=key, license=license_name
                )
            fingerprint = web.json_digest([integrity, "index.js", part["texts"]])
            source = f"https://example.org/v{version}/child"
            key = web.json_digest(["child", None, source, fingerprint])
            items[key] = dict(
                component("child", "embedded", None),
                id=key,
                carriers=[parent],
                source=source,
            )
            with patch.object(web, "SUPPLIED_TEXTS", {}):
                web.check_notices(items, reviewed, pins)
                for files in ({}, {"LICENSE": web.digest(b"x")}):
                    changed = {"sample": dict(rule, files=files)}
                    with self.assertRaises(ValueError):
                        web.check_notices(items, changed, pins)
            supplied = {"sample": ("LICENSE.md", "basemaps.txt")}
            with (
                patch.object(web, "SUPPLIED_TEXTS", supplied),
                self.assertRaises(ValueError),
            ):
                web.check_notices(items, reviewed, pins)
            web.check_parts(items, reviewed, pins, manifest, [])
            del items[key]
            with self.assertRaises(ValueError):
                web.check_parts(items, reviewed, pins, manifest, [])

    def test_mixed_versions_and_missing_assets(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            html = ""
            for key, name in web.FILES.items():
                data = (
                    (web.ROOT / "LICENSE").read_bytes()
                    if key == "license-text"
                    else b"{}"
                )
                target = f"assets/legal/{web.digest(data)}/{name}"
                (root / target).parent.mkdir(parents=True, exist_ok=True)
                (root / target).write_bytes(data)
                (root / name).write_bytes(data)
                html += f'<meta name="skadia-{key}" content="/{target}"><a href="/{target}">'
            (root / "index.html").write_text(html)
            web.check_links(root)
            (root / "third-party-notices.json").write_bytes(b"[]")
            with self.assertRaises((ValueError, FileNotFoundError)):
                web.check_links(root)
            expected = {"LICENSE": web.digest(b"license")}
            with self.assertRaises(ValueError):
                web.check_assets(root / "assets/pdfjs", "1", expected)
            target = root / "assets/pdfjs/1/LICENSE"
            target.parent.mkdir(parents=True)
            target.write_bytes(b"license")
            web.check_assets(root / "assets/pdfjs", "1", expected)
            target.write_bytes(b"tampered")
            with self.assertRaises(ValueError):
                web.check_assets(root / "assets/pdfjs", "1", expected)

    def test_embedded_copy_does_not_inherit_exceptions(self):
        carrier = component("@scope/carrier")
        self.assertEqual(web.purl(carrier), "pkg:npm/%40scope/carrier@1.0.0")
        part = component("child", "embedded", None)
        self.assertEqual(web.purl(part), "pkg:generic/" + part["id"])
        web.check_policy([carrier, part])
        marker = "PRIVATE_EXAMPLE_MARKER"
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            (root / ".github/licenses").mkdir(parents=True)
            (root / "scripts").mkdir()
            (root / "scripts/check-licenses.py").symlink_to(
                web.ROOT / "scripts/check-licenses.py"
            )
            (root / ".github/licenses/allowed.txt").write_text("MIT\n")
            (root / ".github/licenses/exceptions.txt").write_text(web.purl(part) + "\n")
            part["license"] = marker
            stdout, stderr = io.StringIO(), io.StringIO()
            with (
                patch.object(web, "ROOT", root),
                patch.object(sys, "argv", ["verify_web.py", "dist"]),
                patch.object(
                    web, "verify", lambda _: web.check_policy([carrier, part])
                ),
                contextlib.redirect_stdout(stdout),
                contextlib.redirect_stderr(stderr),
            ):
                self.assertEqual(web.main(), 1)
            self.assertNotIn(marker, stdout.getvalue() + stderr.getvalue())
            self.assertIn("--diagnose", stderr.getvalue())

    def test_stopped_image_is_removed_even_when_copy_fails(self):
        for directory in ("/app/frontend", "/usr/share/nginx/html"):
            with patch.object(subprocess, "run") as run:
                run.side_effect = [
                    subprocess.CompletedProcess([], 0, "cid\n"),
                    subprocess.CalledProcessError(1, ["docker", "cp"]),
                    None,
                ]
                with self.assertRaises(subprocess.CalledProcessError):
                    web.verify_image("sample:ci", directory)
                self.assertEqual(
                    run.call_args_list[1].args[0][2], "cid:" + directory + "/."
                )
                self.assertEqual(run.call_args.args[0], ["docker", "rm", "-v", "cid"])


if __name__ == "__main__":
    unittest.main()

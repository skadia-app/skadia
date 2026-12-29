#!/usr/bin/env python3
"""Check the shipped web notices and assets without starting the image."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from urllib.parse import quote

ROOT = Path(__file__).resolve().parents[2]
FRONTEND = ROOT / "frontend"
LEGAL = FRONTEND / "legal"
FILES = {
    "notices-json": "third-party-notices.json",
    "notices-text": "third-party-notices.txt",
    "license-text": "skadia-license.txt",
}
RESOURCES = {"font", "icon", "data"}
# Packages without a license file, and the reviewed text that the build adds.
SUPPLIED_TEXTS = {
    "@protomaps/basemaps": ("LICENSE.md", "basemaps.txt"),
    "saxes": ("LICENSE", "saxes.txt"),
}


def require(condition, detail):
    if not condition:
        raise ValueError(detail)


def digest(content):
    return hashlib.sha256(content).hexdigest()


def read_json(path):
    return json.loads(path.read_bytes())


def check_links(root):
    html = (root / "index.html").read_text(encoding="utf-8")
    found = {}
    for key, name in FILES.items():
        content = (root / name).read_bytes()
        path = f"assets/legal/{digest(content)}/{name}"
        require(content and (root / path).read_bytes() == content, name)
        meta = f'<meta name="skadia-{key}"'
        require(html.count(meta) == 1 and f'{meta} content="/{path}">' in html, key)
        if name.endswith(".txt"):
            require(f'<a href="/{path}">' in html, name)
        found[key] = content
    require(found["license-text"] == (ROOT / "LICENSE").read_bytes(), "project license")
    return json.loads(found["notices-json"]), found["notices-text"]


def field(value):
    require(
        isinstance(value, str)
        and value.strip()
        and not re.search(r"[\x00-\x1f]", value),
        value,
    )
    return value


def check_catalog(catalog, download):
    components, texts = catalog["components"], catalog["texts"]
    require(catalog["schemaVersion"] == 1 and components and texts, "catalog")
    by_id = {c["id"]: c for c in components}
    require(len(by_id) == len(components), "duplicate component")
    for key, value in texts.items():
        require(value.strip() and digest(value.encode()) == key, key)

    lines, used = [], set()
    for c in components:
        name, version = field(c["name"]), c["version"]
        require(re.fullmatch("[0-9a-f]{64}", c["id"]), name)
        require(c["kind"] in RESOURCES | {"package", "embedded"}, name)
        if version is not None or c["kind"] == "package":
            field(version)
        lines.append(" ".join(filter(None, (name, version, field(c["license"])))))
        if c.get("source"):
            lines.append(field(c["source"]))
        carriers = c["carriers"]
        require(isinstance(carriers, list) and sorted(set(carriers)) == carriers, name)
        require(c["kind"] != "embedded" or carriers, name)
        for key in carriers:
            parent = by_id[key]
            require(c["kind"] != "package" and parent["kind"] == "package", name)
            lines.append(f"Included in {parent['name']} {parent['version']}")
        require(any(ref["role"] == "license" for ref in c["texts"]), name)
        for ref in c["texts"]:
            used.add(ref["hash"])
            lines.extend(("", field(ref["label"]), texts[ref["hash"]]))
        lines.append("")
    require(used == texts.keys(), "unused text")
    require("\n".join(lines).encode() == download, "inconsistent text download")
    return by_id


def purl(component):
    if component["version"] is None:
        return "pkg:generic/" + component["id"]
    return f"pkg:npm/{quote(component['name'])}@{quote(component['version'], safe='')}"


def check_policy(components):
    # Keep one row per component, even if two copies have the same npm identity.
    for kind in ("package", "embedded"):
        items = [c for c in components if c["kind"] == kind]
        rows = [purl(c) + "\t" + field(c["license"]) for c in items]
        data = "\n".join(rows) + "\n"
        require(items and data.splitlines() == rows, kind)
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "packages.tsv"
            path.write_text(data, encoding="utf-8")
            cmd = [sys.executable, "scripts/check-licenses.py", "--packages", path]
            if kind == "embedded":
                cmd.extend(["--exceptions", os.devnull])
            subprocess.run(cmd, check=True, capture_output=True, cwd=ROOT)


def check_assets(directory, version, expected):
    actual = {
        str(path.relative_to(directory)): digest(path.read_bytes())
        for path in directory.rglob("*")
        if path.is_file()
    }
    wanted = {f"{version}/{name}": sha for name, sha in expected.items()}
    require(wanted and actual == wanted, (directory, wanted.items() ^ actual.items()))


def check_inputs(root, by_id):
    supplements = read_json(LEGAL / "supplements.json")
    roots = read_json(LEGAL / "contributions.json")
    lock = read_json(FRONTEND / "package-lock.json")["packages"]
    pins = package_pins(supplements, roots, lock)
    manifest = read_json(FRONTEND / "basemap-assets.manifest.json")
    # Use the same path expansion and upstream pin check as the asset installer.
    script = """
        import {basemapFiles} from './scripts/fetch-basemap-assets.mjs'
        import manifest from './basemap-assets.manifest.json' with {type:'json'}
        console.log(JSON.stringify(basemapFiles(manifest)))
    """
    result = subprocess.run(
        ["node", "--input-type=module", "-e", script],
        cwd=FRONTEND,
        capture_output=True,
        check=True,
    )
    check_assets(
        root / "basemap-assets", manifest["version"], json.loads(result.stdout)
    )
    require(len(pins["pdfjs-dist"]) == 1, "several pdfjs-dist copies")
    check_assets(
        root / "assets/pdfjs",
        pins["pdfjs-dist"][0]["version"],
        read_json(LEGAL / "pdf-assets.json"),
    )

    check_packages(by_id, roots, lock)
    check_notices(by_id, supplements, pins)
    rules = read_json(LEGAL / "embedded/rules.json")
    check_parts(by_id, supplements, pins, manifest, rules)


def json_digest(value):
    """Match the compact UTF-8 serialization used for catalog identities."""
    return digest(json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode())


def package_name(root):
    return root.rsplit("node_modules/", 1)[-1]


def package_id(name, pin):
    return json_digest([name, pin["version"], None, pin["integrity"]])


def package_pins(supplements, roots, lock):
    """Find the installed copies of every package with reviewed parts."""
    pins = {name: [] for name in supplements}
    for root in roots:
        if package_name(root) in pins:
            pins[package_name(root)].append(lock[root])
    require(all(pins.values()), "unused package rule")
    return pins


def check_packages(by_id, roots, lock):
    require(roots and roots == sorted(set(roots)), "invalid contribution list")
    expected = {}
    for root in roots:
        pin = lock[root]
        name = package_name(root)
        key = package_id(name, pin)
        expected[key] = (name, pin["version"], pin["license"], None)

    packages = {}
    for c in by_id.values():
        if c["kind"] == "package":
            packages[c["id"]] = (c["name"], c["version"], c["license"], c.get("source"))
    require(packages == expected, packages.items() ^ expected.items())


def check_notices(by_id, supplements, pins):
    require(SUPPLIED_TEXTS.keys() <= supplements.keys(), "missing package rules")
    for carrier, rule in supplements.items():
        files = dict(rule["files"])
        if carrier in SUPPLIED_TEXTS:
            label, name = SUPPLIED_TEXTS[carrier]
            files[label] = digest((LEGAL / name).read_bytes())
        for pin in pins[carrier]:
            package = by_id[package_id(carrier, pin)]
            require(
                package["kind"] == "package" and package["license"] == rule["license"],
                carrier,
            )
            texts = sorted((ref["label"], ref["hash"]) for ref in package["texts"])
            require(texts == sorted(files.items()), carrier)


def expected_parts(supplements, pins, manifest, rules):
    for name, kind, license_name, key in [
        ("Noto Sans", "font", "OFL-1.1", "fontsLicenseSha256"),
        ("Map sprites", "icon", "MIT", "spritesLicenseSha256"),
    ]:
        sha = manifest[key]
        version = manifest["version"]
        identity = json_digest([name, version, None, sha])
        yield (identity, None, kind, name, version, None, license_name, (sha,))

    for carrier, rule in supplements.items():
        for pin in pins[carrier]:
            parent = package_id(carrier, pin)
            for part in rule["parts"]:
                fingerprint = json_digest(
                    [pin["integrity"], rule["entry"], part["texts"]]
                )
                source = part["source"]
                if source:
                    source = source.replace("{version}", pin["version"])
                identity = json_digest([part["name"], None, source, fingerprint])
                yield (
                    identity,
                    parent,
                    part["kind"],
                    part["name"],
                    None,
                    source,
                    part["license"],
                    tuple(part["texts"].values()),
                )

    for rule in rules:
        carrier, version = rule["carrier"].rsplit("@", 1)
        parent = json_digest([carrier, version, None, rule["integrity"]])
        sources = sorted({source["sha256"] for source in rule["sources"]})
        require(sources, rule["part"])
        fingerprint = digest(",".join(sources).encode())
        identity = json_digest(
            [rule["part"], rule["version"], rule["source"], fingerprint]
        )
        yield (
            identity,
            parent,
            "embedded",
            rule["part"],
            rule["version"],
            rule["source"],
            rule["license"],
            tuple(rule["texts"]),
        )


def check_parts(by_id, supplements, pins, manifest, rules):
    # Repeated inputs can share one identity, but every distinct fingerprint
    # and every link to a carrier must survive the build.
    expected = set(expected_parts(supplements, pins, manifest, rules))
    parts = {
        (
            c["id"],
            parent,
            c["kind"],
            c["name"],
            c["version"],
            c.get("source"),
            c["license"],
            tuple(ref["hash"] for ref in c["texts"]),
        )
        for c in by_id.values()
        if c["kind"] != "package"
        for parent in c["carriers"] or [None]
    }
    require(parts == expected, parts ^ expected)


def verify(root):
    require(
        not any(p.is_symlink() or p.suffix == ".map" for p in root.rglob("*")),
        "unexpected file",
    )
    by_id = check_catalog(*check_links(root))
    check_inputs(root, by_id)
    check_policy(by_id.values())


def verify_image(image, directory):
    with tempfile.TemporaryDirectory() as temp:
        cid = subprocess.run(
            ["docker", "create", "--pull=never", image],
            check=True,
            capture_output=True,
            text=True,
        ).stdout.strip()
        try:
            subprocess.run(
                ["docker", "cp", f"{cid}:{directory}/.", temp],
                check=True,
                capture_output=True,
            )
            verify(Path(temp))
        finally:
            subprocess.run(["docker", "rm", "-v", cid], check=True, capture_output=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image")
    parser.add_argument("--diagnose", action="store_true", help="show details locally")
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    try:
        if args.image:
            verify_image(args.image, args.directory)
        else:
            verify(args.directory)
    except Exception as exc:
        if args.diagnose and not os.getenv("CI"):
            if isinstance(exc, subprocess.CalledProcessError):
                print(exc.stdout, exc.stderr, file=sys.stderr)
            raise
        print(
            "Web license verification failed (1 error). Reproduce locally with "
            "python3 scripts/legal/verify_web.py --diagnose frontend/dist",
            file=sys.stderr,
        )
        return exc.returncode if isinstance(exc, subprocess.CalledProcessError) else 1
    return 0


if __name__ == "__main__":
    sys.exit(main())

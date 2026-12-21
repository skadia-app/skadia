#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT="${1:-$ROOT/legal/dependency-inventory}"
mkdir -p "$OUT"
cd "$ROOT"

node <<'NODE' > "$OUT/npm-frontend.tsv"
const fs = require('fs')
const path = require('path')

const root = process.cwd()
const lockPath = path.join(root, 'frontend/package-lock.json')
const lock = JSON.parse(fs.readFileSync(lockPath, 'utf8'))

function cell(value) {
  if (value === undefined || value === null) return ''
  if (Array.isArray(value)) return value.map(cell).join('; ')
  if (typeof value === 'object') return JSON.stringify(value)
  return String(value).replace(/\t/g, ' ').replace(/\r?\n/g, ' ')
}

function packageName(lockKey, meta) {
  if (meta.name) return meta.name
  const prefix = 'node_modules/'
  const idx = lockKey.lastIndexOf(prefix)
  return idx >= 0 ? lockKey.slice(idx + prefix.length) : lockKey
}

const manualLicenseOverrides = new Map([
  ['rw@0.1.4', ['BSD-style license file', 'known npm package LICENSE']],
  ['get-closest@0.0.4', ['MIT', 'known npm package LICENSE and legacy licenses metadata']],
])

function licenseFromPackageFiles(lockKey, meta) {
  const override = manualLicenseOverrides.get(`${packageName(lockKey, meta)}@${meta.version}`)
  if (override) return override
  const packagePath = path.join(root, 'frontend', lockKey)
  const packageJson = path.join(packagePath, 'package.json')
  if (fs.existsSync(packageJson)) {
    const installed = JSON.parse(fs.readFileSync(packageJson, 'utf8'))
    if (installed.license) return [cell(installed.license), 'installed package.json']
    if (Array.isArray(installed.licenses)) {
      return [installed.licenses.map(item => item.type || item).map(cell).join('; '), 'installed package.json licenses']
    }
  }
  const licenseFiles = fs.existsSync(packagePath)
    ? fs.readdirSync(packagePath).filter(name => /^licen[sc]e/i.test(name))
    : []
  if (licenseFiles.length > 0) {
    const licenseText = fs.readFileSync(path.join(packagePath, licenseFiles[0]), 'utf8')
    if (/MIT License|The MIT License/i.test(licenseText)) return ['MIT', `installed ${licenseFiles[0]}`]
    if (/BSD 3-Clause License|Redistribution and use in source and binary forms/i.test(licenseText)) return ['BSD-style license file', `installed ${licenseFiles[0]}`]
    if (/Apache License/i.test(licenseText)) return ['Apache-2.0', `installed ${licenseFiles[0]}`]
    if (/GNU GENERAL PUBLIC LICENSE[\s\S]*Version 3/i.test(licenseText)) return ['GPL-3.0', `installed ${licenseFiles[0]}`]
    return ['LICENSE file present; review exact terms', `installed ${licenseFiles[0]}`]
  }
  return ['UNKNOWN', 'no package license metadata or local license file']
}

function license(lockKey, meta) {
  if (meta.license) return [cell(meta.license), 'package-lock']
  if (meta.licenses) {
    if (Array.isArray(meta.licenses)) {
      return [meta.licenses.map(item => item.type || item).map(cell).join('; '), 'package-lock licenses']
    }
    return [cell(meta.licenses), 'package-lock licenses']
  }
  return licenseFromPackageFiles(lockKey, meta)
}

console.log(['package', 'version', 'license', 'license_source', 'lock_path', 'resolved'].join('\t'))
for (const [lockKey, meta] of Object.entries(lock.packages || {})) {
  if (!lockKey.startsWith('node_modules/')) continue
  const [lic, licenseSource] = license(lockKey, meta)
  console.log([
    packageName(lockKey, meta),
    cell(meta.version),
    lic,
    licenseSource,
    lockKey,
    cell(meta.resolved),
  ].join('\t'))
}
NODE

python3 -B <<'PY' > "$OUT/go-api-modules.tsv"
from scripts.legal.copied_sources import COPIED_SOURCES, parse_copied_sources
from pathlib import Path
import json
import shutil
import subprocess
import tempfile

root = Path.cwd()
api_dir = root / "services/api"

# "all": without it only the modules needed for the build are fetched, and
# the others would have no directory to read their notice files, so the
# result would depend on the local module cache. The download runs on a
# copy of go.mod, because it adds checksums to the go.sum next to it.
with tempfile.TemporaryDirectory() as tmp:
    for name in ("go.mod", "go.sum"):
        shutil.copy(api_dir / name, Path(tmp) / name)
    subprocess.run(
        ["go", "mod", "download", "-modfile", str(Path(tmp) / "go.mod"), "all"],
        cwd=api_dir,
        check=True,
    )
raw_json = subprocess.check_output(
    ["go", "list", "-mod=readonly", "-m", "-json", "all"],
    cwd=api_dir,
    text=True,
)

decoder = json.JSONDecoder()
pos = 0
modules = []
while pos < len(raw_json):
    while pos < len(raw_json) and raw_json[pos].isspace():
        pos += 1
    if pos >= len(raw_json):
        break
    obj, pos = decoder.raw_decode(raw_json, pos)
    if obj.get("Main"):
        continue
    modules.append(obj)

rows = []
for obj in sorted(modules, key=lambda m: m.get("Path", "")):
    module = obj.get("Path", "")
    version = obj.get("Version", "")
    if not module or not version:
        continue
    rel = "direct" if not obj.get("Indirect") else "transitive"
    mod_dir = Path(obj["Dir"]) if obj.get("Dir") else None
    notice_files = []
    if mod_dir and mod_dir.exists():
        for p in mod_dir.rglob("*"):
            if (
                p.is_file()
                and p.suffix.lower() not in {".go", ".s", ".c", ".h"}
                and p.name.lower().startswith(("license", "notice", "credit", "copying"))
            ):
                notice_files.append(str(p.relative_to(mod_dir)))
    notice_summary = "; ".join(sorted(notice_files)) if notice_files else "-"
    rows.append((module, version, rel, notice_summary))

# Copied files are invisible to go list.
try:
    copied = parse_copied_sources((root / COPIED_SOURCES).read_text())
except ValueError as exc:
    raise SystemExit(str(exc)) from exc
for module, version, directory in copied:
    path = root / directory
    if not path.is_dir() or path.resolve() != path:
        raise SystemExit(f"{COPIED_SOURCES}: missing or linked directory {directory}")
    files = [p for p in path.iterdir() if not p.is_symlink() and p.is_file()]
    if not any(p.stem.lower() in {"license", "licence", "copying"}
               and p.suffix.lower() in {"", ".txt", ".md"} and p.stat().st_size for p in files):
        raise SystemExit(f"{COPIED_SOURCES}: missing license file in {directory}")
    notice_files = sorted(
        p.name for p in files
        if p.suffix.lower() not in {".go", ".s", ".c", ".h"}
        and p.name.lower().startswith(("license", "licence", "notice", "credit", "copying"))
    )
    rows.append((module, version, f"copied ({directory})", "; ".join(notice_files)))
rows.sort(key=lambda row: row[0])

print("module\tversion\trelationship\tlicense_notice_files")
for row in rows:
    print("\t".join(cell.replace("\t", " ").replace("\n", " ") for cell in row))
PY

python3 <<'PY' > "$OUT/python-ml-direct.tsv"
from pathlib import Path
import json
import os
import re
import urllib.request

root = Path.cwd()
requirements = root / "services/ml/requirements.txt"
fetch = os.environ.get("SKADIA_FETCH_PYPI") == "1"

def normalize_name(spec: str) -> str:
    if " @ " in spec:
        return spec.split(" @ ", 1)[0].strip()
    name = re.split(r"[<>=!~;\[]", spec, maxsplit=1)[0].strip()
    return name

def exact_version(spec: str) -> str:
    m = re.search(r"==\s*([A-Za-z0-9_.!+-]+)", spec)
    return m.group(1) if m else ""

LICENSE_OVERRIDES = {
    "fastapi": "MIT",
    "uvicorn": "BSD-3-Clause",
    "asyncpg": "Apache-2.0",
    "nats-py": "Apache-2.0",
    "scipy": "BSD-3-Clause; wheel metadata may include bundled OpenBLAS/GCC runtime notices",
    "numpy": "BSD-3-Clause AND 0BSD AND MIT AND Zlib AND CC0-1.0",
    "shapely": "BSD-3-Clause",
    "scikit-learn": "BSD-3-Clause",
    "httpx": "BSD-3-Clause",
    "aioboto3": "Apache-2.0",
    "neurokit2": "MIT",
    "tsfel": "BSD License classifier; exact BSD variant not declared in PyPI metadata",
    "ruptures": "BSD-2-Clause",
    "python-json-logger": "BSD-2-Clause",
    "torch": "BSD-3-Clause",
    "transformers": "Apache-2.0",
    "Pillow": "MIT-CMU",
    "pillow-heif": "BSD-3-Clause; package metadata also lists bundled-license files",
    "pillow-jxl-plugin": "GPL-3.0-only",
    "chronos-forecasting": "Apache-2.0",
}

def license_from_info(name: str, info: dict) -> str:
    if name in LICENSE_OVERRIDES:
        return LICENSE_OVERRIDES[name]
    expression = (info.get("license_expression") or "").strip()
    if expression:
        return expression
    value = (info.get("license") or "").strip().replace("\n", " ")
    classifiers = [c for c in info.get("classifiers") or [] if c.startswith("License ::")]
    if value:
        compact = re.sub(r"\s+", " ", value)
        return compact[:240] + ("..." if len(compact) > 240 else "")
    return "; ".join(classifiers)

def fetch_pypi(name: str, version: str) -> tuple[str, str]:
    if not fetch:
        return "", "not fetched"
    url = f"https://pypi.org/pypi/{name}/{version}/json" if version else f"https://pypi.org/pypi/{name}/json"
    try:
        with urllib.request.urlopen(url, timeout=15) as resp:
            data = json.load(resp)
        return license_from_info(name, data.get("info") or {}), url
    except Exception as exc:
        return "", f"fetch failed: {exc}"

print("package\trequirement\tpinned_version\tlicense_metadata\tsource")
for raw in requirements.read_text().splitlines():
    line = raw.strip()
    if not line or line.startswith("#"):
        continue
    name = normalize_name(line)
    version = exact_version(line)
    if name == "granite-tsfm":
        pinned_sha = line.rsplit("@", 1)[1].strip() if "@" in line else ""
        print("\t".join([
            name,
            line,
            pinned_sha,
            "Apache-2.0",
            "GitHub source LICENSE at pinned commit",
        ]))
        continue
    lic, source = fetch_pypi(name, version)
    if not version:
        source += "; requirement is not fully pinned"
    print("\t".join([
        name,
        line,
        version,
        lic,
        source,
    ]))
PY

python3 <<'PY' > "$OUT/container-images.tsv"
from pathlib import Path
import re

root = Path.cwd()
files = [root / "docker-compose.yml"]
files.extend(root.glob("services/*/Dockerfile"))
files.append(root / "frontend/Dockerfile")

print("source_file\tline\tkind\timage")
for file in sorted(set(files)):
    if not file.exists():
        continue
    for line_no, raw in enumerate(file.read_text().splitlines(), 1):
        stripped = raw.strip()
        if stripped.startswith("image:"):
            image = stripped.split("image:", 1)[1].strip()
            print(f"{file.relative_to(root)}\t{line_no}\tcompose-image\t{image}")
        match = re.match(r"FROM\s+([^\s]+)", stripped)
        if match:
            print(f"{file.relative_to(root)}\t{line_no}\tdockerfile-base\t{match.group(1)}")
        match = re.search(r"COPY\s+--from=([^\s]+)", stripped)
        if match:
            print(f"{file.relative_to(root)}\t{line_no}\tdockerfile-copy-from\t{match.group(1)}")
PY

python3 <<'PY' > "$OUT/data-sources.tsv"
rows = [
    ("source", "purpose", "repo_locations", "notice"),
    ("BRouter", "HTTP routing engine, RD5 segment generation JAR, shipped routing profiles", "config/brouter/profiles; services/api/Dockerfile; docker-compose.yml", "BRouter is MIT licensed. Shipped profiles match abrensch/brouter v1.7.8 misc/profiles2 for the local filenames."),
    ("BRouter segment downloads", "Prebuilt RD5 segment data", "scripts/brouter-download-segments.sh; services/api/internal/osm/brouter_download.go", "Downloaded runtime data is not committed; users should follow the upstream service/data terms."),
    ("OpenStreetMap", "Map data, local OSM import, enrichment, routing graph input", "services/api/internal/osm; services/api/internal/migrate/migrations/000333_map_layers.up.sql; frontend/src", "OSM-derived data requires OpenStreetMap attribution and ODbL compliance where applicable."),
    ("OpenStreetMap extract index (Geofabrik)", "Region catalogue: extract URLs, names, parents and simplified clipping polygons", "services/api/cmd/gen-osm-catalog; services/api/internal/osm/catalog", "Generated derived database under ODbL 1.0: © OpenStreetMap contributors; extract boundaries © Geofabrik GmbH. See services/api/internal/osm/catalog/CATALOG_LICENSE.md."),
    ("Protomaps PMTiles", "Offline basemap bundle source", "scripts/download-pmtiles.sh; services/api/internal/migrate/migrations/000333_map_layers.up.sql", "Downloaded runtime data is not committed; notices should preserve Protomaps/OpenStreetMap attribution."),
    ("Protomaps basemap assets", "Self-hosted offline basemap glyphs (Noto Sans) and v4 sprites", "frontend/basemap-assets.manifest.json; frontend/scripts/fetch-basemap-assets.mjs; THIRD_PARTY_NOTICES.md", "Fetched and checksum-verified at build time; glyphs are SIL OFL 1.1 (OFL.txt shipped alongside glyphs), sprites are MIT-licensed (derived from tangrams/icons)."),
    ("Copernicus GLO-30 DEM", "Elevation data for DEM import and BRouter/HGT conversion", "scripts/dem-download-glo30.sh; scripts/dem-download-all-regions.sh", "Downloaded runtime data is not committed; source is Copernicus GLO-30 via AWS Open Data mirror."),
    ("Nominatim / Photon", "Optional external geocoding fallback", "services/api/internal/migrate/migrations/000300_reverse_geocode_cache_and_fallback_settings.up.sql", "Only used when configured; operators must comply with provider terms and rate limits."),
    ("Model amazon/chronos-t5-small", "Time series forecasting in the ML service", "services/ml/models/tsfm.py", "Model weights under Apache-2.0 (model card); downloaded at runtime, not committed."),
    ("Model google/siglip2-so400m-patch14-384", "Image embeddings in the ML service", "services/ml/models/clip.py", "Model weights under Apache-2.0 (model card); downloaded at runtime, not committed."),
    ("Model ibm-granite/granite-timeseries-tspulse-r1", "Time series anomaly scores in the ML service", "services/ml/models/tsfm.py", "Model weights under Apache-2.0 (model card); downloaded at runtime, not committed."),
    ("Model ibm-granite/granite-timeseries-ttm-r2", "Time series forecasting in the ML service", "services/ml/models/tsfm.py", "Model weights under Apache-2.0 (model card); downloaded at runtime, not committed."),
    ("OpenFreeMap", "Hosted vector basemap styles (dark), tiles, sprites, and fonts", "services/api/internal/migrate/migrations/000390_map_layers_openfreemap_dark.up.sql; services/api/internal/middleware/security.go", "Keyless external style and tile service; preserves OpenFreeMap, OpenMapTiles, and OpenStreetMap attribution."),
]
for row in rows:
    print("\t".join(cell.replace("\t", " ").replace("\n", " ") for cell in row))
PY

printf 'Generated third-party inventories in %s\n' "$OUT"

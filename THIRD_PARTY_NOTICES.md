# Third-Party Notices

Skadia is licensed under the GNU Affero General Public License v3.0, see
[`LICENSE`](LICENSE).

This file records third-party software, runtime images, and data sources used
by the public Skadia distribution. Detailed inventories are generated from the
current dependency manifests into [`legal/dependency-inventory/`](legal/dependency-inventory/).

Regenerate the inventories after dependency changes:

```sh
scripts/legal/generate-third-party-inventory.sh
```

A scheduled check regenerates them and reports when the committed files are
out of date. `SKADIA_FETCH_PYPI=1` adds licence data from PyPI to the Python
list for a local look; the committed list is generated without it. The
licences of all installed Python packages are checked from the built ML
image instead.

## Dependency Inventories

| Inventory | Source |
|---|---|
| [`npm-frontend.tsv`](legal/dependency-inventory/npm-frontend.tsv) | `frontend/package-lock.json` |
| [`go-api-modules.tsv`](legal/dependency-inventory/go-api-modules.tsv) | `services/api/go.mod` and `services/api/go.sum` |
| [`python-ml-direct.tsv`](legal/dependency-inventory/python-ml-direct.tsv) | `services/ml/requirements.txt` |
| [`container-images.tsv`](legal/dependency-inventory/container-images.tsv) | `docker-compose.yml` and Dockerfiles |
| [`data-sources.tsv`](legal/dependency-inventory/data-sources.tsv) | Curated runtime data/source inventory |

## Go API Modules

Go API dependencies are pinned in `services/api/go.mod` and verified via
`services/api/go.sum`. Their upstream license, notice, credit, and copying
files are recorded in `go-api-modules.tsv`.

Notable upstream notice files include:

- `github.com/muktihari/fit` — BSD-3-Clause plus the accompanying FIT SDK
  license file (`LICENSE-FIT-SDK` in the upstream module).
- `github.com/aws/aws-sdk-go-v2` and `github.com/aws/smithy-go` — Apache-2.0
  license and NOTICE files.
- `github.com/prometheus/*` modules — Apache-2.0 license and NOTICE files.
- `github.com/microcosm-cc/bluemonday` — license and credits files.
- `github.com/ringsaturn/tzf` — MIT license, NOTICE file, and additional
  `LICENSE_ANTI_CSDN.md` file retained from upstream.
- `go.yaml.in/yaml/v2`, `go.yaml.in/yaml/v3`, and `gopkg.in/yaml.v3` — license
  and NOTICE files.

## Frontend Packages

Frontend packages are listed in `npm-frontend.tsv`. Most packages declare
permissive licenses in `package-lock.json`; non-MIT licenses include Apache-2.0,
BSD variants, ISC, MPL-2.0, OFL-1.1, CC0-1.0, and related permissive forms.

Known npm metadata exceptions:

- `rw@0.1.4` has no package-lock license field, but the generator records the
  BSD-style license file shipped in the installed npm package.
- `get-closest@0.0.4` has no package-lock license field, but the generator
  records its MIT license from the installed package metadata.

The frontend also uses `@fontsource-variable/inter`, which is licensed under
OFL-1.1.

The frontend image serves package-required license text for bundled assets
from `/third-party-notices.txt`.

The PDF preview serves files of `pdfjs-dist` from `/assets/pdfjs/<version>/`:
the worker (Apache-2.0), the packed character maps (BSD-3-Clause), the standard
fonts (BSD-3-Clause; the Liberation Sans fonts under the GNU GPL v2 with a font
exception) and the JavaScript fallback image decoders (BSD-2-Clause,
BSD-3-Clause and Apache-2.0). The build copies them from the installed package
together with the license files it ships for them (`LICENSE`,
`cmaps/LICENSE`, `standard_fonts/LICENSE_*`, `wasm/LICENSE_*`), which are
served next to the files. The worker and the viewer library come from the
package's legacy build, which includes polyfills from `core-js` (MIT); its
license text is part of `/third-party-notices.txt`.

The Liberation Sans fonts (`standard_fonts/LiberationSans-*.ttf`) are shipped
unmodified, as `pdfjs-dist` contains them. The same files are part of the
pdf.js source repository named in the package metadata,
<https://github.com/mozilla/pdf.js>, under `external/standard_fonts/` at the
tag of the shipped version (`v<version>`), together with their license file
`LICENSE_LIBERATION`.

## ML Service Packages

Direct ML service requirements are listed in `python-ml-direct.tsv`.

Important limitations:

- `services/ml/requirements.txt` currently contains version ranges for several
  packages. The exact transitive Python dependency set is therefore not fixed
  until installation resolves those ranges.
- `granite-tsfm` is installed from a pinned Git commit and is listed separately
  in the inventory as Apache-2.0 based on the source license at that commit.
- `pillow-jxl-plugin` is listed as GPL-3.0-only from its upstream source
  license; review this dependency before changing Skadia's distribution model.
- Scientific Python wheels can bundle native libraries with their own notices;
  preserve wheel-provided license files in binary distributions.
- The ML service downloads model weights at runtime; they are not part of the
  repository. Their sources and licences are listed in `data-sources.tsv`.

## Runtime Images

Runtime and build images are listed in `container-images.tsv`. The stack uses
images for PostgreSQL/TimescaleDB, Garage, NATS, BRouter, Martin, Ollama,
Traefik, Node.js, nginx, Python, Go, and Debian.

Image licenses and notices are governed by the image publishers and the packages
inside each image. When publishing built images, retain image-layer notices and
source-offer obligations required by the base image and installed packages.

## Routing, Map, And Data Sources

Skadia uses runtime data sources that are not committed to the repository but
still carry attribution and usage obligations:

- BRouter is used for external routing, RD5 segment handling, and shipped
  routing profiles. The shipped profile files match `abrensch/brouter` `v1.7.8`
  `misc/profiles2` for the local filenames.
- OpenStreetMap-derived data is used for map layers, routing, enrichment, and
  local imports. Preserve OpenStreetMap attribution and ODbL compliance where
  applicable.
- The region catalogue in `services/api/internal/osm/catalog/` (JSON files)
  is committed. It is generated by `services/api/cmd/gen-osm-catalog` from the
  Geofabrik extract index (extract URLs, names, parents and clipping polygons,
  simplified) and is a derived database offered under the Open Database
  License 1.0: © OpenStreetMap contributors; extract boundaries © Geofabrik
  GmbH. See `services/api/internal/osm/catalog/CATALOG_LICENSE.md`.
- Protomaps PMTiles are used for offline basemap workflows. Preserve the
  Protomaps and OpenStreetMap attribution required by the downloaded data.
- The PMTiles archive format code in `services/api/internal/offlinemap/pmtiles/`
  is copied, in trimmed and adapted form, from `github.com/protomaps/go-pmtiles`
  v1.31.2 (BSD-3-Clause, Copyright 2021 Protomaps LLC). The license text is
  kept in `services/api/internal/offlinemap/pmtiles/LICENSE`. Because it is
  a copy, its version and directory are tracked in
  [copied sources](legal/copied-sources.tsv).
- Protomaps basemap assets (fetched and checksum-verified at build time from
  `protomaps/basemaps-assets`, served under `/basemap-assets/`):
  - Pre-rendered Noto Sans glyph PBFs are licensed under the SIL Open Font
    License 1.1 (`OFL.txt` is shipped alongside the glyphs).
  - Map sprites (`v4` light and dark themes) are MIT-licensed and derived from
    `tangrams/icons`.
- Copernicus GLO-30 DEM tiles are downloaded from the AWS Open Data mirror for
  elevation workflows.
- BRouter RD5 segment files are downloaded from `brouter.de` when operators use
  the segment download workflow.
- Nominatim and Photon are optional external geocoding fallbacks. Operators
  must comply with the configured provider's terms and rate limits.

## Device And Format Metadata

Skadia reads FIT, GPX, and TCX files and uses device/profile metadata derived
from implementation code, FIT protocol definitions, observed product names, and
documented public sources. When adding new device metadata, keep provenance in
the generator/source data instead of editing generated public lists by hand.

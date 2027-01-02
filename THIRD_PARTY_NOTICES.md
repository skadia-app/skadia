# Third-Party Notices

Skadia is licensed under the GNU Affero General Public License v3.0, see
[`LICENSE`](LICENSE).

This file records third-party software, runtime images, and data sources used
by the public Skadia distribution. The [Third-party inventory workflow](https://github.com/skadia-app/skadia/actions/workflows/inventory.yml)
generates five lists on relevant pull requests, weekly and on request.
Download the `third-party-inventory` artifact from a run or generate the
lists locally with Bash, Node.js, Python 3, Go and network access for Go modules.

```sh
scripts/legal/generate-third-party-inventory.sh --check
```

The default output directory is `tmp/third-party-inventory/`. Pass a directory
after `--check` to choose another location. The check reports missing npm
license metadata, invalid copied sources and empty inventories.
Set `SKADIA_FETCH_PYPI=1` to look up additional Python metadata locally.
The separate licence workflow checks installed packages in the built ML image.

## Dependency Inventories

| Inventory | Source |
|---|---|
| `npm-frontend.tsv` | `frontend/package-lock.json` |
| `go-api-modules.tsv` | `services/api/go.mod`, `services/api/go.sum` and [copied sources](legal/copied-sources.tsv) |
| `python-ml-direct.tsv` | `services/ml/requirements.txt` |
| `container-images.tsv` | `docker-compose.yml` and Dockerfiles |
| `data-sources.tsv` | Curated runtime data/source inventory |

## Go API Modules

Go API dependencies are pinned in `services/api/go.mod` and verified via
`services/api/go.sum`. Their upstream license, notice, credit, and copying
files are recorded in the generated `go-api-modules.tsv`.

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

The generated `npm-frontend.tsv` lists packages from the frontend lockfile,
including development and build dependencies. It records declared licenses
such as MIT, Apache-2.0, BSD variants, ISC, MPL-2.0, OFL-1.1 and CC0-1.0.

The generator uses two version-specific overrides for missing lockfile data.
It records the BSD-style license file for `rw@0.1.4` and MIT for
`get-closest@0.0.4`. Installed frontend packages do not affect the inventory.

The frontend also uses `@fontsource-variable/inter`, which is licensed under
OFL-1.1.

### Web application notices

The production build generates notices for packages used by the web
application, identified embedded components, fonts, icons and other bundled
assets. Embedded components can have their own license terms even when
they have no separate entry in the lockfile.

Open **About Skadia** in Settings or visit `/licenses` without signing in
to search by component name or license. Download the notices as plain text
from `/third-party-notices.txt` or as JSON from `/third-party-notices.json`.

### PDF preview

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

Direct ML service requirements are listed in the generated `python-ml-direct.tsv`.

Important limitations:

- `services/ml/requirements.txt` currently contains version ranges for several
  packages. The exact transitive Python dependency set is therefore not fixed
  until installation resolves those ranges.
- `pillow-jxl-plugin` is listed as GPL-3.0-only from its upstream source
  license; review this dependency before changing Skadia's distribution model.
- Scientific Python wheels can bundle native libraries with their own notices;
  preserve wheel-provided license files in binary distributions.
- The ML service downloads model weights at runtime; they are not part of the
  repository. The ONNX export `upshift/siglip2-so400m-patch14-384-onnx`
  and its base model `google/siglip2-so400m-patch14-384` list Apache-2.0 on
  their model cards. The speech recognition models
  `handy-computer/cohere-transcribe-2.0-gguf` and
  `handy-computer/cohere-transcribe-2.0-nano-gguf` list Apache-2.0, the voice
  detection model `handy-computer/silero-vad-v6.2-gguf` lists MIT.
- With a graphics card, the ML service also downloads an eleven-second excerpt
  of [John F. Kennedy's inaugural address](https://commons.wikimedia.org/wiki/File:JFK_inaugural_address.ogg)
  from 1961 to check the card. The speech is in the public domain as a work of
  the U.S. federal government. The repository it comes from is MIT licensed.

## Runtime Images

Runtime and build images are listed in the generated `container-images.tsv`. The stack uses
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
  `misc/profiles2` for the local filenames; `lookups.dat` matches `v1.7.11`.
- OpenStreetMap-derived data is used for map layers, routing, enrichment, and
  local imports. Preserve OpenStreetMap attribution and ODbL compliance where
  applicable.
- The region catalogue in `services/api/internal/osm/catalog/` (JSON files)
  is committed. It is generated by `services/api/cmd/gen-osm-catalog` from the
  Geofabrik extract index (extract URLs, names, parents and clipping polygons,
  simplified) and is a derived database offered under the Open Database
  License 1.0: © OpenStreetMap contributors; extract boundaries © Geofabrik
  GmbH. See `services/api/internal/osm/catalog/CATALOG_LICENSE.md`.
- Trail closures are loaded from Digitize the Planet
  (<https://digitizetheplanet.org/>). Every notice carries its own license;
  only notices under a license that was checked are stored and shown, with
  their publisher, license and link. The checked licenses, the wording of the
  terms and the day of the check are in
  `services/api/internal/geonotice/sources.json`.
- German weather warnings and their areas come from Deutscher Wetterdienst
  (<https://dwd.de/warnungen>, <https://creativecommons.org/licenses/by/4.0/>).
  The original texts are unchanged. Skadia draws the map and its legend.
  © GeoBasis-DE / BKG 2021 (Daten modifiziert), <https://www.bkg.bund.de/>.
- Avalanche reports are loaded from the warning services of Tyrol, South Tyrol,
  Trentino and Carinthia (<https://avalanche.report/>), of Bavaria
  (<https://lawinenwarndienst.bayern.de/>) and of Switzerland, the WSL
  Institute for Snow and Avalanche Research SLF (<https://www.slf.ch/>). They
  are licensed under CC BY 4.0. Skadia shortens and edits them and says so,
  names the service and links to its report. The wording of the terms and the
  day of the check are in `services/api/internal/geonotice/sources.json`.
- The outlines and names of the regions in
  `services/api/internal/geonotice/regions/` are committed. They are generated
  by `services/api/cmd/gen-avalanche-regions` from the EAWS regions
  (<https://gitlab.com/eaws/eaws-regions>), which are dedicated to the public
  domain under CC0 1.0. The WSL Institute for Snow and Avalanche Research SLF
  states CC BY 4.0 for the warning regions of Switzerland on its own site, so
  the layer names it with a link.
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
  elevation workflows. Terrain pictures (`GET /api/v1/elevation/relief`) are
  drawn from them and need this notice where they are shown: produced using
  Copernicus WorldDEM-30 © DLR e.V. 2010-2014 and © Airbus Defence and Space
  GmbH 2014-2018 provided under COPERNICUS by the European Union and ESA; all
  rights reserved. The organisations in charge of the Copernicus programme by
  law or by delegation do not incur any liability for any use of the Copernicus
  WorldDEM-30.
- BRouter RD5 segment files are downloaded from `brouter.de` when operators use
  the segment download workflow.
- Nominatim and Photon are optional external geocoding fallbacks. Operators
  must comply with the configured provider's terms and rate limits.

## Device And Format Metadata

Skadia reads FIT, GPX, and TCX files and uses device/profile metadata derived
from implementation code, FIT protocol definitions, observed product names, and
documented public sources. When adding new device metadata, keep provenance in
the generator/source data instead of editing generated public lists by hand.

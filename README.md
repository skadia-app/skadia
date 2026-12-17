<div align="center">

<h1>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/skadia-wordmark-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/skadia-wordmark-light.svg">
    <img alt="Skadia" src="docs/assets/skadia-wordmark-light.svg" height="56">
  </picture>
</h1>

</div>

Skadia is a self-hosted fitness and outdoor activity platform for cycling, running, hiking, mountaineering, skiing, swimming, and more. It imports recordings from your watches, bike computers, and existing archives, bringing together GPS mapping, local route planning, segment leaderboards, tagging and rule-based automation, equipment maintenance, and training and health analytics on your own server, with multi-user access control and a web interface in five languages (`de`, `en`, `fr`, `it`, `es`).

> **Status:** Active pre-release development. Prebuilt container images are not yet published, and public long-form documentation is still being prepared. Review `.env.example` and backup settings before storing production data.

[Features](#features) | [Quick Start](#quick-start) | [Profiles & Resources](#deployment-profiles--resource-usage) | [Local Geodata](#local-geodata-maps-routing--elevation) | [Privacy](#network-access--privacy) | [Scope](#scope--non-goals) | [Tech Stack](#tech-stack)

---

## Features

### Activity Import, Editing & Export

- **Formats, Multisport & Export:** Native parsing for FIT (including FIT Developer Data Fields), GPX, and TCX files, manual and indoor/virtual entries, multisport grouping, single-activity export (Original, GPX, TCX, FIT), and bulk ZIP downloads.
- **Archive Imports, Connectors & Hot Folder:** Guided archive importers (with duplicate handling and date filters) for Garmin exports (activities, gear, profile, courses, steps, sleep, weight, and wearable monitoring data) and Strava exports (activities, gear, profile, privacy zones, routes, and media), an online Komoot connector (recorded tours, routes, and tour photos), and an optional hot-folder watcher (`disabled`, `admin-only`, or `self-service`).
- **Non-Destructive Stream Editor:** Interpolate or remove GPS outliers using sport-specific speed limits, trim start or end sections, and split one recording into two activities. Edits are stored as sidecars so original streams remain restorable.

### Multi-Device Recordings, Comparison & Fusion

- **Co-Recording Groups & Device Comparison:** Rejects exact SHA-256 and GPS-identical duplicates, links simultaneous multi-device recordings (for example a GPS watch and a cycling computer) into one group, and marks the sensor-richest file as primary so secondary recordings never double-count in stats, training load, records, or heatmaps. Compare all devices on an overlaid multi-track map, shared-time-axis stream charts (heart rate, power, pace/speed, elevation, cadence), and a metric summary table.
- **Stream-by-Stream Fusion Editor:** Merge 2 to 6 co-recorded files into one activity by selecting each stream from its best source (GPS, altitude, heart rate, power, running dynamics, pedal analytics). Source recordings stay preserved and fusions remain reversible.

### Maps, Heatmaps & Terrain Enrichment

- **Map Modes, Inspector & Custom Maps:** Explore your history in **Tracks**, **Heatmap**, or **Terra Incognita** (explored-area fog-of-war) mode with sport, modifier, date, tag, gear, and device filters, plus personal custom annotation maps with markers. Clicking a track in Tracks mode highlights its full course and lists overlapping activities at that point. *(Main-map Tracks and Heatmap vector tiles require the `full` profile; single-activity maps and Terra Incognita work in `core`.)*
- **Surfaces, Way Types & Stream Coloring:** OpenStreetMap enrichment breaks down tracks by surface (asphalt, gravel, natural path, rock, snow, and more), way type, and passed summits, waters, and settlements, with synchronized hover markers between charts and map. Color activity tracks by heart rate, power, speed/pace, elevation, cadence, or temperature.
- **Map Layers, Summits & Privacy Zones:** Built-in online map styles, self-hosted vector tiles (Martin), admin- and user-defined tile URLs, automatic summit collection, server-side privacy-zone coordinate masking on activity API responses, and privacy-zone intersection confirmation before publishing segments.

### Mechanical Lift Detection

- **Hybrid Detection:** Identifies chairlifts, surface lifts (T-bars), gondolas, and aerial tramways (including downhill cable-car rides) using OpenStreetMap aerialway snapping and GPS stream heuristics across four modes (both on, OSM-snap only, heuristic only, or off), configurable per user and per activity.
- **Review & Subtraction:** Inspect detected rides with endpoint markers and OSM lift overlays on an interactive map, confirm or reject individual rides, and automatically subtract confirmed lift distance, ascent, and descent from activity statistics and gear wear totals (overridable per activity).

### Route Planning & Local Routing

- **Dual-Engine Outdoor Planner:** Design outdoor routes with waypoints, per-leg off-road toggles, and target-distance route suggestions. Supports BRouter (`core` and `full`) and an integrated local outdoor routing engine (`full`) with customizable profiles and JSON import/export.
- **Terrain & Difficulty Preview:** Preview DEM elevation profiles, surface and trail-type shares, forest and protected-area coverage, water and low-traffic-noise descriptors, passed summits, trail-visibility penalties, and hiking (SAC T1 to T6), mountain-bike (S0 to S5), and via ferrata (K1 to K6, plus unscaled `K?` warnings) badges with interactive map highlighting (`full` profile; BRouter also displays trail, surface, and SAC/MTB metadata when present in routing segments).

### Segments, Courses & Leaderboards

- **Segments & Checkpoint Courses:** Automatic GPS matching for standard, trail, lap, winter sports, water sports, and OSM-imported lift segments, free-path checkpoint courses defined by ordered controls, and rankable courses published from saved routes.
- **Editor, Filtering & Privacy-Aware Rankings:** Create segments from activity tracks or drawn map paths, filter by sport, SAC/MTB difficulty, surface, visibility, and map viewport, and track personal effort history and bidirectional leaderboards where other users' heart rate, power, and speed stay private.

### Training Load, Workouts & Health

- **Training Load, Records & Comparison:** Multi-sport Performance Management Chart (CTL/ATL/TSB), customizable heart-rate, power, and pace zones, automatic Best Efforts, personal records and PR timeline, multi-year progression overlays, 6-slot activity comparison across separate workouts, running form metrics, dive analytics, calendar, and dashboard.
- **Structured FIT Workouts:** Automatically extracts structured workout definitions (steps, target durations, distances, and intensity zones) from imported FIT files and links completed activities to them.
- **Health Tracking:** Track daily steps, sleep, HRV, resting heart rate, SpO2, weight, and blood pressure alongside physiological profile thresholds (FTP, LTHR); blood glucose is extracted from activity FIT developer-data streams when present.

### Tags & Automation Rules Engine

- **Four Tag Categories:** Organize activities with custom color tags (including tag merging), built-in **system tags** (Loop, E-Bike, Commute, Indoor, Virtual, Frost, Night, Lift), automatic **weather tags**, and map-based **location tags** (pin, radius, or polygon) that link GPS-less indoor sessions to a gym or pool and backfill local weather and sun times.
- **Rules Engine with Dry Run:** Run priority-ordered rules on import, after enrichment, or retroactively across your library, with **Dry Run** previews before writing changes. Combine nested AND/OR groups and if/else-if/else branches across sport/sub-type, sensors and device IDs, circular or polygon geofences (start, end, pass-through, dwell time), time/season, distance/elevation, surface shares, and cumulative gear usage.
- **Everyday Automations & Auto-Naming:** Assign a bike automatically from its power-meter pedal ID, detect bidirectional home-to-work commutes via dual geofences, tag distance milestones, format titles with `{city}`, `{sport}`, or `{distance_km}` templates, exclude e-bike or test rides from statistics and heatmaps, send notifications or HTTP webhooks, and enable separate route-aware automatic activity naming.

### Gear, Component Wear & Device Registry

- **Equipment & Component Maintenance:** Track bikes, shoes, winter/water/diving/climbing gear, and individual component slots (`active`, `stored`, `retired`) with distance, time, activity, age, or elevation service intervals, near-due wear alerts, bike chain rotation, descent-meter totals, bike-setup snapshots, and component transfer compatibility checks.
- **Hardware & Sensor Registry:** Automatically catalogs recording devices, ANT+ and Bluetooth LE sensors, and FIT developer apps (such as running power pods, smart swim goggles, body-temperature sensors, and bike radar) with activity counts and first/last seen dates, device renaming, and device merging when firmware updates split one physical unit into two entries. See [SUPPORTED_DEVICES.md](SUPPORTED_DEVICES.md).

### Photos, Weather & Optional AI / ML

- **Photo Gallery, Geo-Positioning & Weather:** Activity- and day-grouped photo/video gallery with EXIF coordinate extraction, timestamp track snapping, and drag-and-drop placement along a GPS track, plus per-activity historical weather enrichment (enabled by default; toggleable per user).
- **Optional ML & LLM Workflows:** The `ml` profile adds daily 0 to 100 Readiness scoring, activity clustering, and semantic text-to-image photo search locally. With an LLM provider configured, `ml` also extracts draft gear entries (brand, model, price, weight) from uploaded PDF receipts or invoices into a review queue without external OCR services, and the `llm` profile (or an external compatible LLM endpoint) enables an experimental role-based chat assistant with route previews and write confirmations.

### Multi-User, Notifications & Portability

- **Access, Notifications & Localization:** Invite-only, approval-based, or open registration, real-time server-sent event (SSE) notification center, admin panel with audit log and per-user storage quotas, five UI languages, metric and imperial units, and customizable local library folder schemas.
- **Storage & GDPR Transfers:** Local filesystem storage by default or S3-compatible object storage (including bundled Garage), plus full single-ZIP and multi-part GDPR account export with browser and multipart HTTP API import.

---

## Quick Start

### Prerequisites

Skadia runs as a set of containers. You need a container runtime with Compose, Git, and a Bash shell. Pick your platform:

<details>
<summary><strong>Linux (primary tested path)</strong></summary>

- Docker with the Compose plugin, or Podman with Podman Compose (rootless Podman is the primary tested runtime).
- Git, OpenSSL, and standard POSIX shell tools.

Open a terminal in the folder where Skadia should live and continue with [Install and Start](#install-and-start).

</details>

<details>
<summary><strong>Windows 11 — WSL2 (recommended)</strong></summary>

1. Install WSL2 with a Linux distribution: run `wsl --install` in a PowerShell window opened as administrator, restart Windows, and create the Linux user when the distribution starts for the first time.
2. Install **Docker Desktop** from <https://www.docker.com/products/docker-desktop/> and keep the default **WSL2** backend enabled.
3. In Docker Desktop, open **Settings > Resources > WSL integration** and enable your Linux distribution. Without this, `docker` is missing inside the WSL2 shell.
4. Open a WSL2 Linux shell (for example via the Start menu entry of your Linux distribution) and check that `docker compose version` works.
5. Clone Skadia inside the Linux home directory (for example `~/skadia`), not under `/mnt/c/...`. The Linux filesystem gives better I/O performance, POSIX file modes, and PostgreSQL durability.
6. Continue with [Install and Start](#install-and-start) in that WSL2 shell.

</details>

<details>
<summary><strong>Windows 11 — Git Bash</strong></summary>

1. Install **Docker Desktop** from <https://www.docker.com/products/docker-desktop/> and start it once.
2. Install **Git for Windows** from <https://git-scm.com/download/win>. It includes **Git Bash** and `openssl`.
3. In Windows Explorer, open the folder where Skadia should live (preferably on an SSD with NTFS/ReFS; avoid FAT32/exFAT drives).
4. Hold **Shift**, right-click an empty area of the folder, and choose **Open Git Bash here** (on Windows 11 you may need **Show more options** first).
5. Continue with [Install and Start](#install-and-start) **in that Git Bash window**.

</details>

### Install and Start

> **Windows:** run the commands below in a WSL2 shell or in Git Bash, **not in PowerShell or CMD**. They cannot run the `.sh` scripts.

```bash
git clone https://github.com/skadia-app/skadia.git
cd skadia
./scripts/setup.sh
./scripts/compose.sh up -d --build --remove-orphans
```

Open the URL shown at the end of `./scripts/setup.sh` (by default `http://localhost:8080`).

- **Setup wizard:** `./scripts/setup.sh` creates `.env` (do not copy `.env.example` directly), detects Docker or Podman, generates secrets, and asks for the deployment mode, the `core`/`full` profile, optional ML and local LLM services, storage, email, registration, and an optional admin account. If you stop the wizard early, the next run asks all questions again and keeps already generated secrets.
- **Local language model:** The `llm` profile includes no model. After the first start, download one with `./scripts/compose.sh exec ollama ollama pull <model>` and select it in the Admin UI.
- **Local S3 via Garage:** If you choose *Local S3 via Garage* as storage, the wizard offers to initialize Garage at the end. If you skip that, run `./scripts/init-garage.sh --start` before `./scripts/compose.sh up`, otherwise the API cannot start.
- **Admin account:** When the wizard creates the admin account, sign in with the **email address** you entered, not the username. Without an admin account from the wizard, the first account registered in the browser becomes the administrator. If the admin settings in `.env` are invalid, the API does not start and logs the reason.
- **First build:** Prebuilt container images are not yet published, so the first `--build` compiles the web app and API locally (plus geospatial tools, and PyTorch if the ML service is enabled). Expect several minutes and multiple GB of downloaded base images and packages.
- **Access from other machines:** By default Skadia only listens on `127.0.0.1`. For LAN or internet access, choose the server mode in `./scripts/setup.sh`: a public domain with HTTPS via Let's Encrypt, plain HTTP on port 80 for a trusted local network, or your own reverse proxy in front of Skadia.
- **Ports and memory:** If port `8080` is taken, the wizard offers a free port and updates the URLs. It also picks PostgreSQL memory defaults from the detected RAM; see [Resource Usage](#resource-usage).
- `./scripts/compose.sh` runs Compose with the runtime and settings chosen during setup; use it for all later Compose commands.

<details>
<summary><strong>Advanced / platform notes</strong></summary>

- **btrfs:** PostgreSQL data directories must have copy-on-write disabled (`chattr +C`) before the database is initialized. `./scripts/setup.sh` applies this automatically for the default data path.
- **WSL2 memory reclaim (`vmmemWSL`):** During the first local image build, WSL2 caches several GiB of Linux page cache and may keep it allocated in Windows Task Manager even when containers are idle. Add `%USERPROFILE%\.wslconfig` and run `wsl --shutdown` once if you want Windows to reclaim build cache automatically:

  ```ini
  [wsl2]
  memory=8GB
  autoMemoryReclaim=gradual
  ```

- **Hyper-V backend:** If Docker Desktop uses the **Hyper-V** backend instead of WSL2, configure container memory limits under **Docker Desktop -> Settings -> Resources**.
- **Windows drives:** Running directly on NTFS/ReFS drives via Git Bash works, but bind mounts are slower and have no POSIX file modes; a WSL2 Linux filesystem is recommended for production data.

</details>

---

## Deployment Profiles & Resource Usage

### Core vs. Full Profile

Choose `SKADIA_DEPLOYMENT_PROFILE` during `./scripts/setup.sh`:

| Capability | `core` | `full` (default) |
| --- | --- | --- |
| Activity imports, multi-device fusion, editor, workouts, tags, rules, photos, analytics, gear, GDPR | Yes | Yes |
| Single-activity maps, custom annotation maps & Terra Incognita | Yes | Yes |
| Main-map **Tracks** & **Heatmap** vector tiles (`martin`) | No | Yes (`full-local-data`) |
| BRouter routing (after downloading routing segments) | Yes | Yes |
| Local OSM enrichment (surfaces, summits, OSM lift snap) | No | Yes |
| Integrated local routing engine, route suggestions, coverage & DEM | No | Yes |
| Heuristic lift detection | Yes | Yes |
| Public segment publishing & recompute | No | Yes |
| Storage backend | Local only | Local or S3 / Garage (`s3`) |
| Optional `ml` & local `llm` Compose profiles | Disabled (external LLM only for chat) | Optional (`ml`, `llm`) |

### Optional Compose Profiles

Configured via `COMPOSE_PROFILES` in `.env` (managed by `scripts/setup.sh`):

- `full-local-data`: Martin vector tile server for self-hosted vector maps, Tracks, and Heatmap tiles.
- `s3`: Bundled Garage S3-compatible object storage.
- `ml`: Python ML worker (daily Readiness score, activity clustering, CLIP photo embeddings, plus PDF receipt/document and vision extraction when an LLM provider is configured).
- `llm`: Local Ollama container for self-hosted LLM inference.
- `proxy`: Traefik reverse proxy (HTTPS via Let's Encrypt, or plain HTTP for trusted local networks); not used when Skadia runs behind your own reverse proxy.

### Resource Usage

CPU, memory, and disk requirements depend heavily on which profiles and geodata regions you enable:

- **Default tuning:** `./scripts/setup.sh` automatically selects `POSTGRES_SHARED_BUFFERS` and `POSTGRES_MEM_LIMIT` tiers based on detected container-runtime or host RAM (with conservative limits for `core`), while `docker-compose.yml` keeps `4GB` / `8g` as fallback defaults when run without `setup.sh`. Existing custom values in `.env` are preserved across setup re-runs.
- **Resource-intensive workloads:** Large local OpenStreetMap and DEM imports, local routing graph builds, and the optional `ml` and `llm` profiles use significantly more RAM, CPU, and disk space. CPU-only ML works without CUDA, and storage scales with imported map regions, elevation rasters, and media volume.
- **Multi-user scaling:** Larger multi-user or multi-replica deployments require shared storage or S3, tuned PostgreSQL settings, and workload-appropriate worker sizing.

---

## Local Geodata (Maps, Routing & Elevation)

**Recommended path (Admin UI):** Open **Settings -> Admin -> Geodata** as an administrator and add a region. Per region you choose which data the server provides: BRouter routing segments (works in both `core` and `full`), OpenStreetMap map data, Copernicus DEM elevation data and the routing and landscape data derived from them (`full` profile). A preview shows download size, disk space and duration before anything starts. All required geospatial tools run inside the API container, so no host geo packages are needed.

OpenStreetMap regions are always imported by the API itself (**Settings -> Admin -> Geodata**, administrators only); there is no host-side import script.

**Optional CLI helpers:** For headless server workflows:

```bash
# BRouter routing segments (required for routing in both core and full; regions: alps, dach, europe)
./scripts/brouter-download-segments.sh alps

# CLI Copernicus GLO-30 DEM download + import (full profile; requires raster2pgsql and psql on host)
./scripts/dem-download-glo30.sh
# Import from the directory the download script prints (DEM_HOST_PATH or <SKADIA_DATA_ROOT>/dem/glo30_tiles)
./scripts/dem-import.sh glo30 ./data/dem/glo30_tiles/ 30
```

Start with a small region for initial testing. Import time, disk usage, and RAM scale with region size.

---

## Network Access & Privacy

Core activity files, GPS streams, photos, gear, health entries, and imported geodata stay on your server. For transparency, note which features make outbound network requests:

- **Enabled by default:**
  - **Historical weather enrichment** queries Open-Meteo with activity start coordinates and timestamps on import (disable per user in Settings).
  - **Built-in online map styles** (OSM, OpenTopoMap, CyclOSM, Esri, CARTO) load map tiles directly in your browser unless you switch to local Martin vector tiles.
  - **Password breach check** sends a k-anonymity SHA-1 prefix to Have I Been Pwned during account registration and admin user creation.
- **Place search** uses local data by default. Once a user enables online search, they can request online results for individual searches. The server sends the search text, result limit, supported language (if available) and optional reference coordinates rounded to one decimal place to `https://photon.komoot.io/api`. Operators can set `SKADIA_GEOSEARCH_ONLINE_URL` to a custom search endpoint or `off` to disable online place search for everyone. An invalid URL disables online search. This setting is independent of reverse geocoding on import.
- **Opt-in only (disabled until configured):** External reverse-geocoding fallback on import (Nominatim/Photon), Open-Meteo elevation fallback, Komoot connector, Strava/Google social login, external LLM endpoints, HuggingFace model downloads (`ml`), and on-demand geodata downloads (GeoFabrik, BRouter, AWS Open Data).

---

## Scope & Non-Goals

- **No automatic cloud sync with Garmin Connect or Strava:** Garmin and Strava imports use exported archives; Strava OAuth is used for social login only. Komoot is currently the only online pull connector.
- **Web application only:** There is no native iOS or Android app.
- **No social network:** Skadia supports multi-user instances and shared segment leaderboards, not a public social feed or follower graph.
- **CLI geodata presets are Europe-focused:** Built-in shell presets cover European regions (`bavaria`, `dach`, `alps`, `europe`); other regions can be imported via the Admin UI or custom GeoFabrik/BRouter/DEM extracts.

---

## Tech Stack

| Layer | Technologies |
| --- | --- |
| **Backend API** | Go 1.27, Chi, pgx, NATS JetStream |
| **Web Frontend** | React 19, TypeScript, Vite, Tailwind CSS, MapLibre GL, ECharts, i18next |
| **Database** | PostgreSQL 18, TimescaleDB, PostGIS |
| **Maps & Routing** | BRouter, local routing graph engine, Martin vector tile server |
| **Optional Services** | Garage (S3), Python ML worker (PyTorch CPU), Ollama, Traefik |

---

## Configuration, Backups & Development

Use [`.env.example`](.env.example) as the reference for available environment variables (secrets also support `_FILE` variants). Common keys: `SKADIA_DATA_ROOT`, `SKADIA_APP_PORT`, `SKADIA_DEPLOYMENT_PROFILE`, `COMPOSE_PROFILES`, `STORAGE_BACKEND`, `REGISTRATION_MODE`, `HOTFOLDER_MODE`, and `POSTGRES_*`.

### Backups, Updates & Migrations

Back up your data before upgrades:

- **PostgreSQL:** Do not copy `${SKADIA_DATA_ROOT}/postgres` while PostgreSQL is running (this can produce a corrupted backup). Stop the stack first (`./scripts/compose.sh stop`) before a filesystem backup, or take a logical dump while running (`./scripts/compose.sh exec -T postgres pg_dump -U skadia skadia > backup.sql`).
- **Files & config:** Back up `${SKADIA_DATA_ROOT}/library`, `${SKADIA_DATA_ROOT}/exports` and `${SKADIA_DATA_ROOT}/imports` (unless backed by S3), and `.env` / secret files.
- **Migrations:** Schema up-migrations run automatically when the API container starts. Down-migration SQL files are manual recovery documentation only.

**Before restarting with hot folders enabled**, review the saved settings for each account and move files you want to keep out of watched directories. The first scan includes existing files. This also applies in admin-only mode, where administrators control the saved choices. A successful import removes the input file. To pause imports during the upgrade, disable hot folders on every instance first.

On installations with several API instances, use shared storage for watched directories and a common database with session-level advisory locks. Give each incoming file a distinct name within its account. The active indicator reflects the responding instance. Other instances normally pick up settings changes within a minute.

Migration 436 records unfinished imports. Complete interrupted imports before rolling back. A rollback removes the markers needed to resume them.

Allow time for database locks during map index changes, particularly if rebuilding indexes during a rollback. Existing map data remains in place. If repeated updates have left significant unused space, check available disk space and rewrite large tables during a separate maintenance window. A new map import replaces old land-use rows.

The retired processing queue no longer receives new messages. Its old messages expire automatically on standard streams without consumers. Review retained consumers or custom stream settings separately before removing old messages.

To update an existing installation (after backing up):

```bash
git pull
./scripts/compose.sh up -d --build --remove-orphans
```

### Local Development

Host prerequisites: **Node.js 26 LTS** (frontend; `frontend/.nvmrc`, the same major as CI and Docker; 22.12+ still works) and **Go 1.27+** (backend tests).

```bash
# Frontend dev server (http://localhost:5173)
cd frontend && npm ci && npm run dev

# Rebuild API container after backend changes
./scripts/compose.sh up -d --build api

# Focused backend tests (from services/api)
cd services/api && go test ./internal/garmin ./internal/fitimport
```

For local ML service development, copy `docker-compose.override.example.yml` to `docker-compose.override.yml` to bind-mount `./services/ml`, then enable it once with `SKADIA_ALLOW_COMPOSE_OVERRIDE=true ./scripts/setup.sh` (setup adds the file to `COMPOSE_FILE`).

---

## Documentation, Security & Contributing

- [SUPPORTED_DEVICES.md](SUPPORTED_DEVICES.md): Recognized recording devices, sensors, smart trainers, and FIT developer apps
- [CHANGELOG.md](CHANGELOG.md): Detailed change history
- [CONTRIBUTING.md](CONTRIBUTING.md): Development workflow, hooks, and pull-request conventions
- [SECURITY.md](SECURITY.md): Security scope and private vulnerability reporting
- [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md): Upstream licenses, runtime images, and data-source attributions

For questions use GitHub Discussions, for bugs and feature requests open a GitHub Issue, and for security vulnerabilities follow [SECURITY.md](SECURITY.md).

## License

Skadia is licensed under the GNU Affero General Public License v3.0. See [LICENSE](LICENSE).

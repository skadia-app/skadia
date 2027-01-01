<div align="center">

<h1>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/skadia-wordmark-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/skadia-wordmark-light.svg">
    <img alt="Skadia" src="docs/assets/skadia-wordmark-light.svg" height="56">
  </picture>
</h1>

**Self-Hosted Outdoor & Training Analytics Platform**

[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-F97316?style=flat-square)](LICENSE)
![Docker & Podman](https://img.shields.io/badge/containers-Docker%20%7C%20Podman-0969DA?style=flat-square)
![Formats](https://img.shields.io/badge/formats-FIT%20%C2%B7%20GPX%20%C2%B7%20TCX-F97316?style=flat-square)

[![Tests](https://img.shields.io/github/actions/workflow/status/skadia-app/skadia/tests.yml?branch=main&style=flat-square&label=tests)](https://github.com/skadia-app/skadia/actions/workflows/tests.yml)
[![CodeQL](https://img.shields.io/github/actions/workflow/status/skadia-app/skadia/codeql.yml?branch=main&style=flat-square&label=CodeQL)](https://github.com/skadia-app/skadia/actions/workflows/codeql.yml)

<br>

[Features](#features) · [Quick Start](#quick-start) · [Profiles & Resources](#deployment-profiles--resource-usage) · [Local Geodata](#local-geodata-maps-routing--elevation) · [Privacy](#network-access--privacy)

</div>

---

Skadia is a self-hosted platform for sports activities, training analytics, maps, local outdoor routing, and equipment maintenance. It imports FIT, GPX, and TCX recordings from watches, bike computers, smart trainers, and exported archives (including Garmin and Strava), covering both outdoor GPS sessions and indoor or sensor-only workouts.

Alongside activity and health analytics, Skadia automatically groups simultaneous multi-device recordings and lets you fuse their best sensor streams reversibly, automates tagging and gear assignment through a rules engine with dry-run previews, and detects and subtracts mechanical lifts. Locally on your server, it runs offline maps, outdoor route planning, and OpenStreetMap enrichment that detects passed summits and passes and breaks down tracks by surface, way type, forest coverage, and trail difficulty (SAC, MTB, via ferrata). An optional AI assistant (local or via an external LLM endpoint) can query and analyze your data, preview routes, and apply tool-assisted changes with confirmation. Skadia supports single- and multi-user setups with a web interface in five languages (`de`, `en`, `fr`, `it`, `es`).

> **Status:** Active pre-release development. Prebuilt container images are not yet published, and public long-form documentation is still being prepared. Review `.env.example` and backup settings before storing production data. Expect security problems at this stage: keep Skadia off the public internet and give access only to people you trust.

---

## Features

### Activity Import, Multi-Device Fusion & Editing

- **Formats, Multisport & Export:** Native parsing for FIT (including FIT Developer Data Fields), GPX, and TCX files, manual and indoor/virtual entries, multisport grouping, single-activity export (Original, GPX, TCX, FIT), and bulk ZIP downloads.
- **Archive Imports, Connectors & Hot Folder:** Guided archive importers (with duplicate handling and date filters) for Garmin and Strava exports, online connectors for Komoot (recorded tours, routes, and tour photos) and Garmin Connect (activities of your own account), and an optional hot-folder watcher (`disabled`, `admin-only`, or `self-service`).
- **Co-Recording Groups & Reversible Stream Fusion:** Rejects exact SHA-256 and GPS-identical duplicates, links simultaneous multi-device recordings (for example a watch and a bike computer) into one group without double-counting, and compares them on an overlaid map and shared-time-axis charts. Merge 2 to 6 co-recorded files stream by stream (GPS, altitude, heart rate, power, running dynamics, pedal analytics) while keeping original sources preserved.
- **Non-Destructive Stream Editor & Device Value Checks:** Remove or interpolate GPS outliers, trim start/end sections, and split recordings using restorable sidecar edits. Automated device value checks flag and correct implausible distance, elevation gain, and moving time values.

### Maps, Offline Geodata & Terrain Enrichment

- **Map Modes, Inspector & Custom Maps:** Explore your history in **Tracks**, **Heatmap**, or **Terra Incognita** (explored-area fog-of-war) mode with sport, modifier, date, tag, gear, and device filters, plus personal annotation maps. Clicking a track in Tracks mode highlights its full course and lists overlapping activities. *(Main-map Tracks and Heatmap vector tiles require the `full` profile; single-activity maps and Terra Incognita work in `core`.)*
- **Managed Offline Maps & Custom Layers:** Built-in online map styles, a managed offline basemap per region (served directly by the API), self-hosted vector tiles (Martin), and admin- or user-defined HTTPS tile URLs. Users can request new geodata regions directly from the UI.
- **Surfaces, Summits & Privacy Zones:** Local OpenStreetMap enrichment breaks down tracks by surface, way type, forest and protected-area coverage, SAC/MTB/via-ferrata difficulty, and passed summits, passes, waters, and settlements, with map/chart hover sync and track coloring by metric (HR, power, speed/pace, elevation, cadence, temperature). Includes automatic summit and pass collection and server-side privacy-zone coordinate masking.
- **Mechanical Lift Detection:** Hybrid OpenStreetMap aerialway snapping and GPS heuristics identify chairlifts, T-bars, gondolas, and cable cars across four configurable modes. Review detected rides on an interactive map and subtract confirmed lift distance, ascent, and descent from activity stats and gear wear.

### Route Planning & Segments

- **Dual-Engine Local Outdoor Planner:** Plan routes with waypoints, per-leg off-road toggles, and target-distance suggestions using BRouter (`core` and `full`) or the integrated local outdoor routing engine (`full`) with customizable profiles and JSON import/export.
- **Terrain & Difficulty Preview:** Preview DEM elevation profiles, surface and trail-type shares, forest and protected-area coverage, passed summits, and hiking (SAC T1 to T6), mountain-bike (S0 to S5), and via ferrata (K1 to K6) difficulty badges with interactive map highlighting (`full` profile).
- **Segments, Courses & Leaderboards:** Automatic GPS matching for standard, trail, lap, winter sports, water sports, and lift segments, free-path checkpoint courses, and courses published from saved routes. Create segments from tracks or drawn paths with personal effort history and privacy-aware leaderboards (other users' HR, power, and speed stay private).

### Training Load, Workouts & Health

- **Training Load, Records & Comparison:** Multi-sport Performance Management Chart (CTL/ATL/TSB), customizable HR, power, and pace zones, automatic Best Efforts, personal records and PR timeline, multi-year progression overlays, 6-slot activity comparison, running form metrics, dive analytics, calendar, and dashboard.
- **Structured FIT Workouts:** Automatically extracts structured workout definitions (steps, target durations, distances, and intensity zones) from imported FIT files and links completed activities to them.
- **Health Tracking:** Track daily steps, sleep, HRV, resting heart rate, SpO2, weight, and blood pressure alongside physiological thresholds (FTP, LTHR); blood glucose is extracted from FIT developer-data streams when present.

### Tags, Automation Rules & Gear

- **Four Tag Categories:** Custom color tags (with tag merging), built-in **system tags** (Loop, E-Bike, Commute, Indoor, Virtual, Frost, Night, Lift), automatic **weather tags**, and map-based **location tags** (pin, radius, or polygon) that link GPS-less indoor sessions and backfill local weather and sun times.
- **Rules Engine with Dry Run:** Run priority-ordered rules on import, after enrichment, or retroactively across your library with **Dry Run** previews. Combine nested AND/OR groups and if/else-if/else branches across sport/sub-type, sensors and device IDs, geofences (start, end, pass-through, dwell time), time/season, distance/elevation, surface shares, and gear usage (for example auto-assigning a bike from its power-meter ID, tagging commutes via dual geofences, formatting titles with `{city}` or `{distance_km}`, sending notifications or webhooks, or triggering scheduled tasks). Also supports separate route-aware automatic activity naming.
- **Equipment & Component Maintenance:** Track bikes, shoes, and winter, water, diving, or climbing gear with individual component slots (`active`, `stored`, `retired`), service intervals (distance, time, activities, age, elevation), wear alerts, bike chain rotation, descent-meter totals, setup snapshots, compatibility checks, and attached PDF/image document preview and printing.
- **Hardware & Sensor Registry:** Automatically catalogs recording devices, ANT+ and Bluetooth LE sensors, and FIT developer apps with activity counts, first/last seen dates, renaming, and device merging. See [SUPPORTED_DEVICES.md](SUPPORTED_DEVICES.md).

### Photos, Weather & Optional AI / ML

- **Photo Gallery & Weather:** Activity- and day-grouped photo/video gallery with EXIF coordinate extraction, timestamp track snapping, and drag-and-drop placement along GPS tracks, plus per-activity historical weather enrichment (enabled by default; toggleable per user).
- **Optional ML & AI Assistant:** The `ml` profile adds local 0 to 100 Readiness scoring, activity clustering, and semantic text-to-image photo search. With an LLM provider configured, `ml` also extracts draft gear entries from uploaded PDF receipts or invoices into a review queue, and the `llm` profile (or an external compatible endpoint) enables an experimental tool-using AI assistant that can read, analyze, and update your activities, gear, rules, and routes (with route previews and configurable write confirmations).

### Multi-User, API & Portability

- **Access, Scheduling & Customization:** Invite-only, approval-based, or open registration, real-time SSE notifications, admin panel with audit log and per-user storage quotas, scheduled background tasks with maintenance windows, five UI languages, metric/imperial units, light/dark themes with customizable accent colors, and configurable library folder schemas.
- **API Keys, Storage & GDPR Transfers:** Scoped personal API keys (`ska_...`) with upload idempotency keys, local filesystem or S3-compatible object storage (including bundled Garage), and full single-ZIP or multi-part GDPR account export and import.

---

## Quick Start

### Prerequisites

Skadia runs as a set of containers. You need a container runtime with Compose, Git, and a Bash shell. Pick your platform:

<details>
<summary><strong>Linux (recommended)</strong></summary>

- Docker with the Compose plugin, or Podman with Podman Compose (rootless Podman is the primary tested runtime).
- Git, OpenSSL, and standard POSIX shell tools.

Open a terminal in the folder where Skadia should live and continue with [Install and Start](#install-and-start).

</details>

<details>
<summary><strong>Windows 11: WSL2 (preferred on Windows)</strong></summary>

1. Install WSL2 with a Linux distribution: run `wsl --install` in a PowerShell window opened as administrator, restart Windows, and create the Linux user when the distribution starts for the first time.
2. Install **Docker Desktop** from <https://www.docker.com/products/docker-desktop/> and keep the default **WSL2** backend enabled.
3. In Docker Desktop, open **Settings > Resources > WSL integration** and enable your Linux distribution. Without this, `docker` is missing inside the WSL2 shell.
4. Open a WSL2 Linux shell (for example via the Start menu entry of your Linux distribution) and check that `docker compose version` works.
5. Clone Skadia inside the Linux home directory (for example `~/skadia`), not under `/mnt/c/...`. The Linux filesystem gives better I/O performance, POSIX file modes, and PostgreSQL durability.
6. Continue with [Install and Start](#install-and-start) in that WSL2 shell.

</details>

<details>
<summary><strong>Windows 11: Git Bash</strong></summary>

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

- **Setup wizard:** `./scripts/setup.sh` creates `.env` (do not copy `.env.example` directly), detects Docker or Podman, generates secrets, and asks for the deployment mode, the `core`/`full` profile, optional ML and local LLM services, storage, email, registration, and an optional admin account. If you stop the wizard before it finishes, the configuration stays as it was, and the next run starts from the beginning.
- **Local language model:** The `llm` profile includes no model. After the first start, download one with `./scripts/compose.sh exec ollama ollama pull <model>` and select it in the Admin UI.
- **Local S3 via Garage:** If you choose *Local S3 via Garage* as storage, the wizard offers to initialize Garage at the end. If you skip that, run `./scripts/init-garage.sh --start` before `./scripts/compose.sh up`, otherwise the API cannot start.
- **Admin account:** When the wizard creates the admin account, sign in with the **email address** you entered, not the username. Without an admin account from the wizard, the first account registered in the browser becomes the administrator. If the admin settings in `.env` are invalid, the API does not start and logs the reason.
- **First build:** Prebuilt container images are not yet published, so the first `--build` compiles the web app and API locally (plus geospatial tools and the optional ML service). Expect several minutes and multiple GB of downloaded base images and packages.
- **Access from other machines:** By default Skadia only listens on `127.0.0.1`. For LAN or internet access, choose the server mode in `./scripts/setup.sh`: a public domain with HTTPS via Let's Encrypt, plain HTTP on port 80 for a trusted local network, or your own reverse proxy in front of Skadia. Making Skadia reachable from the internet is not recommended at this stage, see [SECURITY.md](SECURITY.md).
- **Ports and memory:** If port `8080` is taken, the wizard offers a free port and updates the URLs. It also picks PostgreSQL memory defaults from the detected RAM; see [Resource Usage](#resource-usage).
- **First geodata region (optional):** Open **Settings -> Admin -> Geodata** to add a region for local maps, routing, elevation, and OSM enrichment. Start with a small region first, as larger areas are resource-intensive and can take hours to import. Activities imported before adding a region can be enriched afterwards via **Workshop -> Reprocess**.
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
| Public segment publishing & recompute | Yes | Yes |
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

### Using a graphics card for photo search

The optional `ml` service can index photos and videos faster on an AMD or Intel graphics card with Vulkan on Linux. Search terms always run on the CPU, as do repeat deliveries of a photo-indexing request. A later catch-up request can use the card again. There is no need to reindex existing photos. Windows, WSL2, macOS, Docker Desktop and NVIDIA cards use the CPU.

Run `./scripts/setup.sh` with the Full profile and the ML service enabled. Choose whether to use a graphics card and select one if several are available. Setup suggests yes on a new installation and keeps your previous choice on upgrades. Apply the change with `./scripts/compose.sh up -d --build ml`.

- For manual setup, set `SKADIA_ML_GPU_DEVICE` in `.env` to a render device such as `/dev/dri/renderD128`. The number can change after a hardware change. While photos are being indexed, **Settings → Admin → System status** shows the name of the card.
- If access requires membership in the device group, setup puts its numeric ID in `SKADIA_ML_GPU_GROUP`. This Compose setup cannot pass that group to a rootless Podman or rootless Docker container. Setup skips that card and leaves host permissions alone.
- If a selected device disappears, the container can fail to start. Run `./scripts/setup.sh --quiet` to clear the missing device, or clear both settings in `.env`. Then run `./scripts/compose.sh up -d ml`. Use interactive setup to choose a replacement.

Each time it loads the image model on the card, the service checks where the work runs and compares two test images with known results. If the check fails, the CPU takes over. System status shows the reason. The service retries the card between photos after 15 minutes, then after one, two and four hours, keeping the four-hour interval until a photo succeeds. Wrong test results disable the card until the service restarts. If a process on the card cannot be stopped, the CPU is used until it ends. If two image processes remain stuck at the same time, photo indexing pauses until the service restarts.

### Photo search model files

The optional `ml` service downloads about 3.2 GB once. Pending photos trigger the image download, followed by the text files. A search can start the text download independently. An interrupted text download also continues when the service starts. Until the text files are ready, photo search can still match titles. Check both models under **Settings → Admin → System status**. Each response describes the ML container that answered.

For offline setup, copy the following files from [the pinned model revision](https://huggingface.co/upshift/siglip2-so400m-patch14-384-onnx/tree/5979929b48f6ca99dbba82377087ea0033a40099) or another installation. Under the ML data directory (default `data/ml`), use `hf_cache/siglip2/5979929b48f6ca99dbba82377087ea0033a40099/` with these subdirectories.

| Directory | Files |
| --- | --- |
| `image/` | `vision_model.onnx`, `vision_model.onnx_data` |
| `text/` | `text_model_fp16.onnx`, `text_model_fp16.onnx_data`, `tokenizer.json` |

Keep the names unchanged. The service checks each file against the [SHA-256 digests](services/ml/models/model_files.py) before use. The user of the container must be able to read them. The cache directory must support file locking and atomic renames. Containers can share it or use one each. Run one server process per container.

Allow about 7 GB of RAM for the service, including when the CPU takes over. In a test with both models loaded, the service used up to 5.9 GB of RAM on the CPU and 4.1 GB with a graphics card. While indexing a 4K video, those peaks rose to 6.6 GB and 4.8 GB respectively. The card used another 1.9 GB of graphics memory. Other files can need more. After five minutes without photos, the service unloads the image model and frees its memory.

Once all ML containers have switched and you no longer need to roll back, you can remove `hf_cache/hub/models--google--siglip2-so400m-patch14-384` under the ML data directory. Existing photo vectors remain usable.

### Dictation model files

Dictation uses the same `ml` service and downloads the chosen model once: Nano with 0.5 GB or Large with 2.4 GB. Administrators choose the model or switch dictation off under **Settings → AI & ML**. The state is shown there and under **Settings → Admin → System status**. Browsers release the microphone only over HTTPS or on `localhost`.

For offline setup, place these files below `hf_cache/speech/` in the ML data directory and keep the names unchanged.

| Directory | File | Needed for |
| --- | --- | --- |
| `e964315c3683c5c767418452ccce0819f455ac11/` | [`cohere-transcribe-2.0-nano-Q8_0.gguf`](https://huggingface.co/handy-computer/cohere-transcribe-2.0-nano-gguf/tree/e964315c3683c5c767418452ccce0819f455ac11) | Nano |
| `c5ee570b152bafdede71a08da15a10526d889209/` | [`cohere-transcribe-2.0-Q8_0.gguf`](https://huggingface.co/handy-computer/cohere-transcribe-2.0-gguf/tree/c5ee570b152bafdede71a08da15a10526d889209) | Large |
| `97bbd75179f535e4708bccdf61e9278b8b60dfc7/` | [`silero-vad-v6.2-F32.gguf`](https://huggingface.co/handy-computer/silero-vad-v6.2-gguf/tree/97bbd75179f535e4708bccdf61e9278b8b60dfc7) | both, finds the pauses |
| `check/` | [`jfk.wav`](https://raw.githubusercontent.com/handy-computer/transcribe.cpp/fcdf11ce393741db1bf7a84c9d3b6d74c6684866/samples/jfk.wav) | checking a graphics card |

---

## Local Geodata (Maps, Routing & Elevation)

**Recommended path (Admin UI):** Open **Settings -> Admin -> Geodata** as an administrator and add a catalogue region or draw a custom rectangle. Per region you choose which data the server provides: BRouter routing segments (works in both `core` and `full`), managed offline basemap tiles, OpenStreetMap map data, Copernicus DEM elevation data, and the routing and landscape data derived from them (`full` profile). A preview shows download size, disk space, and duration before anything starts. All required geospatial tools run inside the API container, so no host geo packages are needed.

OpenStreetMap regions are always imported by the API itself (**Settings -> Admin -> Geodata**, administrators only); there is no host-side import script.

**Optional CLI helpers:** For headless server workflows:

```bash
# BRouter routing segments (required for routing in both core and full; regions: alps, dach, europe).
# Runs in the API container, so run ./scripts/setup.sh first.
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
- **Opt-in only (disabled until configured):** Online map place search (queries `https://photon.komoot.io/api` or a custom `SKADIA_GEOSEARCH_ONLINE_URL` only when enabled per user, with optional reference coordinates rounded to one decimal place; set to `off` to disable instance-wide), external reverse-geocoding fallback on import (Nominatim/Photon), Open-Meteo elevation fallback, Komoot connector, a connected Garmin account (`personal.connectapi.garmin.com`), Strava/Google social login, external LLM endpoints, HuggingFace model downloads (`ml`), and on-demand geodata downloads (GeoFabrik, BRouter, AWS Open Data).

---

## Scope & Non-Goals

- **No automatic cloud sync with Strava:** Strava imports use exported archives; Strava OAuth is used for social login only. Online pull connectors exist for Komoot and for activities of your own Garmin Connect account.
- **Web application only:** There is no native iOS or Android app.
- **No social network:** Skadia supports multi-user instances and shared segment leaderboards, not a public social feed or follower graph.
- **CLI geodata presets are Europe-focused:** Built-in shell presets cover European regions (`alps`, `dach`, `europe`); other regions can be imported via the Admin UI or custom GeoFabrik/BRouter/DEM extracts.

---

## Tech Stack

| Layer | Technologies |
| --- | --- |
| **Backend API** | Go 1.27, Chi, pgx, NATS JetStream |
| **Web Frontend** | React 19, TypeScript, Vite, Tailwind CSS, MapLibre GL, ECharts, i18next |
| **Database** | PostgreSQL 18, TimescaleDB, PostGIS |
| **Maps & Routing** | BRouter, local routing graph engine, Martin vector tile server |
| **Optional Services** | Garage (S3), Python ML worker (ONNX Runtime), Ollama, Traefik |

---

## Configuration, Backups & Development

Use [`.env.example`](.env.example) as the reference for available environment variables (secrets also support `_FILE` variants). Common keys: `SKADIA_DATA_ROOT`, `SKADIA_APP_PORT`, `SKADIA_DEPLOYMENT_PROFILE`, `COMPOSE_PROFILES`, `STORAGE_BACKEND`, `REGISTRATION_MODE`, `HOTFOLDER_MODE`, and `POSTGRES_*`.

### Backups, Updates & Migrations

Back up your data before upgrades:

- **PostgreSQL:** Do not copy `${SKADIA_DATA_ROOT}/postgres` while PostgreSQL is running. Stop the stack first (`./scripts/compose.sh stop`) before a filesystem backup, or take a logical dump while running (`./scripts/compose.sh exec -T postgres pg_dump -U skadia -Fc skadia > backup.dump`). Write it to a new file in protected storage. The archive contains private application data and account password hashes, but not PostgreSQL roles.
- **Files & config:** Back up `${SKADIA_DATA_ROOT}/library`, `${SKADIA_DATA_ROOT}/exports` and `${SKADIA_DATA_ROOT}/imports` (unless backed by S3), and `.env` / secret files.
- **Migrations:** Schema up-migrations run automatically when the API container starts. Down-migration SQL files are manual recovery documentation only.
- **Hot folders:** When enabling watched directories, keep files you do not want imported out of them because the initial scan processes existing files and removes successfully imported inputs. Multi-instance deployments require shared storage for watched directories.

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
- [SECURITY.md](SECURITY.md): Security status and private vulnerability reporting
- [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md): Upstream licenses, runtime images, and data-source attributions

For questions use GitHub Discussions, for bugs and feature requests open a GitHub Issue, and for security vulnerabilities follow [SECURITY.md](SECURITY.md).

## License

Skadia is licensed under the GNU Affero General Public License v3.0. See [LICENSE](LICENSE).

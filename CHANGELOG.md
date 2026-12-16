# Changelog

All notable user-facing, administrator-facing, security, operational and API-relevant changes are documented here.

---

## Unreleased

### Added

- Automation rules can be copied as inactive drafts. Filter a preview or a manual run by sport and UTC dates. The preview shows how many of the selected activities were checked, up to the latest 500.
- Title and description templates support localized distances, weather, equipment and summit names. The editor previews sample values. Add a fixed prefix or suffix to a title, or fill an empty description without replacing existing notes.
- Rule edits detect newer versions and preserve unsaved changes for review. Chat confirmations show the affected rule and highlight actions that need explicit approval.

- Administrators can evaluate one or more saved model roles in sequence, follow each check and cancel the remaining work. Each role supports an optional reasoning effort. Evaluation settings limit the number of provider requests and their rate.
- Automation rules can compare previous and current results on your latest 500 activities before you apply them. The editor highlights conditions that need attention and supports multiple sensors, daylight phases and segment efforts.
- Equipment usage rules can send notifications and webhooks after you confirm the saved rule. Editing the definition or restoring it from a backup requires a new confirmation.

- Place search now offers online results on request. Each user can opt in and choose when to send a search. On upgrade, operators who want local search only should set `SKADIA_GEOSEARCH_ONLINE_URL=off` before recreating the API service. An empty value selects the built-in public endpoint.

- Administrators manage map data, elevation data and routing data per area in the new admin settings tab `Daten` (Data). `Region hinzufügen` offers the region catalogue with several regions at once; per area the administrator chooses which functions the server provides (map data, elevation data, route planning with BRouter, route planning with suggestions, surroundings data for the landscape layers) and, as an expert option, which map categories are imported. Before anything starts, a preview shows the steps, the download size, the space on every drive, the database growth and the expected duration, with a note when the figures are only a rough estimate. The server applies the change in the background, shows the state of every area and function, continues after a restart, and offers `Aktualisieren`, `Neu laden`, `Neu importieren`, `Abgeleitete Daten neu bauen`, `Erneut versuchen`, `Abbrechen` and `Entfernen` per area. Space problems and other warnings that need a decision are shown before the start and can be overridden once with `Trotzdem starten`.
- Existing installations are taken over automatically: the regions, map files, elevation cells, routing segments and tiles that are already on the server become areas on the first start of an instance that runs scheduled jobs and has all geodata volumes mounted. Until then the tab shows a notice and areas cannot be changed.
- Every signed-in user sees under `Einstellungen` > `Karte & Geodaten` which areas the server provides and for which functions (analysis, route planning).
- Areas keep themselves up to date: the schedule `geodata.refresh` (weekly, Monday 03:00, edited under `Aufgaben`) updates areas with automatic updates switched on, and the area apply run is a second schedule `geodata.reconcile` that works through waiting areas inside the maintenance window. The `Daten` tab shows the next update and a hint when updates are switched off.
- Open maps and other server instances pick up new map and routing data without a restart: the server counts a geodata version, every instance reloads its readers when it changes, and open maps request tiles with the new version.
- `api geodata-adopt --dry-run` prints what the takeover of an existing installation would write, without changing anything.
- Administrators get a new tab `Aufgaben` in the admin settings that lists everything Skadia does on a schedule in the background, such as the automatic map data update and the cleanup of expired files and tokens. It shows the next and last run of each schedule with its result and a history of all runs, lets administrators run a schedule at once, change its timing (once, at an interval, daily, weekly or monthly, in a chosen time zone, with a preview of the next runs), switch it off, and add further schedules for the map data update. Settings for a daily maintenance window, a minimum free disk reserve and a time limit for map work, and a list of the running server instances belong to the tab.
- Administrators can cancel running background jobs (map data import and update, tile and coverage builds and other jobs that support it) from the job indicator or the history; the job stops within seconds, is not repeated and sends no notification.
- Several server instances can share one database: scheduled jobs run once per due time on one instance, a restarted or crashed instance no longer disturbs the jobs of the others, and the environment variables `SKADIA_TASK_WORKER` and `SKADIA_TASK_VOLUMES` choose which instances run scheduled jobs and which data volumes they have. `SKADIA_TASK_VOLUMES` only decides which scheduled jobs an instance takes; every instance that answers requests still needs the file library, as before, because editing an activity and the value checks and value changes, which run on any instance, read the original files.
- A job that a restart interrupts continues or starts again after the restart without being reported as a failure.
- The automatic update skips areas that were updated recently, gives every area its own time limit that grows with the estimated duration of its work, and starts only inside the maintenance window. A map file that is too old for an incremental update waits for a decision (`Neu laden`) unless the schedule is set to download it again.
- Administrators can draw a rectangle on a map and add it as an area (`Ausschnitt zeichnen`), so summits, places and surfaces are available for a mountain range or a city without importing a whole country. The dialog shows which map files the rectangle is cut from, their download size and notes (open sea, approximate borders, an area that already contains the rectangle) before anything starts. `Karte im Vollbild anzeigen` enlarges the map for drawing.
- The area dialog offers every country in the world, with its subdivisions below it and large collections in a separate group; region names follow the interface language. The country of activities and summits inside a drawn rectangle is determined from country boundaries, also where the rectangle was cut from regional files. The largest rectangle (`geodata.max_bbox_sq_deg`, default 25 square degrees, up to 400) can be changed in the server standard of the `Daten` tab.
- Derived data keeps track of what it was built from: routing tiles, surroundings data and routing segments remember the map data, elevation data and software version they were built from. An area whose derived data is older than its map data shows `Abgeleitete Daten veraltet` with the number of outdated cells, and the new row action `Nur veraltete Zellen neu bauen` rebuilds only those. In the section `Server-Standard`, `Abgeleitete Daten neu bauen` sets when that happens: `Nur von Hand` (default), `Monatlich` (the new schedule `Abgeleitete Daten monatlich neu bauen`, the 1st at 02:00, edited under `Aufgaben`) or `Mit jedem Update der Kartendaten`. Nothing is rebuilt because of the upgrade.
- Routing segments can be built on the server from the map data of the areas instead of being downloaded (`Routing-Segmente` > `Auf diesem Server bauen` in the section `Server-Standard`). The option appears when an instance that does the map work can build segments and every area with `Routenplanung (BRouter)` also has map data. Built segments replace downloaded ones and contain only the map data of your areas. One large segment needs about 4 GiB of memory.
- The landmark data that speeds up route suggestions is computed once for all routing tiles at the end of an area run, with its state, failures and next attempt shown below the area table (`Routing-Landmarken:`). Cells that overlapping areas share are built once.
- The new section `Daten ohne Gebiet` lists elevation cells, routing segments, routing tiles and surroundings cells that no area needs, grouped by place, and intermediate files with their purpose. Administrators can create an area from a group, or request the deletion of cells and of whole kinds of intermediate files; the next run carries it out, and the request can be withdrawn before that.
- `Vorschläge aus Aktivitäten` in the `Daten` tab names countries in which activities start outside every area with map data, with `Land hinzufügen` and `Ausschnitt um meine Aktivitäten`. The activities of other users count only from three people, and where they are stays hidden.
- `Änderung planen …` in the area menu plans a change of an area for a later day, for example at the end of a trip: add or remove functions, switch automatic updates, or remove the area. The change is made at 0:00 of that day and can be discarded before.
- When a route cannot be calculated because the server holds no routing data at a waypoint, the route planner says so, marks the affected waypoints, names the router, and shows administrators a link that opens the add dialog on the missing area, instead of silently drawing an offroad segment.
- Every signed-in user can schedule the reprocessing of their own activities: once at a chosen time, regularly (daily, weekly or monthly), only by rules or by hand, or after map updates (`Nach Kartenupdates betroffene Aktivitäten neu auswerten`, at most once a day, only the map-based evaluations of activities in the changed areas). The page `Geplante Aufgaben` in the workshop lists the schedules with their runs and offers `Jetzt ausführen`, `Bearbeiten` and `Löschen`. `Neu verarbeiten` shows a start that has not begun as `wartet auf Start` and can be withdrawn; the status is kept per user and survives a restart.
- Automation rules get the action `Start task` (`Aufgabe starten`): after a new import or finished enrichment, a rule starts one of your schedules, for example a regular reprocessing. It does not start for `Regeln anwenden`, for a bulk reprocessing or when you confirm a lift detection. A rule starts a schedule at most once an hour; the minimum gap of the reprocessing and a run that is already waiting apply as well. If the schedule is missing, switched off or cannot be started, the rule card shows a warning.
- Administrators see the schedules of all users in the new view `Nutzer-Aufgaben` of the `Aufgaben` tab and can disable them or cancel a running job; only the owner can enable, change or delete them.
- Users can cancel their own running jobs that support it from the job indicator and from `Geplante Aufgaben`; value checks are cancelled in their own dialog as before.
- Users can request an area under `Einstellungen` > `Karte & Geodaten` (`Gebiet anfragen`): a region from the catalogue or a drawn rectangle, with the functions they need and an optional note. A region that is already an area can be requested for functions it still lacks. Users see their requests with the decision and how the approved area stands, and can withdraw open ones. Administrators switch requests on in the `Daten` tab and approve, link or decline them there; approving creates the area or extends the existing one. Requesters are notified of the decision and once when the area is ready or could not be set up. The rectangle and the note are visible only to the requester and the administrators.
- Administrators can provide an offline map per area. In the area dialog, the function `Offline-Karte` takes a `Detailstufe` (zoom 10 to 15, default 13) with the size of every level, and the preset `Nur Offline-Karte` adds only the offline map. A change scheduled with `Änderung planen` can set the `Detailstufe` as well. The change preview shows the cells, the download and the space they need. The server builds the map from the daily planet build of a public build host, cell by cell, and publishes it as soon as the overview of the cells is complete. Users see the function in `Einstellungen` > `Karte & Geodaten` for every area whose offline map is ready.
- The new section `Offline-Karte` in the `Daten` tab shows the state of the offline map: store, newest build, cells present and wanted, the progress of a move to a newer build, and cells that failed with the reason and `Erneut versuchen`. `Auf neuesten Stand bringen` moves the whole map to the newest weekly build after a confirmation with the download size. Once the oldest cell of an area with the offline map and automatic updates is older than `geodata.offline_refresh_days` (default 30 days), all cells of such areas move to the preferred weekly build; a move or a refresh after an app update downloads at most `geodata.offline_move_budget_gb` (default 20 GB, `0` = no limit) per run, while the cells of an area change and the overview are always built and do not count. A move started with `Auf neuesten Stand bringen` is not limited. Both settings belong to the section. A manually placed `basemap.pmtiles` is listed there as well. If several server processes keep the offline map on local storage, the section warns that the other processes cannot serve it and recommends a shared object store. The base map and the database overlays (summits, routes) can show different data dates.

### Changed

- At startup, Skadia loads only your chosen language and the English fallback. If the download fails, you can keep using the current language and retry without reloading the page.
- Automation rules run once in priority order. A later rule can use tags, equipment and other changes made by an earlier rule. Day and hour conditions use the activity’s local time when available. A stop inside an area requires a continuous stay, and missing tracks no longer count as visits outside the area.
- The default Frost rule uses the recorded temperature when weather data is unavailable. The default Night rule includes nautical and astronomical twilight. Customized defaults stay unchanged. Upgrading does not reapply rules to existing activities. Preview the changes before applying them to older recordings.

- An equipment condition such as “is not Bike A” also matches activities without primary equipment. Add “is set” to limit it to other assigned equipment. An explicit tag removal can remove manually assigned tags.
- Manual rule runs, recalculations and repeated imports update activity data without sending notifications, dispatching webhooks or starting scheduled tasks. New imports evaluate enrichment rules after processing the activity.

- The automatic map data update is now the schedule `geodata.refresh` in the `Aufgaben` tab. The weekly or monthly timing of the former update is carried over (disabled stays disabled on installations that had regions; an installation without regions starts with the weekly default switched on); its hour is read as UTC until you change the time zone. Further schedules for the update can be added there.
- The admin settings tab `Karten & Tiles` is split into two tabs: `Daten` (Data) holds the areas, the statistics, the services (routing and the tile server status in the section `Dienste`), the section `Offline-Karte` and the expert actions; `Karten-Layer` (Map layers) holds the map layer sources and the system layer visibility.
- `Neu verarbeiten` in the workshop is available to every user again and works on your own activities only. A reprocessing now runs as a scheduled job: at most two run at the same time on a server, a further one waits for a free place, and a run that a restart interrupts starts again by itself. It fails for good when more than 10 % of the activities fail or after 12 hours; otherwise a failed run is retried once after an hour.
- Starting a map data job (expert actions such as repeating the enrichment) while another map job runs is refused with a clear message instead of queueing a second one. Areas queue up instead and are applied one after another.
- Cancelling map work now stops it at its next heartbeat and answers that the cancellation is requested; the job is then reported as cancelled. Steps an area has finished stay done.
- Failure notifications for system jobs go to each administrator at most once per job type and day; cancelled jobs and jobs stopped by a restart send none.
- The offline basemap is served by the API itself, no longer by the tile server. Its archives live in a store of their own: the directory `OFFLINE_MAP_DIR` (default `/data/offline-map`, mounted from `OFFLINE_MAP_HOST_PATH`, default `data/offline-map`, in the `api` service only) or the bucket `S3_BUCKET_OFFLINE_MAP` (default `skadia-offline-map`). `OFFLINE_MAP_STORE` chooses between them: `auto` (default) uses the bucket for the bundled object store and the directory otherwise, `local` and `s3` force one. `OFFLINE_MAP_UPSTREAM_URL` overrides the host of the daily archive builds. The tile server's `tiles` mount stays read-only.
- Because the API serves the basemap now, also a manually placed `basemap.pmtiles`, the basemap needs the database the first time it is loaded after the API starts: while the database cannot be reached at that point, the map stays empty until it can. Once loaded, the basemap keeps working when the database is briefly unavailable.
- Once an offline map is published for an area, it takes precedence over a manually placed `data/tiles/basemap.pmtiles`; the file stays untouched and is served again when the last area with the offline map is removed. Adding the first offline map while such a file is served asks for a one-time confirmation in the area dialog.
- Automation rule cards now show the rule's warning, including older warnings about a gear a rule could not set, which were stored before but not shown.
- When many activities are imported at once, a rule with the action `Start task` starts the schedule with the first matching activity; the activities imported after it do not start it again until the minimum gap has passed.
- Regions that had been renamed or moved upstream (for example North Macedonia, Southeast Asia and several US regions) can be downloaded and updated again. An area whose map file no longer exists upstream stops updating with a clear message instead of failing every day; its data stays.
- The maintenance window applies to map work only; users' reprocessing runs outside it.
- The bundled Compose setup moves NATS to the 2.15 line (image `nats:2.15-alpine` instead of `nats:2-alpine`, which kept whatever 2.x build was pulled first).
- The reverse proxy of the `proxy` profile is updated from Traefik 3.8.0 to 3.8.2.
- Chat answers show images only from Skadia itself. An image from another server appears as a link with its description and address and is only loaded when you open it.
- Map layers need an https address: saving a layer with a new or changed plain http tile or style address fails with a message in the layer dialog (API error code `https_required`), because the browser does not load such layers. Layers that are already stored keep their address and can still be edited: an address sent back unchanged, http or https, is not checked again, so this works also when its server can no longer be found. Both layer lists mark them as needing an https address, and the layer panel on the map marks such layers among the user's own overlays (see Upgrade notes).
- Imported map layers are checked like a layer created in the app: a layer with a plain http address or an address of a private or internal host is skipped and listed in the import warnings. A layer whose host name cannot be looked up during the import is imported and listed in the warnings as not checked. The import looks each host up once and, when DNS does not answer, does not wait for every further layer.
- The address checks for map layers, in the layer dialogs and in imports, read the host the way the browser does: an IP address written in another form, a host with a trailing dot and names below `localhost` are checked like the address or name they stand for, and hosts that the browser would reject are refused.
- The `Content-Security-Policy` header of the web interface allows images and connections to every https server (`img-src` and `connect-src` contain `https:`), because the browser loads map layers directly from the servers that administrators and users enter. It allows `blob:` for images and media, which photo thumbnails and videos use for downloaded files, and blocks plugin content (`object-src 'none'`). Scripts, fonts and frames still load only from Skadia itself, and workers only from Skadia itself or from `blob:` addresses that the page creates.
- The standalone frontend image (`frontend/Dockerfile`) sends the same security headers as the API, including the `Content-Security-Policy` above, also with error pages. `Strict-Transport-Security` is left to the proxy that serves the site over https.

### Removed

- The expert actions that recalculated the landmarks and built routing segments on the server are gone: the landmark data is computed by the area run, and building segments is the setting `Routing-Segmente` in the section `Server-Standard`. `Anreichern wiederholen` and `Lift-Segmente importieren` stay.
- The environment variable `RECONCILE_INITIAL_DELAY_SECONDS` is no longer read. The first run of the analysis comparison follows within two minutes after the server starts; the interval is still set with `RECONCILE_TICK_INTERVAL_HOURS`.
- The database-side cleanup jobs for repeated-request keys (`pg_cron`) are removed; the server cleans these keys itself on every installation.

### Security

- Changing or resetting a password, confirming a new email address and deleting an account sign out all devices in the same step, including the current one. If ending the sessions fails, the change is not saved and an error is shown. A password change or reset also cancels a pending email change.
- Each database now has its own restricted logins for map tiles and read-only queries. Update external tile servers to use the new login and grant database access explicitly to any additional services that relied on public connection privileges.
- Map tiles and read-only queries require passwords separate from the database owner password. Run `scripts/setup.sh` before upgrading. Rotate the owner password in the database and update authorized clients if a service previously received it.
- Model selection and saved credentials now follow the current role configuration. Concurrent edits are checked before saving changes or evaluation results.
- A pending request stops when the signed-in account changes during session renewal.
- Hot folder imports stop for deactivated and deleted accounts. In admin-only mode, administrators control the existing per-account setting. Switching modes preserves saved choices. Before upgrading, review enabled accounts and move any files you want to keep out of their hot folders. The startup scan also runs in admin-only mode and removes successfully imported files.
- Names in map popups and chart tooltips, for example of segments, places, stops and activities and the field names of a recording, are shown as plain text. Before, markup in such a name was interpreted as formatting.
- Stored documents, photos and other files are shown in the browser only when they are PDFs, images or videos. Files of any other type are offered as downloads instead of being opened. Equipment documents restored from an account export are checked like new uploads.
- Colors of tags, privacy zones, custom maps and their markers are accepted only as hex values with three or six digits, whether they come from the web interface, the API, the chat assistant or an account data import. An account data import uses the default color for a value that is not a hex color and reports it.
- Maps and editors use stored colors of tags, privacy zones, custom maps and their markers only as hex values and set them as single color properties. A stored color that is not a hex value is shown in the default color, and editing the item saves the default color.

### Fixed

- Manual activity entry, the activity editor and workout details now show instructions in French, Italian and Spanish where English text was missing a translation. Lift descriptions and equipment labels use more precise terms in all five languages.
- Gear category pages now show maintenance alerts only for equipment in that category instead of alerts from unrelated categories.
- Pace comparisons now use the same distance as the main curve, including 500 m for rowing and 100 m for swimming.
- Pinned climbs stay highlighted at the correct position when you switch between time and distance or the elevation chart redraws. Switching recordings clears the previous climb.
- Pace and gear charts now display reliably when a steady pace or gear ratio puts a tick at the edge of the scale.
- Exported routes, segments and routing profiles download under a valid file name even when their name contains quotes, slashes, line breaks or accented letters. Quotes, slashes, backslashes and line breaks become underscores; accented letters are kept.
- Downloaded files keep names that contain apostrophes, semicolons, quotes or non-ASCII characters.
- Chat checks every matching maintenance interval before limiting the details it shows. Two overdue intervals on the same component now count separately.
- Chat shows which checks failed and which results were shortened, even after you reopen a conversation. If a check fails and no usable result is available, the assistant tells you it could not verify the answer.
- New weather readings distinguish missing measurements from zero values. A missing weather code no longer produces a clear sky condition.
- The link to the source document on the document review page opens the document again.
- Chat and model evaluations reuse confirmed parameter adjustments across server instances. Rate limits pause further requests to the same backend. Interrupted checks preserve the previous result. A single Markdown code block around JSON is accepted when the contents pass the same validation as bare JSON.
- The region picker shows translated subdivision names and finds regions by their local or alternate names.
- Region checkboxes stay visible in narrow dialogs.
- The region preview distinguishes local map files from downloads, shows temporary space and savings separately, and explains when offline tiles include an overview download.
- Reloading pages in several tabs no longer signs you out when session renewal is temporarily rate limited. A temporary service outage allows another attempt, and an incorrect device clock no longer causes repeated session renewals. Administrator settings changes are recorded even if the request ends early.
- Drag the inside of a drawn rectangle to move the selected map area.
- Activity details keep both training effects together and show complete equipment names. The navigation menu adapts to the available width, and collection member search shows a translated prompt.
- New FIT imports keep distinct sport profiles separate and distinguish recording devices when an exporter reuses a serial number. Recomputing a previously combined activity preserves its totals.
- FIT imports use the model name from the recording device when the export leaves the file’s model name empty.
- Restoring a backup keeps ambiguous recording devices with custom names or linked rules separate for review.
- Reprocess the recording device from the original activity file to correct earlier assignments without changing sensors.
- If a new import stops before processing finishes, importing the same file again resumes the unfinished work. Import history reports failures. The hot folder keeps the source file when processing fails. Reprocessing an individual multisport leg reads its session from the shared original.
- Multisport recordings contribute the tracks of their individual legs to a fusion. Undoing the fusion keeps those legs together.
- Targeted GPS corrections preserve high-frequency samples outside the edited intervals when the recorded points can be matched unambiguously.
- Analytics status works when messaging is unavailable. Activity clustering now uses the configured or detected maximum heart rate, with an age-based estimate when available, and system status no longer expects a retired processing queue.
- Map enrichment skips disabled coverage writes and updates route memberships only when they change. Track matching batches nearby-way queries.

- Jobs left over from a stopped server no longer stay marked as running forever and no longer block new map jobs; they are ended automatically once their server instance is gone.
- Restarting one server instance no longer ends the database sessions or jobs of other instances or command-line runs.
- A region whose map work was cut short by a crash shows "unterbrochen" (interrupted) right after the cleanup, instead of waiting as if it would continue by itself.
- A route request without loaded route profiles now answers 503 (service unavailable) instead of failing as an unknown profile.
- With the `proxy` profile, the address in `ACME_EMAIL` now reaches the certificate authority account. It was ignored before, because Traefik read `traefik/traefik.yml` instead of the command-line option.
- The preview of PDF documents attached to gear works again. The viewer loaded parts of itself from an external server, which the security policy of the page blocked, so the preview only showed an error; the viewer now ships with Skadia and loads nothing from elsewhere.
- The PDF preview shows text in fonts that a document does not embed, such as symbols, check marks and Asian scripts (their characters come from the fonts installed on the device), documents encrypted with AES-256, and images in the JPEG 2000 and JBIG2 formats that scanners often use.
- `Drucken` in the PDF preview prints the document again; before, it printed nothing. The preview renders the pages for printing itself and does not need a built-in PDF viewer. While the pages are prepared, a status shows the progress and `Abbrechen` stops it. Documents with more than 50 pages ask first, suggest downloading the file and printing it with a program on the device, and print at a lower resolution. If the browser does not open the print dialog, a notice offers `Jetzt drucken`.
- Videos in the photo gallery and in the photos of an activity play again; the security policy of the page blocked them.
- Map layers that administrators or users add from any https server load; before, only the bundled map servers were allowed and other layers stayed empty. New or changed layer addresses on plain http servers cannot be saved any more (see Changed).
- The web interface loads the PDF viewer only when a PDF preview opens; before, every page loaded it with its first download.
- Hot folders keep working beyond about 128 accounts. Before, once that many accounts (a common system limit) had their hot folder switched on, the hot folders of further accounts did not start and showed as inactive. A hot folder that cannot start is logged as an error that names the account.

### Upgrade notes

- Upgrade all API instances before starting model evaluations. The database upgrade adds role revisions and shared backend state. Existing roles use the provider’s default reasoning effort unless configured otherwise.
- **Every installation: the `api` container does not start until the offline map directory exists.** Before the first `compose up` after this upgrade, do one of these: start with `./scripts/compose.sh up -d`, which creates the missing directory; run `scripts/setup.sh` again; or create `data/offline-map` (or the path set in `OFFLINE_MAP_HOST_PATH`) yourself, writable for the user the API runs as. Podman refuses to start a container whose mount directory is missing; Docker creates it owned by `root`, where the API may not be able to write. With SELinux and several API containers on one host, set `SKADIA_VOLUME_OPTS_RW_PRIVATE` to `:z` for this mount.
- The usual update (`git pull`, then `./scripts/compose.sh up -d --build --remove-orphans`) downloads the NATS 2.15 image and, with the `proxy` profile, the new Traefik image, and recreates those containers. The message data in `data/nats` (under `SKADIA_DATA_ROOT`) is kept; no conversion step is needed. Going back to an older release works too: NATS logs a one-time warning for each stream while it rebuilds its index, and the data stays complete. A later NATS 2.15 patch release is downloaded with `./scripts/compose.sh pull nats`, followed by `./scripts/compose.sh up -d`.
- Traefik 3.8.2 logs two new warnings about TLS key exchange settings that also allow key exchanges without post-quantum protection, one for incoming connections (TLS options `default`) and one for connections to the services (servers transport `default@internal`). They are informational and appear with the bundled configuration; how connections are set up does not change.
- With the `proxy` profile: `traefik/traefik.yml` is removed, and its settings are now command-line options of the `proxy` service in `docker-compose.yml`. If you edited the file, `git pull` does not apply: an uncommitted edit stops it before anything changes, a committed edit ends in a modify/delete conflict. Copy your version to another name first, then discard the edit (`git restore traefik/traefik.yml`) or resolve the conflict (`git rm traefik/traefik.yml`), and pull. To keep using your file, mount the copy at `/etc/traefik/traefik.yml` with a `volumes` entry of the `proxy` service in `docker-compose.override.yml` (`docker-compose.override.example.yml` has no entry for the proxy) and enable the override once with `SKADIA_ALLOW_COMPOSE_OVERRIDE=true ./scripts/setup.sh`. Traefik then uses only that file, and `ACME_EMAIL` has no effect. To change single options instead, set `command:` in the override: it replaces the whole option list, so copy all options of the `proxy` service.
- With Let's Encrypt, check `ACME_EMAIL` in `.env`: it is now sent to the certificate authority with the next certificate request or renewal. If you uncommented the placeholder `ACME_EMAIL=admin@example.com` from `.env.example`, it was ignored before and is likely rejected now, so certificates could no longer be obtained or renewed. Use a real address or remove the line. A later change of the address does not update an account that already has one.
- Remove `RECONCILE_INITIAL_DELAY_SECONDS` from your configuration; a leftover value is ignored.
- The route for the post-import DEM maintenance moved from `POST /api/v1/dem/import` to `POST /api/v1/admin/dem/import` and requires an administrator. Update scripts that call it.
- Map layers stored with a plain http tile or style address stay empty on the map, because the browser only loads layers from https servers. The layer lists mark them; change their address to https in the layer dialog to show them again.
- The upgrade ends all jobs that were still marked as running before the new version started once; start them again if you still need them. Value checks, value changes (also in bulk) and the recomputations that follow them keep running.
- With several server instances, stop all instances of the previous version before the first instance of the new version starts. An instance of the previous version that starts later ends the jobs the new instances are running. The jobs it starts itself are ended as interrupted only after it has stopped and none of its database connections remain; where its connections cannot be told apart from those of other programs on the same address (for example the same host or a connection pooler), they stay running until an administrator cancels them with `POST /api/v1/admin/task-runs/{id}/cancel`.
- With several server instances, an instance that cannot reach the database for longer than 90 seconds counts as stopped, and the other instances end the jobs it was running as interrupted. Scheduled jobs and jobs that can be cancelled stop on that instance by themselves; other background jobs, such as imports, can keep running there. Restart an instance that was cut off from the database before you start such a job again.
- Check the time of the automatic map data update under `Aufgaben` after the upgrade and set your time zone under `Einstellungen`.
- The first start after the upgrade takes over the existing map data into areas. The takeover needs one instance that runs scheduled jobs (`SKADIA_TASK_WORKER=all`) and mounts every geodata volume: `osm`, `dem`, `routing`, `coverage` and `brouter` (`SKADIA_TASK_VOLUMES` empty or listing all five). An instance that does not qualify logs a warning; until some instance takes over, areas cannot be added or changed (the API answers `409` with `adoption_pending`) and the area schedules stay disabled. `api geodata-adopt --dry-run` shows the result beforehand.
- The geodata work starts external programs (`osm2pgsql`, `osmium`). They stop when the work is cancelled or the server shuts down in an orderly way. If the API process itself is killed, the programs only stop together with it when the container runtime or service manager kills the whole process group of the service (a container does; a service manager must be set to stop the whole control group).
- Importing a mid-sized region needs far more temporary database space than the data keeps: the measured peak was about 2.8 times the size the imported tables end up with (about 12 times the size of the map file). Keep that much free space on the database drive, and expect a reimport to leave unused table space behind until the database vacuums it.
- `scripts/import-osm.sh` is removed. Add regions under `Einstellungen` > `Admin` > `Daten`.
- Installations on the bundled object store (Garage): run `scripts/init-garage.sh` once after the upgrade. It creates the new bucket `skadia-offline-map` and grants the access key on it; setup runs it only on the first setup.
- Installations on an external S3 backend keep the offline map in the local directory. To use the bucket instead, create it, then set `OFFLINE_MAP_STORE=s3` and `S3_BUCKET_OFFLINE_MAP`; servers on several nodes without a shared directory need this setting.
- Installations that place the basemap with `scripts/download-pmtiles.sh` can keep doing so. After the first area with the offline map is built, the managed map takes precedence over that file; the area dialog asks once when you add the first one.
- If you set `SKADIA_TASK_VOLUMES` explicitly, add `offline_map` on the instances that should build the offline map. Such an instance checks at start that it can write the offline map directory and its store; while it cannot, it leaves the volume out of its list and checks again every minute.
- The landmark computation for the routing tiles needs about 0.24 GiB of memory per million nodes of the routing graph. Give the API container at least 16 GiB (`mem_limit`) and keep `GOMEMLIMIT` near 8 GiB, as the bundled Compose file does; a very large graph needs more. Building segments on the server needs another 4 GiB for the Java process of one large segment; the new variable `BROUTER_JAVA_OPTS` (default `-Xmx4096m -Xms512m -Xmn256m`) sets its heap, and `RECOMPUTE_WORKERS` (default 4) sets how many activities one reprocessing run handles in parallel.
- Routing tiles, surroundings data and segments built before this version count as current until the map data they depend on changes; the upgrade rebuilds nothing. An installation taken over from older data shows no landmark state until the first computation.
- The reprocessing of activities now needs a running instance that executes scheduled jobs (`SKADIA_TASK_WORKER`), like the other scheduled work; an installation with several instances needs one with the `routing` data volume only when it has routing tiles.

### Breaking (API)

Removed routes (all under `/api/v1/admin`; use the area routes under `/geodata`):

- `POST /osm-import/start` and `GET /osm-regions`: use `POST /geodata/areas` and `GET /geodata/catalog`.
- `POST /osm-import/cancel/{jobID}`: use `POST /task-runs/{id}/cancel`.
- `DELETE /osm-regions/{regionID}`: use `DELETE /geodata/areas/{id}?confirm=true`.
- `POST /osm-regions/{regionID}/update` and `POST /osm-regions/update-all`: use `POST /geodata/areas/{id}/refresh`, or run the schedule `geodata.refresh` from `Aufgaben`.
- `GET /osm-schedule` and `POST /osm-schedule`: use the schedules of `geodata.refresh` under `/task-schedules`.
- `POST /dem/download`, `POST /routing/rebuild-tiles`, `POST /routing/download-brouter-segments` and `POST /build-coverage`: enable the matching function on an area (`POST /geodata/areas`, `PATCH /geodata/areas/{id}`) or use `POST /geodata/areas/{id}/rebuild`.
- `POST /routing/rebuild-landmarks`: the landmark data is computed by the area run. `POST /routing/build-brouter-segments`: set `brouter_mode` to `build` with `PUT /geodata/defaults`.

Changed:

- `GET /osm-regions/status` no longer returns `update_interval`; the timing belongs to the schedules of `geodata.refresh`.
- `GET /dem/status` reports the areas that have the elevation function.
- `GET /api/v1/capabilities` gains `geodata_version`; tile requests of the web app carry it as the query parameter `v`.
- `POST /api/v1/activities/recompute-all` and `GET /api/v1/activities/recompute-status` are user routes now (the `/api/v1/admin/activities/...` paths stay as aliases for one release). A start answers `202` with `{"status": "requested", "schedule_id"}` (no `job_id`, no `total`); `already_running` carries `schedule_id` and `job_id`. The status is per user and per schedule and also reports `waiting` (with a reason), `failed`, `skipped` and `idle`. The body accepts `bbox`.
- `POST /api/v1/routing/route` and `POST /api/v1/routing/route-internal` answer a route that cannot be calculated for lack of routing data with `{"status": "no_data", "waypoints": [...]}` (the indices of the points without data); `brouter_unavailable` after a timeout can turn into `no_data` the same way.
- `PUT /geodata/defaults` takes `derived_rebuild` and `brouter_mode` and is partial (a field left out keeps its value); `GET /geodata/defaults` reports what is offered. `GET /geodata/storage` lists data without an area, intermediate files and the landmark state; areas report `cells_outdated` per function and `planned_changes`; `POST /geodata/areas/{id}/rebuild_outdated` is new.
- New admin routes `POST /geodata/offline/update` (with `dry_run`) and `POST /geodata/offline/retry` (scope `admin:ops`) move the offline map to the newest build and retry failed cells. Areas carry `offline_detail` and the function `offline_map`; `GET /api/v1/geodata/areas` lists `offline_map` for users once the map of the area is ready.
- New: `POST /geodata/areas/{id}/planned-changes`, `DELETE /geodata/planned-changes/{id}`, `GET /geodata/suggestions`, `POST` and `DELETE /geodata/cleanup`, `POST` and `DELETE /geodata/cleanup-intermediate`.
- New user routes for scheduled jobs (session only): `GET /tasks`, `GET`/`POST /task-schedules`, `PATCH`/`DELETE /task-schedules/{id}`, `POST /task-schedules/{id}/run-now`, `POST /task-schedules/preview`, `GET /task-runs`, `POST /task-runs/{id}/cancel`. Schedules can have the kinds `manual` (no time of its own) and `event` (after map updates). `GET /api/v1/admin/task-runs` lists system runs by default; `scope=user` lists the runs of all users. The rule action `run_task` takes `params.schedule_id`.
- New: `GET /api/v1/geodata/areas` (every signed-in user, session only) and the admin routes `GET /geodata/catalog`, `GET`/`POST /geodata/areas`, `PATCH`/`DELETE /geodata/areas/{id}`, `POST /geodata/areas/{id}/{refresh|redownload|rebuild|reimport|retry}`, `POST /geodata/plan`, `GET /geodata/storage`, `GET`/`PUT /geodata/defaults`. While an installation is not yet taken over, the routes that change areas answer `409` with `adoption_pending`.

---

## 2026-12-10

### Added

- Distance, elevation gain and moving time of an activity are checked against its recording. A value that the recording clearly contradicts, such as a distance counter that stood still while the position moved, is corrected automatically and shown with the reason, and you can confirm or undo it; undoing restores the imported value and keeps the hint open, so you can still apply the suggestion or ignore it. Smaller or uncertain differences show a hint with a suggested value that you can apply or ignore. The dialog "Correct values…" in the activity menu lets you choose the source of each value: the imported value, the GPS recording, the recorded altitude, a value calculated from the recording, the matching recording of another device, or the elevation model, with the quality of each source. It also opens from a short line under the metrics that says what the check found, and from markers on the distance, elevation and moving time tiles. Your choice is kept when the activity is processed again, and "Choose automatically" hands it back to the check. Confirmed corrections are labelled as such. Values in charts and laps that follow a chosen source are labelled as calculated.
- Activities imported before the value check existed show a preliminary assessment ("not checked yet") with the suggested value, which you can apply in one step.
- An imported elevation gain higher than the recording shows is only pointed out when another device's recording of the same activity confirms it, and that recording's value is offered as the replacement. A moving time is only pointed out when the device counts less than the recording, and the elevation of swims is not checked.
- Elevation gain and moving time that fall short of the recording are corrected automatically only when a second source confirms the recording: the distance counter stood still in the same activity or, for the elevation gain, another device's recording of the same activity agrees with it. Otherwise they show a hint with the recorded value as the suggestion. A distance that lies between the GPS distance with and without lift rides is not pointed out while it is unknown whether the device counted the lifts.
- The activity list can show the activities with an open value check ("Value check open") and confirm automatic corrections, apply suggestions or ignore hints for the selection or for all open entries at once. Applying suggestions, and any action on all open entries, asks first and names how many activities it covers. An activity whose hidden part, such as a multisport discipline, another device's recording or a merged source, has an open check names that part with a link.
- Device rules decide per recording device how its values are handled: "Strict" corrects clearly wrong and noticeable values with a good replacement, elevation gain and moving time only with the same second source, "Trust" keeps the imported value. After you choose a source the page offers to create the rule, and the device page applies a rule to the existing activities after a preview of what would change.
- The Workshop checks the values of many activities in one run ("Check device values"), with a preview of how many values would change and how many hints would appear, and the run can be cancelled. Its "Device values" card shows how many activities have open hints and leads to them. The setting "Correct impossible values automatically" switches automatic corrections off, and "Undo automatic corrections" reverts them all.
- An activity whose altitude comes from the elevation model can be split with "Split and apply elevation model again", so the second part keeps the model altitude.
- The ZIP of original files lists the activities it had to leave out, with the reason, in `missing.txt` and warns about them in the list. The export menu names the original file and the corrected export.
- Administrators can set `LEASE_JOB_CONCURRENCY` (2 to 64, default 2) for how many resumable background jobs, such as value checks and recomputations, one API process runs at once.
- API: value checks with a preliminary assessment, decisions, undoing an automatic correction (`/api/v1/activities/{id}/value-decisions/{metric}/revert`), open parts, value jobs and device rules (`/api/v1/activities/{id}/value-check`, `/api/v1/activities/{id}/value-decisions/{metric}`, `/api/v1/activities/value-check`, `/api/v1/activities/value-decisions/bulk`, `/api/v1/value-jobs/{id}`, `/api/v1/hardware/{id}/value-rules`), the activity list filter `value_review=open`, and `values=effective|stored` on the streams. Requests that start background work answer `429` with `Retry-After` when sent too often.

### Changed

- Laps, splits, climbs, intervals, best efforts, segment efforts, running form, training load and exported GPX, TCX and FIT files use the distance, speed and elevation of the chosen sources, so they agree with the totals of the activity. The track editor and the comparison of recordings keep showing the stored values.
- The earlier buttons for correcting or resetting distance and elevation are replaced by the source selection. Corrections you made before are converted into your choices and kept, and the old correction routes keep working.
- Trimming and splitting measure the distance of the remaining part between its first and last point that carry a distance, so a recording that starts or ends without a position fix keeps the distance covered inside the window.
- Value checks and recomputations run as resumable jobs that another API process takes over after a restart, and a job that keeps failing on one activity skips that activity. A value check run checks several activities at once.
- The import follow-up for files that need manual work is now called "Unresolved imports".

### Fixed

- The second part of a split activity keeps the recording device, the flags and the sensors of the original.
- GPX and TCX files that contain NaN or infinite numbers no longer produce activities with invalid totals.
- Changing the sport, the indoor or virtual flag, a tag that sets them, a recording group, a lift review, a device or a device rule now re-checks the affected values instead of leaving the old ones until the next unrelated change. So does a change of the imported elevation or the altitude source of another device's recording of the same activity.
- The activity page no longer shows outdated values after applying or discarding edits in the track editor.

## 2026-12-09

### Added

- The chat assistant tells you when an answer ended because it reached the maximum number of work steps, so an incomplete answer is not mistaken for a complete one. The limit follows the chat profile (5 to 12 work steps) and can be changed in a custom chat profile (#256).
- Follow-up questions in the chat can refer to what the assistant found in its earlier answers, for example "rename the first one" after a list of activities. How many earlier answers it remembers follows the chat profile, and a change you declined is not proposed again right away (#259).
- The chat profile settings show the budget (from the context window) and the model class (from the model name) with where each came from, and let you choose the model class yourself. A custom profile can set how the assistant is offered its tools and the maximum number of work steps (#255).
- The tool details under a chat answer show how the tools were offered for it: each tool with its origin, the mode and the reason for it, and tools that were displaced to make room (#254).
- Selecting a provider preset in the AI settings fills in a context window that suits that provider, and the chat profile settings show a hint when a custom context limit is far below the model's window (#252).

### Security

- The activity list filter for activities without a location only shows your own activities. Before, it could also list and count other users' activities without a location, as well as parts of your multisport, grouped or merged activities that the list normally hides (#277).

### Changed

- The chat assistant no longer picks its tools from word lists in your message. Depending on the context window, it sees all tools, a list of tool names, or only topic areas, and loads the tools it needs while it answers. Tools you have enabled for changes can be reached in every message, in every interface language, and in follow-up questions (#254).
- With a small context window, the chat assistant first chooses the tools an answer needs and then uses them. In a follow-up question it keeps the tools of the previous answer at hand, including the change tools you enabled for that topic, for example to rename an activity from a list it just showed. Once it has looked up an activity, a piece of gear or a segment by name, it has the tools to look at it in detail, and a status change for a chain or tire is told apart from retiring the whole bike (#254).
- The chat limits for tools, history, and answer length follow the configured context window instead of the model name; the model class still sets how much guidance the assistant gives the model (#255).
- The chat assistant can use more than four tool calls per answer: the number of work steps follows the chat profile, and tool calls beyond the per-step limit are reported back to the model instead of being dropped without notice (#256).
- Errors, progress texts, and follow-up questions of the chat assistant, and the summaries on write confirmation cards, appear in your interface language (German, English, French, Italian, Spanish), also after you switch the language and for messages already in the history. Sport names such as mountain biking are understood in all five languages, and the assistant still answers in the language of your message (#251).
- Chat requests are laid out so that providers which cache repeated request parts can reuse them. Connections that need explicit cache markers get them for the repeated part, and the stored token usage lists cached tokens separately (#257).

### Fixed

- The chat wait notice no longer calls the model local when a cloud provider is configured. A rate-limited or overloaded model provider, a rejected API key, and a rejected request now each get their own message instead of one generic error (#251).
- A chat answer no longer runs a tool call that the model returns in its last step, in which no tools are offered.
- Long activities recorded by two devices at the same time now appear in the fusion queue; before, many such recordings longer than about 30 km were missed. Only recordings that cover each other are grouped automatically; a recording of just part of the route appears only as a suggestion in the fusion queue, where you decide.
- When recordings are grouped automatically, the recording that covers the whole activity, or nearly all of it, now counts in statistics, personal records, training load and gear, instead of a recording with more data fields that stopped early or covers only part of the activity. Among recordings of about the same length, the one with more data fields counts. The distance does not decide, because some recordings count a pause in another place as a straight line. A main recording you choose yourself on the group page is kept when more recordings join the group. A fusion into a group always makes its result the main recording, so the fusion no longer asks about it. Existing groups keep their main recording.

## 2026-12-07

### Added

- A rule preview tells you when it only checked your newest 500 activities, so a large account no longer gets a match count that silently leaves out older activities (#244).
- The map of a multisport activity shows the summits and passes of all its disciplines, with the same markers, names and details on click as the map of a single activity. A button on the map hides them, and hovering a discipline in the list fades the summits of the other disciplines (#234).
- The AI settings offer provider presets and a provider type for a native Messages API, in addition to chat-completions endpoints (#237).
- `Load models` in the AI settings lists the models of every provider type, including providers that need an API key; before, it only listed the models of Ollama (#237).
- A model server in your local network, or on another port of the host, can be used for the AI roles once it is listed in the new setting `LLM_ALLOWED_ENDPOINTS`, a comma-separated list of `host:port` or `network:port` entries such as `192.168.1.50:11434`. The bundled Ollama and ports 11434, 8000 and 8080 on `host.containers.internal` need no entry. **Upgrade note:** nothing to do for existing connections. When you add an entry, give the port explicitly; the API does not start while an entry cannot be read (#237).

### Security

- The chat assistant's database query tool only returns your own data. Before, a signed-in user could make it return other users' data, including recorded activity streams (positions, heart rate) and private segments, because some queries were not limited to the allowed tables and the user context could be changed inside a query. Queries now run under a dedicated database role that can only read the allowed tables, each limited to your own rows, and functions that run nested queries or change session settings are blocked (#237).
- The chat assistant's read and preview tools run in read-only database transactions that are additionally limited to your own data by the database itself (#237).
- LLM endpoint addresses set by administrators are checked against more internal and IPv6 transition address ranges; other local endpoints must be allowed explicitly with `LLM_ALLOWED_ENDPOINTS` (#237).

### Fixed

- Automation rules only act on your own data: a rule can no longer add another user's tag or gear to your activities, and tag assignments across accounts left over from earlier versions are removed during the update (#244).
- A rule that sets a gear keeps a gear you picked yourself, and a rule that sets a title keeps a title you edited yourself; gear totals are updated when a rule changes the gear (#244).
- Number conditions with an empty value, such as "distance greater than" with no number, no longer match every activity; the rule editor asks for a number, and stored rules with such a value match nothing until you fix them. Location conditions without coordinates no longer match every activity either (#244).
- Removing the last "Else if" branch of a rule now removes it when you save (#244).
- When a system rule no longer applies to an activity, Skadia removes only the tag the rule added itself; a tag you added by hand stays (#244).
- Saving a zone for a tag works again (#244).
- Importing a data export from before this update keeps activities whose indoor, hide-map or round-trip flag was empty (#244).
- The place search on the map and in an activity's location picker usually lists a street only once even when it is mapped in several pieces, so its pieces no longer push other results out of the list; streets of the same name in different towns stay separate results. Very long streets or streets with many pieces can still appear more than once, and a search around a location lists the nearest streets of a name. Cities and towns whose name starts with the search or contains it as a whole word now come right after the exact matches, before smaller places and streets that only start with the search, so "Ischl" finds Bad Ischl, "Gallen" finds Sankt Gallen, and "Sankt" lists towns such as Sankt Gallen first (#247).
- The bundled database no longer restarts all its connections when a process left behind by a command run inside its container is stopped. Before, the database treated the stopped process as its own crash, cut every connection and ran a recovery. **Upgrade note:** the first `./scripts/compose.sh up -d` after the update recreates and restarts the database container (#243).
- The place search on the map and in an activity's location picker also finds two-letter place names such as "Au", and short searches such as "Bad" or "Graz" answer much faster; before, they could take several seconds, some up to 20 seconds. Places and streets named exactly like the search come first, places before streets and larger places before smaller ones of the same name. Next come names that start with the search and places that contain it as a whole word, so "Tölz" still finds Bad Tölz. From four characters on, similar place names allow for typos; similar street names are added from six characters on when the list has room left. **Upgrade note:** on installations with imported map data, the server builds two new search indexes in the background within a few minutes after the update. The map stays usable meanwhile, but place searches can be slow until the indexes are built. They need about 0.5 GB of extra disk space for a large map extract. With the background check switched off (`SKADIA_OSM_INDEX_MAINTENANCE=off`), build them with `api ensure-osm-indexes` (#242).
- The map of a multisport activity shows its map attribution only once (#234).
- Missing indexes on the map data tables are rebuilt automatically: the server checks them in the background after start and once a day and rebuilds missing ones without blocking the map data. Before, indexes lost during an import of map data or a repair of a damaged table stayed missing, so searches such as the street search became very slow (#233).
- Repairing a damaged map data table keeps its column defaults, constraints, indexes, sequences and access rights, so later imports keep assigning way numbers (#233).
- Hiding summits on an activity map or its fullscreen view keeps them hidden after switching the base map (#230).
- The place search on the map and in an activity's location picker lists an exact town or summit match before similar street names and shows at most five results (#227).
- While you type a new place search, the results of the previous search disappear at once, the loading indicator stays until the new results arrive, and Escape cancels a running search (#227).
- Maps now switch to the offline base map when the external base map stays unreachable while a map is open, as long as the Skadia server still answers; before, newly shown map areas stayed empty. They return to the chosen base map once it is reachable again, and a single failed request no longer switches the map. Before, only an external base map that was already unreachable when the page loaded was replaced (#226).
- Deleting activities or an account no longer slows down or fails after a few deletions: a delete removes only the deleted activity's stored track data instead of temporarily unpacking nearly all stored track data, and an account deletion that fails or is skipped now records its job status (#221).
- Reprocessing a manually entered activity or one imported from a CSV export keeps its stored values, such as moving time, end time, heart rate, cadence, calories and training load, instead of clearing everything the activity's source file does not contain; activities from earlier CSV imports get missing totals back from the stored CSV row (#219).
- Importing a data export no longer fails for activities, photos, developer-app entries and service events whose recording device, workout, source activity or service interval is not part of the import; the link is removed, the rest is kept, and the import result lists a warning per affected field (#215).
- Importing a data export into an account that already has the same device or workout reuses the existing device or workout instead of failing, so activities keep their link to it; an empty device name or device type of the existing device is filled from the export (#215).
- Privacy zones now hide only the part of an activity inside the zone: when a zone lies in the middle of a route, or a route passes a zone more than once, every part outside the zone stays on the heatmap. Before, only the longest outside part was kept, and an activity split by a zone could make privacy masking fail for all activities of the account, so the heatmap showed tracks inside privacy zones (#204).
- Out-and-back rides and routes that cross themselves keep both passages and their crossing on the heatmap when a privacy zone masks part of them (#204).
- A self-intersecting privacy zone drawn on the map no longer stops privacy masking; the zone is repaired and still applied (#204).

### Changed

- Webhook actions in automation rules only call public HTTPS addresses. Addresses in the local network or on the server itself, plain HTTP and redirects are refused unless an administrator lists the endpoint in the new `WEBHOOK_ALLOWED_ENDPOINTS` setting (`host:port` or `network:port`, comma-separated), and a rule can no longer bring its own list of allowed addresses; such a list is dropped when you save the rule. Webhooks are sent in the background, at most 3 per rule and 10 active webhook rules per account, and only for new imports and enrichment, not when you apply rules manually. **Upgrade note:** rules whose webhook called a local address stop delivering until the endpoint is listed in `WEBHOOK_ALLOWED_ENDPOINTS`; an invalid value stops the API from starting (#244).
- The actions of system rules can no longer be changed; their conditions, priority, name and on/off state stay editable. Applying an inactive rule or an automatic sync rule is refused (#244).
- Automation rules check their values when you save them: only supported yes/no fields can be set, and numbers, locations and referenced tags or gear must be valid (#244).
- **Upgrade note:** a database migration removes tag assignments across accounts and makes the indoor, hide-map and round-trip flags of activities always yes or no; on large installations the activities table is locked briefly while it runs (#244).
- The bundled database allows 32 instead of 16 TimescaleDB background workers, so its compression and summary refresh jobs keep running when many databases use the extension, such as development test databases next to the app database. Typical installations are not affected. The limits can be set with `POSTGRES_TIMESCALEDB_MAX_BACKGROUND_WORKERS` (32), `POSTGRES_MAX_WORKER_PROCESSES` (64) and `POSTGRES_MAX_PARALLEL_WORKERS` (16, before tuned to the CPU count when the database was created). **Upgrade note:** the first `./scripts/compose.sh up -d` after the update recreates and restarts the database container (#241).
- The bundled database no longer sends the daily TimescaleDB usage report to the extension's vendor. Installations with their own PostgreSQL setup can switch it off with `timescaledb.telemetry_level = off`. **Upgrade note:** the first `./scripts/compose.sh up -d` after the update recreates and restarts the database container (#236).
- Administrators can check and rebuild the map data indexes with `api ensure-osm-indexes`, and switch the automatic background check off with `SKADIA_OSM_INDEX_MAINTENANCE=off`. On a database that lost indexes, the first check after the upgrade rebuilds them, which takes some time and disk activity on large tables (#233).
- The summit collection map groups nearby summits and passes into a circle with their number at lower zoom levels; a click on a group zooms in, and from zoom 11 every summit shows on its own. The selected summit stays visible in orange at every zoom (#232).
- Summits and passes look the same on every map: a dark triangle for summits and a diamond for passes and saddles. On the main map, summits you have visited show from zoom 7 and stand out from the lighter, smaller other summits, which show from zoom 12 (#230).
- Summit names and elevations appear only where the base map does not show them itself, such as on satellite images, so names no longer appear twice; visited summits keep their name below zoom 12 on every base map. A new option in the map layer settings marks base maps that show summit names themselves (#230).
- The countries an activity visits and the country of its start, end and manual location are determined much faster, so imports and the country backfill no longer keep the database busy for up to seconds per activity; the results stay the same. A lookup index for country boundaries fills automatically after the update and after each OSM import (#206).
- **Upgrade note:** A database migration re-applies all active privacy zones to the stored tracks and rebuilds the heatmap of affected activities, so tracks inside privacy zones disappear from the heatmap after the update. It runs once before the API starts and takes about one to two minutes per ten million track points of accounts with an active privacy zone; restart all API instances together (#204).

### Removed

- The bundled LiteLLM service is removed; the `llm` profile now runs only Ollama. Skadia already connected every AI role directly to its provider, so the role settings need no change. The environment variables `LITELLM_CONFIG_PATH`, `LITELLM_INTERNAL_URL`, `LLM_BASE_URL`, `LLM_API_KEY`, `LLM_API_KEY_FILE` and `LLM_MODEL` are ignored (the API logs a warning for each one still set in its environment). **Upgrade note:** if `data/litellm` (under `SKADIA_DATA_ROOT`) exists, it can hold provider API keys in plain text: delete it (with `podman unshare rm -rf` if it belongs to another user ID under rootless Podman), replace those keys at the provider, and run `./scripts/compose.sh up -d --remove-orphans` to remove the old container (#237).

## 2026-12-06

### Added

- Self-hosted offline vector base maps now render end-to-end across all maps in Skadia from a local `data/tiles/basemap.pmtiles` archive, with self-hosted fonts and map icons served directly from the Skadia instance, zero external map requests, automatic light/dark palette matching your app theme, and labels in your selected language (`de`, `en`, `fr`, `it`, `es`).
- When an external base map is unreachable (offline or behind a captive portal) and an offline base map is available, Skadia automatically falls back to the offline base map for the session and displays a one-time notice without overwriting your saved default or changing your dark/light theme.
- All maps in Skadia — including activity detail maps, multisport maps, segment minimaps, track editors, comparison maps, tag/privacy/zone editors, and static activity track thumbnails — now follow your configured default base layer from Settings and preserve overlays across theme, language, and base-layer switches.
- Login, registration, password reset, email verification and the other pages you can open without signing in now have a language selector; the choice applies immediately and is saved to your profile when you are signed in (#168).
- New accounts start in the language picked before signing up or signing in with a social account (#168).
- Multi-file activity uploads show their progress (N of M) and the state of every file (waiting, processing, imported, updated, duplicate, no activity, unsupported, failed) with the reason for failures; files dropped while an upload runs are added to it, and closing the upload panel stops it (#159).
- The summit collection shows summits, passes and saddles together: passes and saddles carry a pass icon and label, and a toggle hides them from the list and both maps (#167).
- Administrators can fill in missing country names and ISO country codes of existing activities from local boundary data with `POST /api/v1/admin/backfill-activity-countries` (`dry_run`, `force`) (#127, #161).
- System emails (account verification, password reset, invitation, email change, account deletion, approval requests, test emails) arrive in your account language (`de`, `en`, `fr`, `it`, `es`), with English as the fallback; invitations are sent in English. Administrators can customise each email per language (#180).

### Changed

- The tile server container now runs `ghcr.io/maplibre/martin:2.0.0-legacycpu` (no AVX2 required) with PMTiles directory caching enabled, tile payload caching disabled for strict per-user isolation, Web UI disabled, and automatic hot-reload of `basemap.pmtiles` without restarting the container; the shared `data/tiles` mount uses `:ro,z` so both API and tile server containers can read it on SELinux hosts.
- `scripts/download-pmtiles.sh` now requires an explicit bounding box and max zoom, resolves the newest available daily build, estimates size via `--dry-run`, checks free disk space before prompting, reads `.env` tile directory overrides, and writes atomically with container-readable permissions (`0644`).
- The API tile proxy (`/api/v1/tiles/*`) is now configurable via `MARTIN_URL`, restricts proxied paths to `catalog`, `<source>`, and `<source>/{z}/{x}/{y}` for sources published by the tile server (returning 404 for all other paths), coalesces catalog refreshes with stale-snapshot fallback, sends `Vary: Authorization, X-API-Key`, and serves catalog/TileJSON with `private, no-cache`.
- A database migration removes the obsolete `local` system base layer (`style_url = '/api/v1/tiles/style.json'`) and updates the unmodified `offline` layer attribution to link Protomaps and OpenStreetMap.
- Removed the legacy `VITE_MARTIN_URL` frontend environment variable and dropped `https://protomaps.github.io` from the Content-Security-Policy header.
- Automatic fusion-candidate checks after imports now coalesce behind a 15-second trailing debounce and complete silently when no new candidates are found; a notification appears in the Notification Center only when genuinely new multi-device fusion candidates are discovered (#117).
- A database migration sets new accounts to start with a non-stale fusion cache, adds a wall-clock invalidation timestamp for cross-replica debouncing, backfills empty accounts still on the legacy initial counter, and normalizes legacy non-canonical `fusion_candidates` pairs so dismissing them works reliably (#117).
- `scripts/setup.sh` generates a `TILES_DB_PASSWORD` secret for the tile server role. Until it is set, the tile server uses the database owner password and the API logs a warning at startup (#165).
- **Upgrade note:** The PostgreSQL container joins the new internal `tiles` network, so the first `./scripts/compose.sh up -d` after this update recreates and restarts it together with the API and the tile server. Run `scripts/setup.sh` again (or set `TILES_DB_PASSWORD` in `.env`) to give the tile server its own password. The `skadia_tiles` role, like `skadia_readonly`, is global to the PostgreSQL cluster; run one Skadia installation per cluster (#165, #187).
- Skadia defaults to English when no saved language and no supported browser language is found, and new accounts default to English. Existing accounts keep their language (#168).
- Saddles count as passes: summit statistics, the "Highest summit" card, badges and the summit count in rules no longer include them (#167).
- The summit activity list (`GET /api/v1/summits/{id}/activities`) accepts `osm_type`; `osm_type=unknown` selects visits without a known OSM type (#166).
- **Upgrade note:** Stop all API replicas of the previous version before the migrations for summit identity and saddles run. The first of them reads the whole points-of-interest table once while it is locked (about 20–30 s on a large import); the API starts after it finishes (#166, #167).
- **Upgrade note:** After the update, run `POST /api/v1/admin/backfill-activity-countries` once (optionally first with `dry_run=true`), and again with `force=true` after a boundary re-import that adds country codes (#127, #161).
- The summit collection country filter matches by ISO country code; regions without a previous mapping work now (#161).
- The readiness backfill and import debug snapshot scripts moved to `scripts/dev/` and run through `scripts/compose.sh`; the readiness backfill uses a pinned one-shot tools service. The deployment smoke check waits on `/readyz` (#178).
- **Upgrade note:** Values of scaled developer data fields imported before this version are re-read once in the background from the original files. The run is paced, logs its progress, leaves activities without a readable original file unchanged (logged with their ID) and retries after storage or database errors at the next start (#176).
- Email templates customised by an administrator before this version are kept as the German version; the other languages use the built-in texts until they are customised (#180).
- **Upgrade note:** Restart all API instances together after this update; instances of the previous version cannot save email templates or register devices once the migrations for localized emails and device serial numbers have run (#180, #199).

### Security

- The tile server is reachable only on an internal network that the API and the database join, and every tile request goes through the authenticated API tile proxy. It connects with its own least-privilege database role (`skadia_tiles`); heatmap tiles are empty when a request carries no valid user id instead of containing the heatmaps of all users (#165).

### Fixed

- Importing a data export that contains files with metadata sidecars no longer fails; the sidecars are restored with their files.
- The storage check at API start no longer reports the metadata sidecars of stored files as orphaned objects.
- Heatmaps on the activity comparison and lift inspector maps work again because all map views now attach authentication headers exclusively to same-origin `/api/v1/tiles/` requests (and never to foreign tile hosts).
- The `offline_map` capability now reports available only when both `basemap.pmtiles` is present and non-empty and the tile server actively publishes the `basemap` source.
- Cold-loading the map page no longer gets stuck on an interim base layer before capabilities arrive, settings no longer overwrite a capability-blocked default, and maps that previously read the wrong `skadia-map-defaults` key now load your stored default reliably.
- Empty accounts and accounts with fewer than two GPS activities no longer spawn empty fusion-queue background jobs or notifications, and uploading multiple files no longer fires one fusion job per file (#117).
- The Active Jobs popover now pins running jobs above recently finished jobs inside a scrollable viewport-bounded panel so long-running jobs are no longer buried below newer completions (#123).
- Fusion candidate detection now requires real temporal overlap whenever both activities have a valid end time or elapsed duration instead of matching consecutive non-overlapping activities recorded from the same start area, while still matching late-started second devices (#124).
- Activities store ISO country codes from local boundary data, the visited-country list fills again for GPS activities, the end country is saved, and near borders a country name is no longer paired with a neighbouring country's code (#127, #161).
- A summit and an unrelated OpenStreetMap object with the same number no longer share their visited state (#166).
- Saddles are no longer counted and drawn as summits (#167).
- Values of scaled developer data fields are shown with the correct magnitude; activities from very early imports get the names of their developer data fields, and runs with power from a developer data field get their training load recalculated (#176).
- Running smoothness, glucose and radar vehicle count and distance appear in the charts also when the device records them as whole numbers (#176).
- Correcting the elevation from the terrain model keeps all other recorded data, and concurrent changes to an activity's track no longer overwrite each other (#184).
- Creating, extending, reverting or dissolving a recording group refreshes gear totals and the heatmap, and a dissolved group stays dissolved (#179).
- The sport conflict dialog and the import queue resolve conflicts with the complete sport (type, subtype and modifiers); a rejected choice shows an actionable message, and resolving a conflict keeps a manual heatmap exclusion (#164).
- Uploads repeat once after a token refresh during a long batch without importing a file twice (#159).
- After a full OSM re-import or an automatic table repair, the points-of-interest layer keeps its read permissions for the tile server and the SQL assistant (#165).
- Sign-in and account error messages from the server are translated instead of showing a generic error (#168).
- FIT activities whose file closes the session early, writes it before the records or has no session end time get their full duration and end time; records written after the timer stopped or with a far-off timestamp no longer stretch the activity (#207).
- Moving time of GPX, FIT and TCX files uses the sport the activity ends up with, also after a platform import, a manual sport change or a reprocess. In GPX tracks, standing still with GPS position noise no longer counts as moving, activities without a specific sport count standstill as stopped, and moving time never exceeds the elapsed time (#207).
- Reprocessing a file without a sport keeps the activity's sport and its e-bike, indoor, virtual and commute flags, and a FIT file with several sessions of the same sport stays one activity with its combined totals (#207).
- Recordings with several samples per second no longer lose a second of moving time (#207).
- Labels for surfaces, road types, reprocessing options, library file-name variables and sport filters switch immediately when you change the language, and the multisport view shows surface types again instead of "Unknown" (#188).
- Recording devices and sensors from different manufacturers that report the same serial number are kept as separate devices instead of being merged into one, so a device no longer takes over the name of another manufacturer's device (#199).
- Creating a custom routing profile variant from a built-in profile through the assistant no longer fails with a sport-scope validation error (#182).

---

## 2026-12-05

### Added

- Server installs can now be reached on a local network or behind your own reverse proxy: the server mode in `scripts/setup.sh` asks whether Skadia uses a public domain with HTTPS via Let's Encrypt, plain HTTP on port 80 for trusted local networks, or an existing reverse proxy (bundled proxy disabled, configurable `SKADIA_APP_BIND` and `TRUSTED_PROXY_CIDRS`) (#139).
- `scripts/setup.sh` offers to initialize local Garage S3 storage at the end of the wizard (`--init-garage` in quiet mode), and the API log explains how to initialize Garage when it refuses to start against an uninitialized local Garage (#137).
- `scripts/setup.sh` asks for the external S3 endpoint, region, buckets, and credentials when external S3 storage is selected instead of leaving them for manual `.env` edits (#139).

### Changed

- `scripts/setup.sh` asks about the optional ML service and local LLM containers directly after the `core`/`full` choice, explains what each provides (including how to download a local model), and enables both by default for interactive `full` installs; storage now defaults to the local filesystem in every mode. With `--reconfigure` or after an interrupted run, the questions default to the current settings (#135, #139).
- The setup wizard now asks for an admin email address, checks username and password rules before writing `.env`, and shows the address to sign in with. The API creates a bootstrap admin only from a real email address (`BOOTSTRAP_ADMIN_EMAIL`, or an email in `BOOTSTRAP_ADMIN_USER`) (#138).
- **Upgrade note:** On an installation without users, the API now refuses to start when `BOOTSTRAP_ADMIN_*` is set but unusable, for example a plain `BOOTSTRAP_ADMIN_USER` without `BOOTSTRAP_ADMIN_EMAIL` or a password shorter than 10 characters, instead of leaving the first browser registration open. Add `BOOTSTRAP_ADMIN_EMAIL` or remove the variables. Installations that already have users are not affected; an admin created by an earlier version from a plain username signs in with `<username>@localhost` (#138).
- The versioned service images in `docker-compose.yml` (object storage, routing, tiles, local LLM, reverse proxy) are pinned by digest, so `compose pull` and fresh installs get exactly the reviewed builds; the images themselves are unchanged. The database and message bus stay on their major-version tags, because a newer database build can lack the extension versions an existing database was created with; pull such a build deliberately after checking them (see the comment in `docker-compose.yml`).
- `docker-compose.override.yml` is loaded through `COMPOSE_FILE` after a one-time opt-in with `SKADIA_ALLOW_COMPOSE_OVERRIDE=true ./scripts/setup.sh` (#136).
- The README Quick Start has separate Linux, Windows WSL2 (including WSL installation and Docker Desktop's WSL integration), and Windows Git Bash instructions with download links, warns against PowerShell before the install commands, documents the Garage initialization step, and moves platform tuning notes into a collapsible section (#135).
- A database migration removes the unused `peaks_mvt` and `amenities_mvt` tile functions, which read tables that no longer exist and were no longer published by the tile server (#163).

### Fixed

- The summit layer on the map, which stayed empty, shows summits and mountain passes again (passes with their own icon), with the ones you have visited highlighted and the "only visited" option working. Restart the tile server once the API has applied the database update, so that it picks up the new source (#163).
- The map tiles admin page shows the status and tile sources of the local vector tile server again instead of always reporting it as unavailable (#163).
- Per-user map tiles (heatmap, summits, forests) are no longer requested before the signed-in user is known, and the tile proxy marks its responses as depending on the `Authorization` header, so a browser or shared cache cannot hand one user's tiles to another (#163).
- The summit layer on the map shows newly visited summits and passes as visited right after an activity has been imported or re-enriched, instead of showing tiles cached in the browser; the new `GET /api/v1/summits/tile-version` endpoint returns a per-user token that changes with the visits (#163).
- The running form card on an activity no longer crashes when the running form data arrives after the page has loaded (#156).
- The ML service keeps answering other requests while it loads a model, embeds photos and videos for photo search, detects anomalies in a metric, or computes activity features, change points and clusters; these steps no longer block it.
- Country and language flags now display as graphics across browsers, including Windows Chromium (#122).
- The local LLM profile starts again: the `ollama` and `litellm` health checks no longer depend on `curl`, which neither image contains (#136).
- Aborting the first `scripts/setup.sh` run no longer makes the next run skip unanswered install questions; the wizard tracks completion and asks again while keeping generated secrets (#139).
- `scripts/setup.sh`, `scripts/compose.sh`, and `scripts/init-garage.sh` share one container-runtime detection order, `scripts/compose.sh` protects container paths from Git Bash path conversion and writes `.env` with private permissions, and `scripts/compose.sh up` refuses to create a partial `.env` before setup has run (#139).
- `scripts/init-garage.sh` works from non-interactive shells (`exec -T`), starts Garage with the `s3` profile, and can be re-run on an initialized node without failing on an already applied layout (#139).
- `scripts/setup.sh` stops with a clear error when no random generator is available instead of writing empty secrets, warns when open registration is chosen without SMTP (offering approval mode), and no longer prints links to documentation that is not part of the repository (#139).
- Updating a `.env` key no longer turns commented example lines for the same key into duplicate entries (#139).
- `scripts/deployment_smoke.sh` sets `SKADIA_STORAGE_MODE`, and the DEM download scripts store tiles in the DEM directory mounted into the API (`DEM_HOST_PATH`, or `SKADIA_DATA_ROOT/dem`) (#139).
- Server installs created before the access-mode question keep their configuration on re-run: a plain-HTTP or external-proxy setup is detected instead of being switched back to Let's Encrypt. The wizard validates `TRUSTED_PROXY_CIDRS`, the external S3 endpoint, and path-style setting, warns when the app port is bound beyond localhost, checks the local LLM port and rootless Podman port limits, and regenerates an unmodified `garage/garage.toml` when its secrets no longer match `.env` (#139).
- `scripts/setup.sh --quiet --init-garage` exits with an error when Garage initialization fails, re-runs no longer push Garage re-initialization by default, and on Windows the Git Bash window also stays open after an error (#135, #137).
- `scripts/compose.sh` recognizes the compose subcommand reliably (including `start`, `restart`, and `watch`), warns when setup has not finished, keeps Git Bash path conversion for host paths, and explains whether the runtime or its compose plugin is missing (#139).

---

## 2026-12-04

### Fixed

- Dashboard maintenance alerts show how far service is overdue instead of an oversized percentage, and short service thresholds no longer display as zero hours (#133).

---

## 2026-12-03

### Added

- Windows 11 / Docker Desktop setup compatibility and Quick Start documentation: `scripts/lib/secure_env.sh` downgrades non-POSIX `0600` mode verification to a single warning under Git Bash (`MINGW*`/`MSYS*`/`CYGWIN*`) while preserving strict Linux/macOS enforcement, `scripts/setup.sh` and `scripts/init-garage.sh` strip `\r` from `openssl rand` secret generation, `scripts/setup.sh` sets `SKADIA_CONTAINER_USER=0:0` for Docker Desktop Windows bind mounts, detects Windows filesystems via `df -PT` (allowing NTFS/ReFS with a WSL2 durability recommendation while rejecting FAT32/exFAT), and `README.md` documents WSL2, Git Bash, Hyper-V, and `.wslconfig` memory reclaim guidance (#113).
- Host-/runtime-RAM-aware PostgreSQL memory defaults in `scripts/setup.sh`: automatically detects available container-runtime (`docker`/`podman info`) or host RAM and writes matching `POSTGRES_SHARED_BUFFERS`, `POSTGRES_MEM_LIMIT`, `POSTGRES_EFFECTIVE_CACHE_SIZE`, and `POSTGRES_MAINTENANCE_WORK_MEM` tiers to `.env` (with conservative caps for the `core` profile) while preserving existing custom values on re-run (#114).
- Interactive host port collision fallback in `scripts/setup.sh` Step 15: keeps `8080` as the default `SKADIA_APP_PORT`, offers a free alternative port when occupied in interactive mode, keeps `APP_URL` and `FRONTEND_URL` synchronized in `compose-local` mode (including on re-runs), and adds locale-independent Windows `netstat -ano` IPv4/IPv6 detection (#114).

### Fixed

- Delayed `martin` startup in `docker-compose.yml` until `api` reports healthy (`/readyz`), preventing fresh installations from starting Martin before initial PostGIS/MVT migrations complete (#113).
- Fixed OSM region staging merges and fresh-database schema parity: excluded sequence-backed/identity columns (`osm_pois.id`, `osm_ways.way_id`) during staging-to-public merges, deduplicated intra-staging `osm_ways` rows before `ON CONFLICT DO UPDATE`, stopped swallowing SQL errors inside the merge transaction (preventing `SQLSTATE 25P02` cascades), wrapped standalone `ClearRegionData`/`ImportRegionFromStaging` in transactions, added migration `000389_osm_tables_staging_parity` to align area geometry types (`geometry(Geometry, 4326)`), missing Lua columns (`osm_forests.landuse`, `osm_waters.water`), and multi-region `osm_id`/`osm_route_way_members` constraints on fresh databases, and hardened multi-region `osm_lifts` queries with deterministic tie-breaking (#125).
- Fixed OSM import and update background job reporting, progress, lifecycle, and PostgreSQL tuning: preserved `background_jobs.error` messages across `jobReporter.Fail()`, partial failures, and routing/BRouter jobs, guarded `CompleteBackgroundJob` against overwriting cancelled jobs, isolated per-region failure metadata in `regionReporter`, fixed monotonic tile-build and DEM download progress tracking, kept `osm_import` active through synchronous post-processing without mutating completed jobs, and replaced the unused pinned PostgreSQL tuning connection with `PGOPTIONS` passed to `osm2pgsql` (respecting `SKADIA_OSM_DISABLE_PGOPTIONS=1` and operator overrides) (#126).
- Fixed default OpenStreetMap tiles rendering blank behind Content-Security-Policy by allowing the bare `https://tile.openstreetmap.org` host in both `img-src` and `connect-src` alongside wildcard subdomains, and added `https://tiles.openfreemap.org` to `img-src` for OpenFreeMap raster/sprite assets (#119).
- Replaced the built-in keyless-broken Carto Dark raster base layer (`dark`) with the keyless OpenFreeMap Dark vector style (`https://tiles.openfreemap.org/styles/dark`) via append-only migration `000390_map_layers_openfreemap_dark` (preserving rows whose `url_template` was customized), kept vector base layers selectable in the Segment Editor map switcher, and aligned map overlay readiness and `Noto Sans Regular` glyph fontstacks for remote vector styles (#120).
- Fixed the persistent "Profile defaults could not be loaded" error toast on `/map` when BadRouter is unavailable (such as `core` deployments or fresh `full` installations before building routing tiles) by gating BadRouter profile-defaults hydration and route-load fetches on `badrouter` capability availability, keeping BRouter route planning and saving operational with lightweight fallback profile state, invalidating stale capability cache on `503 feature_unavailable`, and handling unavailability responses gracefully (#118).
- Fixed default OpenStreetMap base map tiles showing "Access blocked" (`403`) on the map, photo, and activity views when served by the API: the `Referrer-Policy` header changed from `same-origin` to `strict-origin-when-cross-origin`, so tile requests carry the instance origin (never paths or query strings) as required by the public tile servers.

---

## 2026-12-02

### Added

- Scoped personal API keys in Account Settings: users can create up to 25 active API keys (`ska_...`) using quick presets or fine-grained domain scopes (`activities:upload`, `activities:read`, `activities:write`, `health:read`, `health:write`, `gear:read`, `gear:write`, `routes:read`, `routes:write`, `profile:read`, plus admin-only `admin:ops` and `admin:full` with mandatory ≤90-day expiration), copy each secret once at creation, view last-used timestamps and IP addresses, and revoke keys individually.
- Administrator API-key management: paginated per-user API key inspection and confirmation-gated single or bulk revocation in User Management, audit-log entries for API-key creation and revocation, and an instance-wide `auth.api_keys_enabled` (`AUTH_API_KEYS_ENABLED`) toggle in Admin System Settings.
- Added `Idempotency-Key` replay support (24-hour TTL, `Idempotency-Replayed: true`, payload-mismatch `409` detection, in-flight locking with stale-lock reclamation, and automatic TTL cleanup) to `POST /api/v1/activities/upload`, `POST /api/v1/activities/manual`, `POST /api/v1/import/health-data`, `POST /api/v1/health/weight`, and `POST /api/v1/health/blood-pressure`, backed by migration `000388_user_api_keys_and_idempotency`.

### Security

- Enforced default-deny scope authorization (`403 scope_not_allowed`) for personal API keys across protected routes, strict session-JWT-only access on `/api/v1/auth/*` and `/metrics` (`403 session_auth_required`), admin-context isolation on non-admin routes, SHA-256-only key storage, per-IP failure / per-key / per-user aggregate rate limiting, automatic key revocation on admin demotion, account deletion, and admin password resets, and 90-day scrubbing of stored `last_used_ip` addresses.
- Hardened reverse-proxy header handling (`TRUSTED_PROXY_CIDRS`): validated configured CIDRs at startup (rejecting malformed entries, IPv6 zone IDs, and `/0` wildcards), resolved `X-Forwarded-For` right-to-left across trusted hops, and gated `X-Forwarded-Proto` / `X-Forwarded-Host` on verified trusted proxy peers.

### Fixed

- Improved upload file pickers across Import Hub, Route Planner, Gear Documents, and GDPR Data Import with explicit MIME types for mobile browsers, format parity, and clearer feedback for rejected files.
- Fixed PostgreSQL `FOR UPDATE` row locking in last-admin guards (`AdminSetUserAdmin`, `AdminDeleteUser`, `DeleteAccount`) by locking active admin rows in deterministic ascending ID order, preventing SQL aggregate errors and concurrent demotion or deletion deadlocks.
- Fixed Docker Compose v5 startup compatibility and cross-platform checkout hygiene: moved inline comments in `.env.example` (`TRUSTED_PROXY_CIDRS`, `MOBILE_REDIRECT_URI`, `SMTP_TLS`) onto standalone comment lines, switched read-write SELinux bind-mount fallbacks in `docker-compose.yml` to `${VAR-default}` so empty non-SELinux overrides from `setup.sh` are respected, and added `.gitattributes` to enforce LF line endings on scripts and container-mounted config files (#112).
- Fixed first-admin onboarding and ghost `dev` admin cleanup on fresh and existing installations: startup now reconciles the historical passwordless `dev` placeholder user against `DEV_AUTH` (removing untouched placeholders when `DEV_AUTH=false`, deactivating without data loss if prior dev data exists, and ensuring the user when `DEV_AUTH=true`), aligned `BOOTSTRAP_ADMIN_USER` with `CreateBootstrapAdminSeeded`, auto-redirected `/login` to `/register` in bootstrap mode, and showed a dedicated admin-created confirmation without misleading email-verification text (#111).

---

## 2026-12-01

### Added

- Interactive Track Inspector on the map (Tracks mode): clicking a GPS track highlights the full activity across the map, dims other tracks, and opens a draggable preview card showing key metrics, tags, lead photo, a zoom-to-track action, and a direct link to the activity detail page.
- Overlapping tracks at a clicked location open a paginated, newest-first activity list (up to 500 matches per click) with hover preview, click-to-pin selection, keyboard navigation, and inline preview navigation on narrow viewports.
- Added the authenticated `POST /api/v1/activities/track-previews` batch endpoint and projected `activity_id` into `heatmap_lines_mvt` vector tiles (migration `000387`) for per-user full-track lookup and privacy-safe bounding boxes.

### Security

- Replaced the unmaintained `github.com/disintegration/imaging` dependency (`CVE-2023-36308`) in perceptual photo hashing (`services/api/internal/phash`) with standard-library/`golang.org/x/image` decoding and `bep/imagemeta` EXIF orientation (1–8) handling, adding 100 MiB stream-size and 100 MP pixel-dimension guards.
- Upgraded `github.com/klauspost/compress` to `v1.20.2` (`GO-2026-6865`) across both Go modules and tightened ML service dependency bounds (`Pillow>=13.0.0,<14.0.0`, `pillow-heif>=1.9.0,<2.0.0`, `pytest>=9.0.3,<10.0.0`).
- Pinned all Dockerfile `FROM` and `COPY --from` image references to multi-arch OCI digests, hash-pinned `zizmor` in `.github/workflows/repo-hygiene.yml` via `.github/zizmor-requirements.txt`, filtered CodeQL `go/log-injection` / `py/log-injection` queries for structured JSON loggers, and enabled `main` branch protection with required CI status checks.

### Changed

- Upgraded the frontend build and UI toolchain to Node.js 26 LTS (Dockerfiles, CI, and `@types/node`), Vite 8 (Rolldown `codeSplitting`), `@vitejs/plugin-react` v6, TypeScript 7 (`tsgo`, migrating the i18n AST audits to `@babel/parser` with isolated `tsconfig.test.json`), `react-day-picker` v10, `react-pdf` v11, `i18next` v27 / `react-i18next` v18, `lucide-react` v1, `tailwind-merge` v3, `@testing-library/jest-dom` v8, and `jsdom` v31.
- Added a Python ML test job (`Tests / ML`) to `.github/workflows/tests.yml` with deterministic `neurokit2` and `tsfel` numerical regression tests, and lazy-loaded `torch` in `services/ml/api/{forecast,embed}.py`.
- Upgraded the Go and Python ML service dependencies to `bep/imagemeta` v1, `aioboto3` v15, `transformers` v5 (`>=5.24.1`), `granite-tsfm` v0.3.12, `chronos-forecasting>=2.3.2`, `pillow-jxl-plugin>=1.3.8`, `scikit-learn>=1.7.2,<1.8`, `sqlglot>=30.35.0`, `python-json-logger` v4, `fastapi` 0.165, `nats-py` 2.17, `numpy` 2.5.5, `neurokit2` 0.3, `tsfel` 0.3, `pytest>=9.2.0`, and `pytest-asyncio` 1.5, adapting SigLIP2 feature extraction to support `transformers` v5 `BaseModelOutputWithPooling` responses.
- Regenerated third-party dependency inventories under `legal/dependency-inventory/` to match the upgraded Go, frontend, ML, and container base dependencies, and updated CI/Dependabot grouping (`github/codeql-action` v4.39.5, `i18next`/`react-i18next`).

### Fixed

- Fixed date-range selection in the calendar pickers (`DateRangePicker` and `MapFilters`) to parse `YYYY-MM-DD` strings in local time (`parseLocalISO`), preventing off-by-one day shifts in UTC-negative timezones.
- Cleaned up redundant conditionals, unused assignments, unreachable statements, and unannotated `except` blocks across the Go API, frontend, and Python ML service, and enforced `force=True` on ML JSON root logging initialization.

---

## 2026-11-21

### Added

- Expanded the FIT device catalog and `SUPPORTED_DEVICES.md` with 2026 wearables, bike computers, sensors, smart trainers, and additional FIT SDK manufacturer names, and marked virtual-platform client IDs as virtual on import.

### Security

- Hardened the tile proxy to validate forwarded host and scheme headers, rewrite JSON responses structurally, set `X-Content-Type-Options: nosniff`, and cache per-user responses privately instead of publicly.
- Enforced kernel-level filesystem path confinement (`os.Root`) across static asset serving, ShadowFS storage, Strava/ZIP archive imports, coverage readers, BRouter profile handling, and GDPR artifact storage, and restricted temporary import cleanup to Skadia-created temp subdirectories.
- Hardened outbound HTTP clients for URL imports and admin LLM backend checks against redirect-based SSRF, CGNAT/multicast targets, and unvalidated requests.
- Enforced relative same-origin API paths in the frontend API client before attaching bearer tokens or credentials, and eliminated a backtracking regular expression in the hardcoded-text audit helper.
- Prevented raw exception messages from being returned in ML service `/readyz` and `/status` responses.
- Updated backend, frontend, ML, and container base dependencies to address known security advisories.

### Changed

- Upgraded the Go backend toolchain to Go 1.27, migrated JWT verification to `jwx/v4`, and removed vendored Go modules in favor of the standard module cache.
- Upgraded the map stack to MapLibre GL v6 with a dedicated worker bundle and scoped drawing styles to the segment editor.
- Switched container runtime users in the API and ML Dockerfiles to deterministic numeric non-root IDs (`10001:10001`), JSON-form healthchecks, and `--no-install-recommends` for the ML image.
- Hardened CI workflows with pinned Node 24-compatible actions, manual Go CodeQL indexing, Dependabot cooldowns, and the MIT-licensed `gitleaks` CLI.

### Fixed

- Fixed PostgreSQL parameter typing (`$1::text`) when automatically synchronizing the `skadia_readonly` database role password on startup.
- Clamped negative `mph` speed values in OSM `maxspeed` parsing so they cannot underflow `uint8`.
- Added bounded request context propagation for PDF text extraction during gear document uploads.
- Fixed FIT development-device (`manufacturer_id=255`) handling by skipping synthetic exporter serial numbers and `DeviceInfo.product_name` overwrites so distinct models no longer collide on device upsert, and fixed alphanumeric model acronym lookup and duplicate brand prefixes.

---

## 2026-06-01

### Added

- The web UI now supports German, English, French, Italian and Spanish language selection from the user menu and account settings.
- User preferences now include metric and imperial unit systems for distances, elevation, weights, temperatures, precipitation and related activity metrics.
- Translation catalogs now include protected technical, brand and product terms so established names and functional labels stay stable across languages.

### Changed

- Activity, analytics, import, routing, map, gear, health, notification, job and administration surfaces now use localized UI labels and messages where translations are available.
- Activity tables, charts, weather panels, gear metrics, health cards and record views now format supported units through the selected user unit system.

### Fixed

- Import, background-job and generated taxonomy labels now avoid guessing translated functional identifiers where no localized UI label is available.

---

## 2026-05-21

### Added

- Saved routes can now be explicitly published from the Route Planner as separate private, shared or public rankable courses backed by immutable route snapshots.
- Route publication APIs now support route snapshots, course publication, route forks, route relationships, published-course relationships, and published-course search by sport, difficulty, distance, elevation, visibility, and variants.
- Shared object access scopes can now be used by segment-backed course visibility and published-course search.
- Target details can now expose optional activity observations, reports, conditions, comments and ratings without adding overlay joins to normal segment/course search, matching or leaderboard reads.
- Checkpoint courses can now be created, matched, listed, exported and imported as rankable courses where the path between ordered controls is free.
- Public or shared segment/course creation from an activity now requires explicit confirmation when the source track intersects an active privacy zone; the requested geometry is recorded unchanged.
- Target object management now supports places, regions and collections, including collection members for segments/courses, published route courses, places, regions, privacy zones and tag zones.
- Governance scopes, roles and target bindings now provide a delegated-edit foundation for target objects and related map/course objects.

### Changed

- Planned routes and published courses now keep separate histories: editing or forking the source route does not silently rewrite an already published course.
- Route-derived course segments now follow the route-publication workflow instead of the generic segment publish workflow.
- Segment search and map overlays now distinguish line courses from checkpoint courses through `course_kind` while keeping normal segment requests line-course-only by default.
- Segment creation and editing now expose private, shared and public visibility, with shared segments tied to explicit access scopes.

### Fixed

- Revoking a shared access scope, or its last live view grant, now demotes attached shared segment-backed courses to private and refreshes their course visibility projections.
- Public and shared route publication now requires an explicit privacy-review state or owner confirmation instead of rewriting route names, descriptions, waypoints, geometry, or media pointers.
- Route publication privacy review now treats absent optional route components as safe, and the route planner confirmation covers the full route snapshot that will become visible.
- Route forks created from the planner now offer an open action that loads the fork back into the map planner.
- Shared target reports, observations and user content now reject access scopes that the submitting user cannot use.
- Segment/course detail responses now expose delegated report-management permissions only where the current UI can act on them.
- Target object and collection visibility now redacts owner-only external references, private collection members and private member bounds from non-owner responses.
- GDPR export, import and deletion now cover target objects, collections, governance audit state, target overlays and derived target-object projections.

---

## 2026-05-20

### Added

- Activity detail pages now support assigning and removing multiple gear items directly from the overview context card.
- Segment APIs now expose a compact `elevation_kind` classification and filter for flat, hilly, uphill and downhill segments.

### Changed

- Activity detail pages now use a calmer context card for location, recording device, recording time range, weather, tags, gear, platform links and best-effort highlights.
- Activity quick edit now groups sport modifiers, privacy settings and statistics exclusion separately; detailed privacy controls are available behind `Details`.
- Segment geometry changes now use timestamped versions. Existing efforts stay attached to the version and direction that matched the source activity, and sport eligibility is snapshotted per segment version.
- Segment version edits, publish actions and manual recomputes now use durable per-activity recalculation runs with visible progress only for explicit user actions.

### Fixed

- Segment creation now returns immediately while matching continues in the background, and the source activity refreshes its segment list quietly after saving.
- Segment recompute and matching now replace existing efforts idempotently, deduplicate grouped recording sources in leaderboards and activity segment lists, and use the activity's current sport classification during recompute.
- Segment rollbacks now preserve historical version rows without making retired versions active for matching, and repeated version-edit requests are rejected when the operation ID is reused with different input.
- Segment completion counts now include public completed traversals separately from rankable leaderboard rows.
- Activity detail best-effort highlights no longer show `Top 0%` for top-ranked efforts.

---

## 2026-05-19

### Changed

- The chat assistant now handles gear components and chain rotations as gear-specific write actions instead of treating components as separate top-level gear.

### Fixed

- Chat-created gear now rejects component type keys as top-level gear types and normalizes component labels before saving.
- Storage backend migration now uses the offline migration path with durable maintenance mode, stronger source/target validation, file-registry checks and clearer setup warnings before changing storage modes.

---

## 2026-05-18

### Added

- Added an admin System Status page with service readiness, feature availability, storage diagnostics, build provenance and a redacted diagnostic export.
- BRouter route results can now show way types, surfaces, SAC/MTB difficulty ranges, trail-visibility metadata and summit lists when the required route and OSM metadata are available.

### Changed

- Activity detail pages now use a split overview with a left context card, source tabs for grouped recordings, compact action buttons, earlier weather and tag placement, and deduplicated country flags when country detection is available.
- Activity, analytics, map heatmap and assistant filters can now filter activities by detected country codes, including cross-border activities when boundary enrichment is available.
- Build metadata now includes both commit time and build time for API, frontend and ML service diagnostics when available.
- Local Compose rebuilds can use `scripts/compose.sh` to refresh embedded build provenance before delegating to the selected container runtime.
- Route and segment lists now load additional entries automatically while scrolling instead of relying on one fixed-size list response.
- Route suggestions now expose only routing-relevant controls in the normal dialog, keep round-trip behavior implicit, and allow target distances up to 100 km.
- Routing profile editing now keeps non-routing modifiers out of the normal profile form while preserving electric-drive matching.
- Komoot recorded-activity imports are now documented as connector exports rather than original device FIT files, including the limitation that duplicate native imports stay the richer primary activity while Komoot imports become grouped sources or fusion candidates.

### Fixed

- Route suggestions are less likely to fail when many nearby candidates collapse into the same distance bucket.
- Route suggestions now keep surface, way-type and difficulty metadata when a suggestion is loaded into the planner.
- Broad cycling route suggestions now keep compatible cycling profiles available instead of forcing an unrelated fallback profile.
- Saved routes with empty or `outdoor` profile defaults now infer a compatible planner profile from the stored route sport before loading.
- System Status now checks all effective S3 buckets, marks diagnostic responses as non-cacheable, surfaces migration and GDPR artifact probe failures, and labels disabled Core-profile dependencies more accurately.
- The admin System Status page now shows localized status text, API/frontend/ML build provenance, and export error feedback.
- Komoot import progress and completion messages now match the selected import scope, such as route-only or activity-only runs.
- Bulk activity imports now document the delayed fusion-candidate refresh behavior so long imports do not appear to restart the same recompute job for every imported file.
- Activity detail overflow actions now retain fusion reversal, multisport ungrouping, sport-conflict resolution and scoped reprocessing after the overview redesign.
- Activity country lists now stay in sync after single-activity recompute, fusion creation and manual-location edits, and analytics country counts use the same detected country list as filters.
- Temporary Komoot credentials are no longer offered as saved credentials after a non-persistent import flow.

---

## 2026-05-17

### Added

- Chat assistant tools now expose capability metadata and the assistant chooses tool sets from the request intent before execution.

### Changed

- Local Compose installations now serve the built web UI from the API container on `localhost:8080`; development mode continues to use the separate Vite dev server.
- The reverse proxy container is now only enabled for server deployments and old local proxy/frontend containers are removed during `compose up --remove-orphans`.
- Summit collection is now part of Analytics instead of the Workshop area.
- Settings no longer exposes legacy importer shortcuts; imports are reached through the central import area.

### Fixed

- Capability checks now hide or disable analytics, summit, photo and routing surfaces more consistently when their required deployment features are unavailable.
- Bulk activity imports now coalesce fusion-candidate recalculation instead of restarting the same recompute job repeatedly while new activities are still arriving.
- The public-content guard allows documented provenance metadata while continuing to block private paths and sensitive local details.
- Static web asset serving now restores long-term cache headers for hashed assets and rejects symlink escapes from the configured frontend asset directory.
- TimescaleDB compression setup no longer offers an ineffective setup-time choice. Compression is managed by database migrations and the Admin UI.
- The TimescaleDB compression toggle now uses the correct stream time column and keeps the setting unchanged when disabling compression fails.
- Chat now shows compact tool progress and diagnostics, reports unavailable routing or weather tools more clearly, and rejects unplanned tool calls.
- Heatmap gear filters and restore/import paths now read the current gear-assignment table so primary gear assignments survive restores and map filtering stays correct.
- Summit collection filters and map markers now stay isolated from each other.
- Gear document processing now handles scanned PDFs and long page extraction requests more reliably, and reuses extracted Markdown during retries.
- Map sport filters now use the same sport-color palette as the rest of the map UI.

---

## 2026-05-16

### Fixed

- Deployment readiness checks now distinguish process liveness, service readiness, configured capabilities and missing local-data artifacts more consistently.
- Routing, map-layer, reprocessing and lift controls now respect runtime capability availability before showing or starting Full-only actions.
- ML media workers now wait or degrade cleanly when required storage is not ready instead of treating unavailable storage as a successful capability.
- Deployment smoke checks isolate test projects more safely and validate runtime, storage and published API readiness before reporting success.

---

## 2026-05-15

### Added

- Added selectable Core and Full setup profiles. Core runs without local OSM, DEM, coverage, offline-map, BadRouter and ML pipelines; Full enables local data features when their data is available.
- Added explicit Docker or Podman runtime selection during setup, including runtime socket, container user, namespace mode and volume options.
- Added separate storage modes for local files, local S3-compatible storage and external S3-compatible storage.

### Changed

- Made the main deployment profile runtime-neutral and enabled Full local data and local S3 profiles only when selected.
- Replaced separate Core and Full Compose files with one runtime-neutral Compose file controlled by deployment profile, storage mode and optional service profiles.
- Normalized upgrade handling before restart by validating compose configuration, data roots and storage mode.
- Capabilities now report configured and currently available states separately, including unavailable reasons where applicable.
- Documented the supported upgrade path around `setup.sh --quiet`, Compose rebuilds and health checks.

### Fixed

- OSM imports now restore read-only grants after refreshes so OSM-backed queries keep working after data reloads.
- Route-planning chat now uses local place search for geocoding and handles routing tool responses more reliably.
- Core installations no longer show Full-only actions as startable.
- Media and document ML jobs now require the matching deployment profile and readable storage before being marked available.
- Setup now rejects unsafe data-root paths more strictly, isolates smoke-test Compose projects and seeds bundled BRouter profiles into custom data roots.
- Setup now hardens runtime bootstrap, secure temporary file handling, generated environment updates, container socket selection and storage-mode guardrails.
- External S3-compatible storage now requires explicit S3 credentials; bundled local S3 credentials are only used for local Garage installations.
- BRouter routing now requires a successful availability probe, and BRouter proxy and assistant routing tools are disabled when routing is unavailable.

---

## 2026-05-14

### Added

- Added editable system e-mail templates in the admin settings, including subject, HTML, text, preview, test send and reset-to-default actions.
- Added a login-page flow to resend verification e-mails without requiring an active session and without revealing account existence.
- Added an encrypted outgoing e-mail outbox for authentication messages when server encryption is configured.
- Added a central import page that combines upload, review, active queue and import history in one place.
- Added direct access to Garmin, Strava and Komoot bulk imports from the central import area.

### Changed

- SMTP is considered active only when the required sender, host and port settings are complete and credential fields are consistent.
- Social login providers remain disabled when the server-side encryption key is missing.
- JWT validation reloads mutable account status from the database so disabled or deleted accounts are rejected even with otherwise valid tokens.
- BRouter integration updated from `v1.7.5` to `v1.7.8`.
- Import history, active queue and manual-review items are now separated into clearer tabs.

### Fixed

- Open registration no longer creates accounts that cannot be verified when outbound e-mail is not configured.
- E-mail outbox records no longer retain clear-text confirmation links after completion, expiry or final failure.
- Long-lived e-mail jobs retry until their message expiry time instead of failing only because a fixed retry count was reached.
- Setup can repair legacy runtime directory ownership and recreate required writable directories for rootless container operation.
- ML readiness is now distinguished from process liveness.
- LLM approvals now depend on the configured context window and require a new check or approval when that window changes.
- Legacy import links now redirect to the matching view in the central import page.
- Direct photo and gear-document uploads now appear consistently in queue and history.
- S3-compatible and local media paths now behave consistently across route photos, activity photos, the import queue, document processing and ML photo embeddings.
- Optional document processing no longer marks a completed upload as failed when only the post-processing step fails.
- Review counters refresh after assignment or rejection decisions.

---

## 2026-05-13

### Added

- Added a Go-backed chat assistant that can query activity, health, training, gear, photo, segment, geodata and route-planning tools while streaming responses.
- Added mandatory preview and confirmation for assistant write actions that modify activities, gear, health data, tags or automation rules.
- Added assistant tools for bulk tagging, gear service preparation, default gear rules, tag merges, rule backfills, activity recompute jobs and route-preview saving.
- Added assistant tools for trends, personal records, highest visited geo-features and due gear maintenance.
- Added document-text search for the assistant when document-text sharing is enabled.
- Added route-planning assistant tools for local place resolution, coverage checks, profile lookup, direct route previews and route-side point searches.
- Added goal-based route suggestions in chat when local routing and coverage data are available.
- Added role-based LLM configuration for chat, document extraction, Markdown conversion and vision tasks.
- Added durable GDPR transfer artifacts so exports remain downloadable after container restarts.
- Added multipart GDPR exports with manifest, metadata archive and multiple file archives when needed.
- Added direct import support for multipart GDPR exports.

### Changed

- Migrated the old chat assistant runtime from the Python ML container to the Go API container.
- Read-only SQL access is now governed by the same assistant role and quality checks as tool calls.
- LLM role configuration is tied more strongly to quality checks, explicit approvals and configured context windows.
- The local LLM proxy configuration is generated from checked roles and uses a pinned image.
- Document and Markdown processing now request LLM roles through the backend broker instead of loading separate models in the ML service.
- Installations are configured more explicitly for local, server and development use cases.
- Local S3-compatible storage setup can be rerun safely and is separated from external S3-compatible storage.
- Database tuning is stored in central configuration instead of being hidden inside container overrides.
- The supported device catalog is now easier to read, with recording devices, sensors, developer apps and virtual platforms separated.
- GDPR downloads now use short-lived download sessions.

### Fixed

- Assistant write actions cannot mutate data without audit and confirmation.
- Routes can only be saved from a previously generated route preview with the matching token and profile version.
- Invalid or incomplete assistant tool calls are handled more robustly.
- ML LLM tasks degrade cleanly when the broker token or approved role is unavailable.
- Chat streaming, session switching, save errors and auth-refresh errors leave fewer stale messages or misleading success states.
- Personal data questions require tool use before the model answers when suitable tools are available.
- Local geosearch is no longer treated as if an unavailable external search backend were ready.
- Routing coverage checks correctly accept saved user places.
- Chat requests now respect the configured context window.
- Mixed route, weather, destination and coverage questions keep the required tool set.
- ML services now consume S3-compatible credentials and secret-file configuration consistently.
- Fresh installations initialize the read-only database role more reliably.
- Automatically generated secrets are no longer printed in non-interactive setup.
- Server installations no longer continue with contradictory local URL or TLS settings when a real domain is missing.
- External S3-compatible storage no longer starts the local S3-compatible service automatically.
- GDPR status checks no longer show missing export files as downloadable.
- Startup checks now fail visibly when export or import artifact storage is not writable.
- Quota and storage errors no longer publish incomplete GDPR transfers.
- Abandoned multipart uploads can be retried after their receive window expires.
- Late storage errors in edit sidecars no longer hard-fail an otherwise successful import.
- Legacy import links now redirect to the matching view in the central import page.
- Direct photo and gear-document uploads now appear consistently in queue and history.
- Gear documents are converted to Markdown and structured suggestions more robustly, including scanned PDFs and PDFs with unusable raw text.
- S3-compatible and local media paths now behave consistently across route photos, activity photos, the import queue, document processing and ML photo embeddings.
- Optional document processing no longer marks a completed upload as failed when only the post-processing step fails.
- Review counters refresh after assignment or rejection decisions.

---

## 2026-05-12

### Added

- Added central admin controls for media upload size, per-user storage quota, activity-media count and route-photo count.
- Added atomic count limits for activity media and route photos across manual uploads, import-queue assignments, automatic media matching and route-photo uploads.
- Added stable quota error reporting with per-file status for batch media uploads.
- Added automatic activity titles based on sport, start and destination place and detected summits or passes.
- Added actions to recalculate automatic activity titles from the detail page and workshop reprocessing.
- Added display preferences for choosing imported titles or generated titles.
- Added an activity-list filter for open lift review cases.

### Changed

- Photo deduplication is now user-wide and more robust across image format changes.
- Duplicate uploads can add missing metadata such as capture time, GPS data and source data without overwriting existing values.
- Higher-resolution replacement photos can replace originals and derivatives without increasing parent media count.
- Activity photos are registered only once as originals in the file store.
- Account creation seeds required system tags and rules in the same transaction as the new account.
- Activity lists, map labels, photo assignment, similar routes, segment views, summit views, tag views, multisport views and fusion views now use consistent server-side title resolution.
- Lift candidates from map data now pass through the review workflow instead of being counted automatically.
- Lift review visibility now considers all open candidates.
- Per-activity lift detection mode changes are saved immediately and only start a new detection job when needed.

### Fixed

- Restore imports stop cleanly when the target instance lacks enough storage quota.
- Import-queue assignments roll back correctly when a late deduplication, metadata or replacement step fails.
- Frontend upload errors are no longer treated as successful responses.
- Failed route-photo writes now clean up files that were already stored.
- Reprocessed activities preserve manual titles more reliably.
- Lift detection from map data is more tightly constrained to reduce false lift rides.
- Lift recompute completion now reloads activity details, streams, sensors, track summary and lift candidates.

---

## 2026-05-11

### Added

- Imported activities can again receive their referenced primary gear when archive data contains a resolvable gear reference.
- Gear documents can store purchase date, amount and currency directly on the document.
- Added deeper bike gear specifications, including frame, suspension, drivetrain, brakes, wheels, tires and cockpit details.
- Added custom fields for gear components.
- Added support for mixed wheel-size setups where applicable.
- Added component presets tied to compatible gear subtypes.
- Added setup snapshots that preserve the component list at the time a setup is saved.
- Added component lifecycle states: active, stored and retired.
- Added service intervals per component.
- Added named chain-rotation groups with inline editing.
- Added cumulative descent as a gear wear metric.
- Added sport badges on gear cards.
- Added component moving between bikes with compatibility warnings.
- Added quick-selection hints for typical and unusual modifier combinations.
- Added automation rule conditions based on gear wear totals.
- Added more precise sport assignments for imported gear.
- Added lift detection, review, statistics and recomputation directly in the enrichment pipeline.
- Added lift candidate review on activity details with compact and expanded inspection modes.
- Added lifetime lift statistics and optional lift-distance subtraction from activity and gear totals.
- Added per-activity and global lift detection settings.
- Added soft rejection of lift candidates so user decisions survive reprocessing.
- Added a bulk operator command to recompute lift detection for one user or all users with lift detection enabled.

### Changed

- Document processing now distinguishes empty extraction results from processing failures.
- Gear schema errors are detected earlier during build.
- Technical freehub labels are named by standard rather than by marketing language.
- Lift detection now runs in the main backend pipeline instead of the ML service.
- Lift labels use map names when available.
- Gear statistics account for confirmed lift subtraction.

### Fixed

- Service intervals remain correct after service entries are deleted.
- Chain rotations only accept components from the same gear item.
- Document-derived gear suggestions are mapped to valid gear types and scopes before saving.
- Duplicate climbing-harness selection was removed while keeping stored values readable.
- Parallel lift recomputes for different activities of the same user no longer block each other.
- Rejected heuristic lift candidates no longer block later map-based candidates for the same time span.
- Lift rides from secondary grouped activities no longer count twice in user statistics.

---

## 2026-05-10

### Added

- Added a type filter to import history for activities, routes, workouts, monitoring data, photos, videos, documents, gear, segments, archives and unknown entries.
- Added an `In Queue` status for photo and document uploads that need manual assignment.
- Added route, gear, monitoring, photo and GDPR archive entries to import history.
- Added import-history entries for manually uploaded media and documents from the moment of upload.
- Added component-specific dialogs on the gear detail page.
- Added searchable long select lists, multi-select fields, unit-aware fields and conditional fields for gear components.
- Added detailed fork and shock specifications.
- Added drag-and-drop ordering for free components.
- Added sport suggestions when creating gear, including additional suggestions for snow, water, diving and climbing gear.
- Added unsaved-change protection in component dialogs.

### Changed

- Workouts moved out of the main navigation and are linked from the activity list header.
- The gear detail page now uses tabs for base data, geometry, sport assignment, components and wear.

### Fixed

- Monitoring FIT files imported by URL are now stored in the correct health tables.
- Import-history status filtering now rejects invalid values instead of silently returning an empty list.
- Photo and document history entries now link to the assigned activity after assignment.
- Platform photo imports without capture timestamps now remain in queue for manual assignment.
- Route and gear import entries now reliably finish with completed status.
- Monitoring FIT uploads are consistently classified by file content.

---

## 2026-05-09

### Changed

- Modifier-tag synchronization is now more robust during concurrent bulk operations, imports and rule runs.
- Added an explicit repair function for operators to resynchronize system modifier tags from activity flags.
- Reserved modifier tag names are treated as system tags.
- System tag renames are reflected immediately in affected activities.
- Renaming a system tag to another reserved name now returns a clear conflict message.
- Direct removal of a system modifier tag link updates the related activity flag as well.

### Fixed

- The electric-bike system tag is synchronized only for cycling activities.
- Changing the sport of a cycling activity no longer triggers a database error in the modifier-tag sync path.

---

## 2026-05-08

### Added

- Added new sports and subtypes across filters, rules, imports, routes, segment eligibility and saved predicates.
- Added a central modifier registry for indoor, electric, virtual and commute modifiers.
- Added quick editing for activity metadata, including title, visibility, sport tuple, modifiers, heatmap/statistics exclusions, tags, description, perceived effort and feel.
- Added generated record and best-effort groupings from the sport taxonomy.
- Added sport subtype and modifier predicates for gear defaults.
- Added metrics and warnings for unknown sport mappings delivered by import formats.
- Added an optional internal metrics listener.

### Changed

- Import sport values are normalized from source-specific aliases into canonical sport tuples and modifiers.
- Best-effort recomputation is more robust for large datasets and uses checkpoints.
- The metrics endpoint can be served through an admin-protected application path or a separate internal listener.
- Local activity file paths now include canonical sport, subtype and modifier tokens.
- Rules, routing profiles, segments and heatmaps now use combined sport predicates.
- Database container defaults are tuned for safer filesystem operation.

### Fixed

- The electric-bike tag is limited to cycling activities.
- Virtual activities remain excluded from heatmaps.
- Predicate validation rollback handles real post-update activity data more safely.

---

## 2026-05-05

### Changed

- Summit markers are now rendered consistently on the detail map and full-screen map.
- Place point markers were removed from the activity detail map because place areas are not point features.

### Fixed

- The full-screen map no longer opens as a black map while style and capability data are still loading.
- Track gaps no longer disappear incorrectly when zoom level changes.
- The summit summary updates immediately after recomputation instead of relying on stale cached data.

---

## 2026-05-04

### Changed

- Added a clearer priority tooltip in the rule editor.
- Moved remove-condition controls to the end of the condition row.
- Made action and condition sections visually consistent.
- Moved add-action controls below the action list.
- Standardized add buttons for conditions, actions, groups and branches.

---

## 2026-05-03

### Added

- Added a map layer panel that lists active overlays with checkboxes, labels and options.
- Added drag-and-drop layer ordering.
- Added separate zones for layers above and below activity tracks.
- Added arrow controls as a non-drag ordering alternative.
- Added expandable coverage overlay groups.
- Added opacity sliders for custom tile layers.
- Added a direct link from the layer panel to custom tile-layer settings.

### Changed

- Replaced the old overlay dropdown with the new layer panel.
- Removed the separate map-layer section from the filter sidebar.

### Fixed

- Custom layer opacity sliders no longer jump back after saving.
- Traffic overlay order is preserved when toggled.
- Custom tile layers can be moved between both layer zones.

---

## 2026-05-02

### Added

- Added route edit conflict detection when the same route is saved from multiple browser tabs.
- Added a full-screen year-comparison chart with multi-year overlays and a comparison table.
- Added rolling-window mode for year comparison charts.
- Added an API endpoint for rolling year-progress data.
- Added active-filter badges on hybrid analytics charts.

### Changed

- The global analytics filter now applies only to activity-based charts.
- Career statistics now have their own sport filter.
- Health charts now have independent time-range selectors.

### Fixed

- Background rule errors now include the affected activity ID.
- Health endpoints no longer appear to apply global filters that they intentionally ignore.

---

## 2026-05-01

### Added

- Added a readiness card on the dashboard and insights page with a 0–100 score and five readiness levels.
- Added a readiness scale visualization and up to eight contributing factors with status and source labels.
- Added a source switch between wearable score and internal calculation when both are available.
- Added recommendation text and clear empty states for missing readiness factors.

### Changed

- Readiness, recovery and related scores now use a single calculation source across dashboard and insights views.
- Readiness cache is reused while a background refresh runs and is invalidated after relevant health or activity imports.
- The insights page can show readiness even when other insight sections are empty.
- Health imports now trigger readiness recomputation.

### Fixed

- Degraded-response handling now works with Unicode whitespace in JSON.
- Reconcile publishing is rate-limited and avoids blocking the database connection while waiting.
- Recompute triggers are capped across all paths.
- Duplicate readiness display in the insights tab was removed.

### Security

- Readiness preferences are restricted to the owning user account.

---

## 2026-04-30

### Changed

- Activities, planned routes, recording groups and import/fusion paths now store sport variants as a canonical sport plus optional subtype and modifiers.
- Legacy and source-specific sport values are normalized before runtime storage.
- Routing profiles now match by predicates and modifier filters.
- Segment sport filters now use allowed predicates instead of separate legacy sport arrays.
- Planned routes and route suggestions preserve sport tuple and modifiers through create, update, import, filter and profile matching.
- Activity lists, maps, analytics, records and search can combine parent sports, exact subtypes and modifiers.
- Automation rules now write canonical sport tuples and modifiers.
- Fusion and recording groups compare and preserve sport, subtype and modifier information together.
- Assistant tool vocabulary now uses the same sport tuple and modifier rules as the API.

---

## 2026-04-29

### Added

- Added an AGPL-3.0 license file.
- Added a private vulnerability reporting process.
- Added automated secret scanning, static security analysis, supply-chain checks and dependency update automation.
- Added container health checks for API, ML and frontend services.
- Added standardized image metadata labels.

### Changed

- ML builds are now reproducible by pinning the external source dependency to a specific revision.

---

## 2026-04-27

### Added

- Added route elevation profiles that cover the full drawn route including approach and departure segments.
- Added visible gaps in elevation profiles where terrain data is missing.
- Added a one-time session warning when planning in an area without elevation data.
- Added admin map-layer management for ordering, visibility, default zoom, default opacity and custom tile sources.
- Added per-user private custom tile layers.
- Added disabled-but-visible map layers with explanatory tooltips when a tile source is incomplete.

### Changed

- Elevation profile updates now handle concurrent waypoint edits more accurately.
- Older routes are completed with missing profile sections when loaded, but changes are persisted only after manual save.
- Map layer selection now reads from database configuration instead of a hardcoded list.
- Technical vector and composite layers are hidden from the general layer switcher.

### Fixed

- Elevation-data drift is reported in health status.

---

## 2026-04-24

### Added

- Added admin controls for user library folder naming and file-schema templates.
- Added default schema templates for activities, media, documents, health files and routes.
- Added per-user library folder changes and bulk rename jobs.
- Added segment editor improvements including native colored selects, edit-mode segment type selection, multi-filter difficulty matching and multi-visibility filtering.
- Added segment bulk selection, individual GPX/GeoJSON export, ZIP bulk export and bulk delete with confirmation.
- Added URL-persistent segment filters and recovery controls for filter errors.
- Added water-sport and lift segment types in the editor.
- Added leaderboards, range brush zoom, elevation-to-map hover sync, safer range sliders, save-to-detail navigation and reset options for segment editing.
- Added collapsible planner and elevation panels on the map page.
- Added responsive map controls for narrower screens.
- Added persistent full-resolution route elevation profiles and enrichment data.
- Added lazy elevation-profile fill for older routes.
- Added elevation profiles in route suggestions.

### Changed

- User settings now show the effective library schema and mark admin-locked fields as read-only.
- Segment surface selection is now available for more segment types where relevant.
- Segment difficulty badges were redesigned with separate SAC and MTB information.
- Segment color synchronization now follows the selected difficulty values.
- Route loading no longer recalculates unnecessarily when stored geometry and profile data are available.
- Switching routing engines keeps a loaded route visible until the target engine needs recomputation.
- Saving a loaded route now updates the existing route instead of opening a create dialog.
- Route GPX export defensively applies the stored profile to elevation output.

### Fixed

- Segment edit buttons are hidden from users who cannot edit the segment.
- Segment update authorization now returns a clearer forbidden response for non-owners.
- Problem-response bodies are shown in frontend error messages.
- Lift filtering no longer hides all non-lift segments.
- Segment preview geometry is unwrapped correctly.
- Light-mode contrast and padding issues in segment editor controls were fixed.
- Segment detail maps now request geometry explicitly.
- Route editor navigation from the routes page now opens the correct planner view.
- Loaded routes now fit the map to their route bounds.
- Multi-tile elevation spikes in route profiles were removed by deriving elevation from the stored profile.
- BRouter elevation values are preserved in route profiles when available.
- Suggestions and loaded routes now populate the effective profile correctly.

---

## 2026-04-21

### Added

- Added route difficulty badges for SAC, MTB and via ferrata levels.
- Added a safety indicator for unscaled via ferrata sections.
- Added interactive route map overlays for difficulty levels, forest sections and protected-area sections.
- Added route enrichment parity between direct route calculation and route suggestions.
- Added summit proximity lookup for routes and activity tracks.
- Added parsing for comma-decimal via ferrata scale values.
- Added a user setting for summit detection radius.
- Added profile controls for maximum via ferrata level and whether unscaled via ferrata sections are allowed.

### Changed

- Forest and protected-area percentages are normalized consistently across route endpoints.
- Descriptor highlighting now works for planned routes, loaded routes and route suggestions.

---

## 2026-04-20

### Added

- Added a full-screen segment editor with track, draw and lap modes.
- Added segment reverse support with rank recomputation and safe concurrency behavior.
- Added OSM-based segment metadata suggestions for surface, difficulty and color.
- Added winter-sport segment support.
- Added bidirectional matching controls for segments.
- Added map preview, direction arrows, style switching, heatmap overlay and dirty-close protection in the segment editor.
- Added a group-title backlink on the fusion editor page.
- Added timestamp inputs next to trim and split sliders in the activity editor.
- Added active-filter display and reset controls in the summit collection.

### Changed

- Segment editor controls now use a consistent orange accent and standardized pill components.
- SAC and MTB difficulty colors use a consistent three-color scheme.

---

## 2026-04-19

### Added

- Added metric-based activity route coloring on detail and full-screen maps for heart rate, pace/speed, elevation, cadence, power and temperature.
- Added zone coloring for heart rate, power and speed when zones are configured.
- Added legends for linear and zone-based route coloring.
- Added GPS teleport filtering so implausible jumps are rendered as gaps.
- Added clearer route-suggestion startpoint handling based on an existing start waypoint when present.
- Added route outdoor descriptors for technical MTB, alpine hiking, exposed sections and low visibility.
- Added interactive descriptor chips and descriptor map highlights in route suggestions.
- Added trail-visibility profile controls for routing.
- Added more route segment metadata fields for outdoor descriptors.
- Added warning output for non-fatal fusion merge issues.
- Added post-merge elevation recomputation from merged streams.
- Added per-activity segment-effort recomputation after fusion.
- Added group-context handling for selected pair or full-group fusion.
- Added an endpoint to add recordings to an existing recording group.

### Changed

- The old route-variant pipeline was removed in favor of the newer route suggestion flow.
- Route suggestion acceptance now loads the full suggested geometry instead of recalculating from only the visible waypoints.
- Fusion merge now uses the canonical endpoint and returns immediate conflict responses when concurrent merge locks cannot be acquired.
- Fusion map and chart handling now better support stationary recordings, GPS gaps and duplicate tooltip values.
- Recording-group updates are now integrated into the merge transaction.
- Segment recompute during fusion is now linear in the number of matches instead of repeatedly scanning per segment.
- Warning toasts become sticky for long or numerous fusion warnings.

### Fixed

- Route saving now includes geometry and no longer fails with an empty geometry payload.
- Descriptor chips no longer overlap route summary columns.
- Full-screen map photo thumbnails now use the correct thumbnail field.
- Fusion cleanup now uses the stored activity GPS flag instead of deriving it from an unbuilt track.
- Fusion merge and revert now invalidate all affected frontend caches.
- Descriptor highlight state and expanded route state no longer desynchronize after suggestion changes.
- Zero-distance edges no longer pollute outdoor descriptor aggregation.
- Group membership no longer leaves zombie members after fusion.
- Concurrent group-member updates and fusion merges now return a conflict instead of corrupting state.
- Background maintenance work now continues safely after a request disconnects.

### Removed

- Removed the old route variant API fields and legacy route variant selection code.
- Removed unused fusion field-copy code paths.

---

## 2026-04-16

### Added

- Added a dedicated fusion membership table as the authoritative source for fusion relationships.
- Added dismissals for fusion candidates.
- Added source tracking for photos moved through fusion.
- Added insert-based stream merge support for compressed time-series data.
- Added advisory locking and conflict preflight checks for parallel merges.
- Added sidecar metadata for fusion and manual-entry activities.
- Added fusion membership export support.

### Changed

- Fusion source activities are now hidden through parent linkage instead of being deleted or overwritten.
- Fusion field copying and stream merging are clearly separated in API and UI terminology.

---

## 2026-04-15

### Added

- Added opt-in external reverse geocoding for activities without a resolved start city, including caching, rate limits and negative caching.
- Added a backfill UI for missing start-city data.
- Added settings for provider selection, URL override and timeout.
- Added more robust restoration of map-data schema columns after data imports.

### Changed

- Automation rules with empty condition sets now evaluate to false by default.
- Reverse geocoding now uses user settings and can preload settings for large backfills.
- Geocoding backfill errors now return structured error codes.

### Fixed

- Boundary-crossing detection now triggers only for real boundary crossings.
- Interval training tags were unified to one spelling.
- Speed-based interval fallback was removed to reduce false positives.
- Recompute paths no longer overwrite accumulated manual, automatic or rule-generated tags with only source-file tags.
- Start-city lookup no longer depends on a missing map-data column.
- Weather tag synchronization no longer rebuilds the full activity tag array.

### Security

- External reverse geocoding validates schemes and blocks private, loopback, link-local and metadata-network addresses.

---

## 2026-04-14

### Added

- Added an `IMPORT_ALLOWED_DIRS` configuration to explicitly allow path-based bulk imports outside the safe default directory.
- Added a capability flag that shows whether path-based imports are enabled.
- Added admin user promotion, demotion and deletion actions with confirmations.
- Added per-user hotfolder toggles when hotfolders are admin-controlled.
- Added soft-deleted user badges in the storage dashboard.
- Added readable audit labels for user administration events.

### Changed

- Import wizard path inputs are shown only when path imports are explicitly enabled.
- Admin system settings use consistent cached queries.
- Compression jobs and TimescaleDB state changes now run only when the setting actually changes.
- Storage limit fields now use API-provided defaults as placeholders.

### Fixed

- Path-based imports now resolve symlinks before allowlist checks.
- Account and user deletion dialogs no longer submit through Enter-key bypasses.
- Last-admin checks are transactionally protected.
- Database errors in last-admin checks are no longer swallowed.
- Hotfolder toggles verify that the target user exists and is not deleted.
- Storage limits are positioned in the correct admin section.
- Empty limit values now show a validation error instead of failing silently.
- Library sync cannot be enabled for S3-compatible storage when unsupported.
- Storage dashboards count active and archived files.
- User cleanup now includes pending e-mail and e-mail token data.

---

## 2026-04-13

### Added

- Added runtime server settings for e-mail, registration, social login, limits, hotfolders, library sync and database compression.
- Added a System tab in admin settings for e-mail, registration, social login, filesystem and database settings.
- Added a rewritten setup flow with environment detection, database tuning, storage options, SMTP configuration, registration mode, compression and bootstrap admin support.
- Added file-based secret support for sensitive environment variables.
- Added an admin test-e-mail endpoint with rate limiting.
- Added a redesigned GDPR import engine that imports files first, resolves JSON references later and reports step progress.
- Added a GDPR import CLI and API with status polling and frontend upload flow.
- Added file import through the unified file store during GDPR imports.
- Added post-import recomputation jobs for enrichment, heatmap, performance and segment matching.
- Added English and German support for Strava archive imports.
- Added an S3-compatible connectivity guard that prevents startup when configured storage is unreachable.

### Changed

- SMTP sending now supports implicit TLS, mandatory STARTTLS by default and relay servers without authentication.
- Mail sending reads current runtime settings instead of fixed startup configuration.
- Frontend URL and application URL handling were unified.
- Import conflict handling now treats missing file references as null instead of inventing phantom IDs.
- GDPR import progress is now step-based.
- System tags are correctly categorized as system tags instead of custom tags.
- Strava imports parse localized headers, date formats, number formats, weight units, gear sport lists and privacy-zone radius units.

### Fixed

- SMTP on implicit TLS ports now works correctly.
- Runtime settings are saved transactionally.
- Secure-cookie detection now uses the current application URL.
- File attachment references no longer create phantom file IDs.
- Edit sidecar import no longer double-remaps parent IDs.
- JSON reference remapping no longer drops keys when an ID mapping is missing.
- Monitoring and health imports preserve negative elevation and zero-degree temperature values.
- Weight parsing accepts pounds in more input forms.
- S3-compatible bucket checks cover all configured buckets.

---

## 2026-04-12

### Added

- Added a round-trip route quality gate using reachable-area analysis, route variants and quality classification.
- Added route suggestion metrics and UI labels for loop quality and target fit.
- Added outdoor-aware one-way handling for routing profiles.
- Added authentication proxying for local vector tiles so user-specific map data is served only through the API.
- Added automatic TSS recomputation when training zones change.

### Changed

- Round-trip suggestions now use a newer deterministic route candidate flow.
- One-way handling now distinguishes trail-like and road-like contexts by routing profile.

### Fixed

- User heatmap data is no longer exposed through unauthenticated tile access.
- Current-session detection now uses the configured refresh cookie name.
- Route suggestion error handling returns a failure instead of an empty success response when route building fails.
- Route suggestion colors now cover the supported maximum number of variants.

### Security

- Local tile requests now require authentication and enforce the current user context server-side.

---

## 2026-04-11

### Added

- Added centralized account-settings strings to prepare for localization.

### Changed

- Activity charts now use downsampling and progressive rendering more carefully for dense time-series data.
- Developer field charts use a more memory-efficient data structure.

### Fixed

- GDPR export now checks schema version, ZIP writer errors and manifest metadata more robustly.
- GDPR purge audit logging now treats missing audit entries as an error path.
- GDPR purge uses per-user locking and retry handling for serialization failures.
- Password-change validation no longer hides database failures as unauthorized responses.
- First-time setup is no longer blocked by invite-only registration mode when no user exists.

---

## 2026-04-06

### Added

- Added API and ML liveness, readiness and health endpoints with deployment-friendly semantics.
- Added JSON logging configuration for the ML service.
- Added health checks for all major containers.
- Added a production frontend container with SPA routing, asset caching and compression.
- Added optional service profiles for S3-compatible storage, ML and LLM services.
- Added safe bootstrap-admin creation for fresh installations.
- Added a setup flow for prerequisites, domains, certificates, storage backend, feature profiles and port conflicts.
- Added documentation and sample environment configuration for self-hosting.
- Added TCX lap extension parsing, maximum speed import and additional device/developer app recognition.
- Added developer-field columns for body temperature, radar, running smoothness and glucose streams.
- Added blood-pressure and weight/body-composition manual entry flows.
- Added effort percentile badges, personal-record progression timelines, six-way activity comparison and training-zone editing.
- Added automatic best-effort computation on import and a full-user recomputation endpoint.
- Added suspicious-power advisories for best efforts.
- Added a complete GDPR export engine with background jobs, status polling, streamed download, manifest, schema metadata and rate limiting.

### Changed

- Hardcoded data directories were replaced by configuration fields.
- The API is exposed through the frontend/proxy path by default.
- Elevation and routing data volumes are writable where downloads require it.
- Container images are pinned instead of using floating tags.
- Health and chart queries are parallelized or batched where safe.
- Activity comparison now avoids double downsampling.

### Fixed

- Local HTTP setup no longer enters an HTTPS redirect loop.
- Rootless container volume ownership works more reliably.
- Bootstrap and health endpoints are safe with missing database handles.
- ML health checks no longer fail because the health-check binary is missing.
- Required secrets are generated reliably in quiet setup mode.
- Routing profile uploads now write to the configured profile directory.
- Frontend waits more reliably for API readiness on startup.
- Personal-record tie handling is stable.
- Repeated developer-field backfills no longer null populated activity fields.
- Glucose chart thresholds are separated for exercise and fasting contexts.
- Running-dynamics charts appear only for activities with running-specific data.
- Mobile health timestamps with time-of-day no longer overwrite same-day measurements.
- Background backfills use graceful shutdown and per-user timeouts.
- Mobile health data has explicit source priority.
- GDPR deletion now covers renamed and previously missing health tables.
- GDPR export no longer marks a purge job as complete outside the deleting transaction.

### Security

- API and ML containers now run as non-root users.
- Local S3-compatible secrets are generated from templates instead of committed defaults.
- GDPR export and cleanup validate temporary file paths.
- User-facing GDPR export errors are sanitized.

---

## 2026-04-05

### Added

- Added a unified geofence condition with start, end and track checks, circle or polygon shapes and inside/outside modes.
- Added track-crossing geofence checks for automation rules.
- Added a commute rule flow from a manual commute tag and from privacy zones.
- Added dwell checks for long stationary stays inside a geofence.
- Added route profile defaults from JSON configuration and configurable road/path cost factors.

### Changed

- Geofence conditions are now normal rule conditions instead of a special rule-editor section.
- Explicit commute rules replaced the previous ML-based commute clustering approach.
- Routing profile import accepts both current and older profile formats.

### Fixed

- Commute analytics filters use the current system-tag fields.
- Dry-run evaluation guards now also apply to fallback branches.
- Routing profile UI sliders and defaults match backend ranges.

---

## 2026-04-04

### Added

- Added an automatically generated supported-device reference.
- Added personal-record detection for distance, elevation gain, power and superlative efforts.
- Added near-miss detection and personal-record badges on activity details.
- Added a personal-records page with sport and year filters.
- Added top-three segment personal rankings.
- Added running form analysis with duty factor, vertical ratio, ground-contact balance and fatigue index.
- Added sport-specific and combined performance-management charts.
- Added incremental map-data update endpoints and scheduled updates.
- Added multi-route comparison, landscape preferences, surface preference and custom routing profiles.
- Added route coverage scoring and user-managed routing profiles.
- Added recognized sensor sources from developer-field apps.

### Changed

- Best-effort and running-form recomputation can be selected in reprocessing scopes.
- Background jobs are guarded per user rather than globally where appropriate.
- Stale running jobs are cleaned up on startup.
- Route suggestion hover and keyboard behavior were improved.

### Fixed

- Soft-delete cleanup, fusion restore and sport edit safety were improved.
- Advisory locks now pin database connections correctly.
- Map-data update schedules use the correct update timestamps.
- Power best-efforts now use time-weighted averages.
- Running-form and performance charts received formatting and baseline fixes.
- Route profile validation and preference clamping were hardened.
- Industrial-noise coverage no longer includes solar parks.

---

## 2026-04-03

### Added

- Added a generic developer-field chart for activity details.
- Added a sticky chart controls header.
- Added a draggable chart legend chip bar.

### Fixed

- Device-name resolution was improved for recording devices, watches, sensors and developer-field sources.
- Grouped recordings now show the correct recording device name.
- Activity chart tooltips, units, ordering, map hover marker behavior and power-phase styling were corrected.

---

## 2026-04-02

### Added

- Added route planner layout improvements, surface display and drag-to-insert waypoints.
- Added hover-to-highlight for route surfaces on the map.
- Added manual input for numeric routing sliders.
- Added workout-linked activity counts.

### Fixed

- Route planner issues around disconnected road profiles, shrinking waypoint lists and filter panels were fixed.
- Activity comparison tooltip alignment and route planner navigation issues were corrected.

---

## 2026-04-01

### Added

- Added ELSE and ELSE-IF branches to automation rules.
- Added trigger-event filtering, stop-on-match behavior and retroactive application controls.
- Added webhook and in-app notification rule actions.
- Added dry-run previews with activity metadata.
- Added recording group device tabs on activity details.
- Added expanded fusion badges with member rows, device details and elevation information.

### Changed

- Fusion editor layout now places title and tags above the field table.
- Map layout, planner panel scrolling and overlay alignment were improved.

### Fixed

- Automation branch evaluation now runs in the correct order.
- Tag addition skips deleted tags.
- Rule branch display, loading, formatting and card display were corrected.
- Webhook execution drains responses and uses safer network checks.
- Activity comparison now aligns all sources to a shared timeline.
- Routing now follows road geometry when retracking partial edges.
- Map full-screen overlay, primary-source updates and source-card interactions were fixed.

---

## 2026-03-31

### Added

- Added a broader automation-rule system with trigger filtering, stop-on-match, retroactive flags, post-enrichment hooks, recommended rules, dry-run previews and many new conditions and actions.
- Added recording groups with automatic group detection, group pages, fusion queue integration and secondary-activity filtering.
- Added expanded FIT file support for developer fields, dive data, health context, workouts, power phase, GPS accuracy and heading.
- Added developer-field charts and running power support from compatible foot pods.
- Added dive analytics, gas tables, decompression overlays and oxygen-pressure charts.
- Added route edge projection, draggable route control points and off-road segment editing on the main map.
- Added segment export, segment bulk export, segment bulk delete and select-all operations.
- Added barometric pressure charts and a map view-mode off switch.

### Changed

- Fusion merge copies more activity metadata and stream columns.
- Recording-group pagination is now applied to groups rather than joined rows.
- Dive charts and route-planner interactions were improved.

### Fixed

- Fusion badge updates, group integration and secondary-activity filtering were corrected.
- Routing error handling, approach layers, elevation prefixing and route fallback behavior were improved.
- Dive chart lifecycle, multi-axis charting and gas data handling were fixed.
- Capabilities queries were optimized.
- Weather data is now loaded for rule evaluation.
- Developer-field chart rendering, negative-value handling and dark-mode tooltips were corrected.
- Map and route planner bugs around dragging, double clicks and layer guards were fixed.

### Removed

- Removed the separate off-road editor component because editing moved to the main map.
- Removed straight-line fallback routing in favor of structured route errors.

---

## 2026-03-30

### Added

- Added indoor activity taxonomy and an indoor system tag.
- Added an indoor badge in the activity list.
- Added a location-presence filter.
- Added a map-based location assignment section for activities without GPS.
- Added a unified speed/pace chart with sport-specific defaults.
- Added chart image export.
- Added segment export and bulk operations.
- Added a sport taxonomy label system and typed API interfaces for many activity detail data types.
- Added chart tabs, picture-in-picture map, gradient coloring in elevation profiles and sport-specific statistic components.

### Changed

- Indoor assignment and map filter labels now refer to location assignment rather than only indoor pins.
- Speed/pace controls were moved into chart headers.
- Activity detail pages were split into focused components.
- Activity files use better centralized download and authorization helpers.

### Fixed

- Legacy fixed-offset timezones no longer crash date formatting.
- Activity calendar and dashboard date handling now normalizes fixed-offset timezones.
- Existing offset timezones can be upgraded to IANA names when GPS coordinates are available.
- Unwanted chart brush toolbar icons were removed.
- Pace and speed labels were corrected.
- Routing, capability checks, location picker, route planner and segment export issues were fixed.

### Removed

- Removed older separate speed/pace and GAP chart components after consolidation.

---

## 2026-03-29

### Added

- Added a background job for computing fusion candidates and caching the result.
- Added proactive fusion-cache computation after imports.
- Added cross-tab event sharing so only one browser tab holds a live job stream.
- Added cross-tab authentication synchronization.
- Added server-side limits and periodic revalidation for live job streams.
- Added automatic activity timezone detection from GPS with fallbacks.
- Added VO2max, GPS heading, dive settings, dive gases, sport/activity messages, zone times, device software version and timezone-offset parsing from activity files.
- Added many additional device and manufacturer mappings.
- Added an admin endpoint to backfill timezones.
- Added a rebuilt training-load calculation pipeline with multiple TSS methods, thresholds, TRIMP, rolling ACWR and projections.

### Changed

- Fusion queue responses now include both items and a computing flag.
- Job and notification polling now use the live stream as the primary source with a slower safety net.
- Background job errors are truncated for display.
- Job completion labels are centralized.

### Fixed

- TCX imports now tolerate floating values in integer-like fields.
- Device serial-number matching no longer collides across manufacturers.
- Development manufacturer and product resolution was improved.
- Dive summary fields and TCX lap parsing were fixed.
- Missing activity session fields are now extracted.
- Normalized power calculation no longer treats missing power samples as zero.
- Several health, timezone, virtual-activity and recompute idempotency issues were corrected.
- Multi-tab connection exhaustion and live-stream goroutine leaks were fixed.

---

## 2026-03-28

### Added

- Added private and public segment visibility with owner and admin access rules.
- Added segment publish flow with all-user recompute.
- Added segment delete authorization and admin audit logging.
- Added segment leaderboard privacy controls that hide sensitive health metrics for other users.
- Added coverage visualization layers for nature, water, land use, protected areas, urbanization, traffic, noise and quietness.
- Added persistent binary coverage grids and a coverage tile API.
- Added coverage build actions in admin settings and import pipelines.

### Changed

- Coverage reading now uses disk-backed grid files with an LRU cache.
- Large source files and map pages were split into domain-focused components.
- Segment ranking counts public efforts for global ranking and all efforts for personal ranking.

### Fixed

- Coverage tile seams, boundary tile discovery and zoom-dependent gaps were fixed.
- Activity file format detection now respects FIT header length.
- TCX uploads get the correct content type.
- Wrapped database no-row errors are handled consistently.
- Auth responses consistently include no-cache headers.
- Empty or unused queue paths were removed.

### Security

- Segment visibility is enforced with allowlisted public checks.
- Cross-user leaderboard health metrics are removed.
- Segment deletion uses sentinel errors to avoid existence leaks.

---

## 2026-03-27

### Added

- Added parsing for additional FIT file types including monitoring, sleep, oxygen saturation, sport zones, workouts, courses, weight, segments and training readiness.
- Added high-resolution health monitoring storage and daily aggregates.
- Added training zones with source-priority upsert behavior.
- Added health monitoring endpoints with auto-bucketing.
- Added routing of all FIT uploads through a shared file-type dispatcher.
- Added file storage for monitoring FIT files.
- Added a tag-cover retrieval endpoint.
- Added metadata sidecars for activity files in local and S3-compatible storage.
- Added companion file API support in the file store.
- Added an admin sidecar backfill endpoint and UI action.
- Added restore support for S3-compatible backends.
- Added sidecar tracking in the file registry.

### Changed

- Health sleep, weight and oxygen-saturation data now store more fields.
- Health upserts now consistently use source priority.
- Bulk imports temporarily adjust compression policy for better performance.

### Fixed

- Tag cover uploads now persist the cover file and response data correctly.
- Tag cover thumbnails are generated again.
- Gear document upload now classifies image documents correctly.
- Photo thumbnails and previews can be recomputed reliably.
- S3-compatible photo serving uses the API proxy instead of browser redirects to internal hostnames.
- Storage migration is idempotent after duplicate registry entries.
- Activity updates and recomputes write metadata sidecars correctly.
- Companion sidecars are deleted correctly in S3-compatible storage.

---

## 2026-03-26

### Added

- Added a unified file store with per-file backend dispatch for local and S3-compatible storage.
- Added an offline storage migration CLI with checksum verification.
- Added a maintenance-mode guard during storage migration.
- Added thumbnail and preview files as registry entries.
- Added batch thumbnail lookup for photo feeds.
- Added an admin thumbnail backfill endpoint.
- Added a storage reconciler for dangling records, orphan objects and integrity warnings.
- Added file registry and generic attachments for stored files.
- Added per-file-type schema settings and library folder settings.
- Added a local library watcher with real-time and periodic scanning.
- Added an admin storage dashboard and reconciliation trigger.
- Added restore support from filesystem backups.

### Changed

- All file I/O now flows through the unified file store.
- Derivative files are excluded from quota and ZIP export where appropriate.
- Import queues use generic backend and path columns.
- Garmin and Strava importers now enforce safer path and size handling.
- Profiling endpoints are disabled by default and require explicit enablement.
- Local storage is the default backend.

### Fixed

- Local writes no longer exhaust readers after filename collisions.
- S3-compatible uploads no longer double-buffer large files.
- Partial local writes are cleaned up on disk-full errors.
- ZIP exports normalize paths to prevent path traversal.
- Vector-literal validation was hardened.
- Storage reconciliation supports S3-compatible storage in parallel.
- GDPR purge now deletes S3-compatible media and edit sidecars through the unified file store.

### Security

- URL imports block private and loopback addresses.
- Gear and component deletion check ownership.
- Library watcher paths validate user identifiers.
- Uploads fail when no storage backend is configured instead of silently losing files.

---

## 2026-03-25

### Added

- Added configurable highway and path cost factors for routing profiles.
- Added an endpoint that exposes full routing profile defaults.
- Added a highway-cost editor in the profile UI.
- Added custom JWT claims for admin, e-mail verification and forced password-change state.
- Added password-change enforcement middleware.
- Added resend-verification, change-email, confirm-email-change, account-delete, cancel-deletion and data-export account endpoints.
- Added a richer current-user endpoint and profile update endpoint.
- Added session IP address and current-session markers.
- Added admin user creation, password reset, restoration and audit-log views.
- Added a GDPR purge background job for expired soft-deleted users.
- Added account, admin user and audit-log UI pages.
- Added email verification banners and guards for admin and forced password change.

### Changed

- Admin checks use JWT claims and refresh after role changes.
- OAuth-only users can set a password without an existing password.
- Unverified users can log in and are guided by the frontend banner.
- Username validation is shared across registration, profile editing and admin user creation.

### Fixed

- A routing parent-chain issue for gravel routes was fixed.
- Seed handling for long routes was widened.
- A legacy external-auth identifier column was removed.

---

## 2026-03-24

### Added

- Added native e-mail/password authentication with secure password hashing, refresh-token rotation and audit logging.
- Added social login support, mobile PKCE authentication, registration modes, e-mail verification and password reset.
- Added session listing and revocation for users and admins.
- Added rate limiting, trusted-proxy handling, security headers and fetch-metadata CSRF protection.
- Added virtual activity detection and a virtual activity flag.
- Added heatmap and statistics exclusion flags per activity.
- Added virtual activity list filters, analytics filters and visual badges.
- Added virtual activity support for manual activities.
- Added landmark selection improvements for long-distance routing.
- Added additional elevation data for more regions.

### Changed

- Authentication now uses native tokens and no longer requires the previous external authentication stack.
- Virtual activities are represented as an orthogonal flag rather than as separate sport types.
- Heatmap inserts and statistics queries now respect exclusion flags.
- Hiking routing now prefers trails and tracks more strongly.

### Fixed

- Password hashing, OAuth state validation, request size limits, e-mail normalization and rate limiting were hardened.
- Elevation-related route seed selection now handles mountain crossings more reliably.

### Removed

- Removed the previous external authentication containers and related OIDC handling.

---

## 2026-03-23

### Added

- Added expanded FIT activity support with many additional fields, stream columns and detail tables.
- Added activity events, sets, jumps, HR data, segment laps, workouts and developer field definitions.
- Added routing cache budget controls and runtime configuration.
- Added map pass and peak landmark selection for routing.
- Added asymmetric bidirectional search and valley segmentation for routing.
- Added manual activities with source JSON storage and sidecar metadata.
- Added manual-entry tagging and support for perceived effort and feel.
- Added reprocessing for manual and CSV-only imported activities.
- Added shared HTTP utilities, import utilities, chart hooks, modal components and geo utilities.

### Changed

- Tile memory estimation now excludes memory-mapped sections.
- Manual activities and activity edits refresh sidecar metadata.
- Health listing handlers and background job guards were consolidated.

### Fixed

- Power phase scaling was corrected.
- Segment lap inserts no longer use the wrong placeholder count.
- Workout hash conflicts and legacy temperature field types were fixed.
- Multisport parent source-file references are stored correctly.
- Recompute jobs now limit work to the selected activity data areas.
- Ownership checks were added to gear and lift candidate handlers.
- Duration formatting defaults were restored after refactoring.

---

## 2026-03-22

### Added

- Added tile-cache monitoring counters in routing status.
- Added a border-node lookup cache for cross-tile routing.
- Added a full-screen summit collection map with filters, linked activity lists and mobile-friendly layout.
- Added a summit collection route and a link from the map filters panel.
- Added summit activity lookup endpoints.

### Changed

- Long-route expansion limits were increased.
- Neighbor tile lookup was optimized to avoid heap allocations.
- The public naming was standardized from peak collection to summit collection across UI and API.
- Summit filters now use URL state.

### Fixed

- Long-route timeouts caused by tile-cache thrashing were resolved by increasing cache capacity.
- A graph section alignment issue that forced heap copies was fixed for future tile rebuilds.

---

## 2026-03-21

### Added

- Added interval detection from split data.
- Added unified elevation filtering and sport-adaptive ascent classification.
- Added POI-first stop detection and hybrid settlement detection.
- Added a re-enrichment endpoint with module selection and background job integration.
- Added more accurate surface and way-type enrichment using nearest-way and graph matching.
- Added separate surface and way-type bars in the frontend.
- Added landmark-based routing acceleration, dynamic cost estimates and coverage query support for the assistant.
- Added a landmark-only rebuild endpoint.
- Added DEM download support for configured regions.
- Added an analytics settings tab with consolidated enrichment toggles.
- Added a shared geo package.

### Changed

- Surface grouping and colors were simplified for readability.
- Map-data category naming was standardized from peak to summit.
- Recompute now runs asynchronously with background job status.
- Coverage values are no longer written back to map-data tables unless explicitly enabled.
- Several hot paths now use batch inserts and parallel post-processing.

### Fixed

- Summit display and enrichment counters now use the correct summit category.
- Ascent detection no longer creates excessive micro-climbs.
- Stop detection ignores unnamed generic pauses and requires longer dwell time for gastronomy stops.
- Waterway and boundary enrichment was corrected.
- Device data repair fixed shadow devices and stale device-type arrays.
- Coverage query and route membership endpoints were corrected.
- Heatmap rebuild now includes point data.

---

## 2026-03-20

### Added

- Added landmark-based route acceleration and GraphReader-based isochrones.
- Added route suggestions using the tiled graph reader.
- Added a coverage query endpoint and assistant tool.
- Added more landmark POI types.

### Changed

- pgRouting and the monolithic graph path were removed in favor of the tiled graph router.
- Enrichment settings were consolidated into a single analytics settings tab.
- Tag contrast now uses a shared luminance-based utility.

### Fixed

- Geometry handling, surface rounding and route-membership enrichment were corrected.
- Settings UI action buttons were standardized.

### Removed

- Removed the pgRouting dependency and old monolithic graph tables.

---

## 2026-03-19

### Added

- Added a device and sensor registry with automatic recognition from activity files.
- Added device and sensor APIs, rules conditions, activity filters and frontend device pages.
- Added a shared geo package for distance, Hausdorff, simplification and geometry encoding.
- Added a tiled graph reader and unified router.
- Added a traffic coverage layer.
- Added in-memory segment matching and a parallel recompute worker pool.

### Fixed

- Track geometry insertion now uses binary geometry input.
- Routing regressions around turn costs, cost margins and long hilly routes were fixed.
- Coverage cache access is now concurrency-safe.
- Device deduplication and product-name update behavior were corrected.
- Background jobs now expose error text.

### Performance

- Stream insertion, heatmap insertion, post-processing, stream enrichment and recompute paths were batched or parallelized.
- Rule evaluation avoids unnecessary string formatting in hot paths.
- Database pool size was increased for parallel workloads.

---

## 2026-03-18

### Added

- Added in-memory coverage rasterization for forest, land use, water, protected areas, urbanization, river proximity and noise.
- Added configurable noise sources.
- Added an OSM pipeline management UI with separate panels for enrichment, tile building, local routing-data build and BRouter segment download.
- Added opt-in post-import pipeline steps.
- Added chunked enrichment with resume support and real progress reporting.
- Added BRouter segment download support.
- Added graceful shutdown handling for background jobs.
- Added resilient multi-region import behavior with partial-failure notifications.

### Changed

- Coverage and enrichment pipelines were moved away from memory-heavy SQL temp-table workflows.
- Routing engine naming was standardized in the UI.

### Fixed

- BRouter compatibility, coordinate ordering, download validation and shared-volume labels were fixed.
- Elevation import generation works with newer database versions.
- Stale import regions are reset on startup.
- Coverage traffic-class SQL and import cleanup behavior were corrected.

---

## 2026-03-17

### Added

- Added a tiled graph engine with tile IDs, cross-tile routing, border-node indexing and LRU caching.
- Added sport-specific routing profiles and cost factors.
- Added a routing profile editor and engine toggle.
- Added local BRouter data build support from map files.
- Added elevation reading from HGT files.
- Added GPS correction, speed smoothing, distance gap filling and elapsed-time correction.
- Added a unified tag system with an activity-tag junction table and persistent removals.
- Added rule actions and conditions for fields, sun elevation and start/end distance.
- Added an electric-bike system tag and filters.
- Added tag cover thumbnails.

### Changed

- Routing memory usage was reduced through graph streaming, compressed structures and memory-mapped sections.
- Automation rules now apply to non-GPS activities as well.

### Fixed

- Chart zoom synchronization no longer cascades or hangs.
- Map dragging and snap zones were improved.
- Segment navigation queries and weather backfill were corrected.
- Missing tag automation columns and skipped tag schema updates were repaired.

---

## 2026-03-16

### Added

- Added weather enrichment with configurable preferences, weather tags and backfill jobs.
- Added Go-based stream enrichment for stops, ascents and intervals.
- Added ML service capability detection.
- Added a Go analytics package for readiness, anomaly, projection and correlation calculations.
- Added graph edge geometry and elevation profiles.
- Added a unified import log for all importers.
- Added activity trim and split editor improvements.
- Added unified tag rendering.
- Added additional map-data columns in graph tiles.

### Fixed

- Weather model selection and labels were corrected.
- Stream enrichment and ML capability race conditions were fixed.
- Routing graph build memory usage was reduced.
- Import lifecycle and consistency issues were fixed.
- Activity distance handling across lap resets and multisession files was improved.
- Map tile sources were corrected.

---

## 2026-03-15

### Added

- Added per-region map-data import with staging and transactional merge.
- Added scheduled map-data updates with patching support.
- Added preprocessing with tag filtering and merge steps.
- Added more noise source categories.
- Added browser notifications for completed jobs.
- Added region-filtered enrichment.
- Added tag cover image groundwork.
- Added trigram search for addresses and places.

### Fixed

- Map-data geometries now use the correct coordinate system.
- Enrichment polygon joins handle invalid geometries more safely.
- Forest coverage is clamped to avoid values above 100%.
- Region category state is replaced instead of accumulated on reimport.
- Startup resets import-specific database tuning.
- FIT and TCX speed and distance can be derived from GPS when missing.
- Tag activity counts are repaired after activity deletion.
- Notification API calls use the authenticated client.

---

## 2026-03-14

### Added

- Added the core A* routing engine with multi-pass search, elevation-aware costs and GeoJSON output.
- Added mixed-geometry POI support for map data.
- Added landuse, railway and piste area import support.
- Added sport conflict detection and resolution for imports.
- Added retry endpoints for map-data enrichment and topology steps.
- Added improved job indicators and compressed job data.
- Added raster-based enrichment for forest, protected areas and land use.

### Fixed

- Route membership now uses relation members where available.
- Geometry snapping tolerance was corrected.
- Region status is marked before clearing data to improve crash recovery.
- Routing handlers were hardened and input ranges validated.
- A water-sport mapping issue in imports was corrected.

---

## 2026-03-13

### Added

- Added the graph engine data structures, topology builder, tag encoding, elevation sampling, serialization and rebuild status APIs.
- Added spatial enrichment for forest, noise, traffic, protected areas, land use and route membership.
- Added elevation-data schema and fallback handling.
- Added a map-data region manager with status, disk usage, cancel and delete endpoints.
- Added offline map capabilities and style support.
- Added assistant routing tools for POI search, trail search, route planning, isochrones and profile selection.
- Added address and place search.
- Added routing profiles and BRouter build scripts.
- Added road tile sources and wind turbine import as a noise source.

### Fixed

- Spatial enrichment now uses the correct coordinate system.
- Routing profiles were aligned between frontend and backend.
- Elevation tile metadata is populated after import.
- Long map-data jobs remain visible.
- Large imports avoid memory-heavy cache settings.
- Schema-drift-sensitive topology code now builds column lists dynamically.

---

## 2026-03-12

### Added

- Added a central import service for activities, photos, orphan photos and queued photo resolution.
- Added perceptual photo hashing for image and video deduplication.
- Added an import queue for orphan photos.
- Added a unified map-data schema with way, POI, route, piste, glacier and wetland support.
- Added a map-data import assistant with category selection.
- Added platform deeplinks on activity details.
- Added persisted credentials for the Komoot importer when enabled.
- Added visibility mapping from imported activity data.

### Fixed

- Multisport FIT import now handles multi-session files and same-sport sessions correctly.
- Source sport priority and device-specific sport fallback were improved.
- Credential encryption and lifecycle handling were hardened.
- Distance offset handling across lap resets was corrected.
- Route geometry inserts are forced to two-dimensional geometry.
- Map tile configuration was updated for the new map-data schema.

---

## 2026-03-11

### Added

- Added the Komoot importer for activities, photos and planned routes.
- Added Garmin courses import into planned routes.
- Added Strava routes import into planned routes.
- Added route duplicate detection using source identifiers, bounding boxes and shape similarity.
- Added larger photo previews and configurable video preview frame handling.

### Fixed

- Tag activity counts now update correctly.
- Tag text color is calculated for readability.
- Frost automation field names were corrected.
- Electric-bike detection uses a flag instead of a separate sport type.
- Komoot sport mapping and generic FIT fallback behavior were corrected.
- Route duplicate detection and route-import settings were refined.

---

## 2026-03-10

### Added

- Added routing and geodata architecture including BRouter proxying, isochrones, elevation data, route CRUD, automatic route suggestions, POI search and route planner UI.
- Added route photo and tag management, GPX export, route duplication and route creation from activities.
- Added activity elevation and distance correction actions.
- Added runtime capabilities for routing, elevation data, isochrones, offline maps and surface enrichment.
- Added local map and geodata status settings.
- Added fusion merge that creates a new merged activity and keeps source activities restorable.
- Added fusion revert and delete-source choices for fusion and multisport parents.
- Added cached Terra Incognita coverage.
- Added photo previews, authenticated image loading and manual photo geolocation.
- Added duplicate detection for photo and gear document uploads.
- Added Strava media duplicate detection and improved media assignment.
- Added a dedicated fusion workshop page and post-import fusion notices.
- Added upload progress reporting for archive uploads.
- Added multisport detail views, combined charts, map hover synchronization, background recompute and ZIP export.
- Added configurable enrichment module toggles.
- Added semantic photo search, text embedding endpoints and a photo feed.
- Added video, HEIC and JXL support for media uploads.
- Added local LLM chat improvements, tool access and token/context usage display.

### Changed

- Duplicate uploads and already-running recomputes return structured success-like statuses instead of hard HTTP failures.
- GPS similarity now uses overlap percentage rather than only shape distance.
- Fusion candidates are based on real time overlap where possible.
- Import wizard review moved to the fusion workshop page.
- Activity import detection counts only activity FIT files for the activity importer.
- Terra Incognita now shows all activities without the old filter panel.
- Activity lists hide child activities by default.

### Fixed

- BRouter proxy inputs are allowlisted and bounded.
- Ownership checks were added for POI search and route photos.
- Elevation and topology handlers no longer leak internal errors to clients.
- Route suggestion, GPX download, route save dialog, map style switching and Terra Incognita rendering were fixed.
- Garmin and Strava jobs are visible in the active jobs indicator.
- Multisport export, edit buttons and recompute response handling were fixed.
- Large map-data imports no longer overflow progress counters.
- Heatmap tile optimization that caused gaps was reverted.
- Indoor chart X-axis defaults use GPS availability more reliably.

### Security

- BRouter proxy requests use a profile allowlist and bounded alternatives.
- Route photo and media serving enforce ownership and user prefixes.
- URL imports have hardened SSRF protection.

---

## 2026-03-09

### Added

- Added advanced analytics with HRV analysis, feature engineering, change-point detection, readiness, anomaly detection, clustering, correlations and forecasts.
- Added mobile API readiness with PKCE token exchange, device registration, health ingest and notifications.
- Added time-series forecasting models with lazy loading and prediction endpoints.
- Added route similarity analytics.
- Added streaming chat sessions with rate limiting and message history.
- Added a daily feature store.
- Added a configurable chat assistant pipeline with profiles, routing, skills, tool definitions, SQL validation and Markdown rendering.
- Added chat profile settings in the frontend.

### Changed

- The ML container was updated to a newer Python runtime.
- Health snapshot storage was renamed and extended with additional fields.
- Garmin health snapshot imports now read more wellness fields.

### Fixed

- ML settings routes were moved to the user settings path used by the frontend.
- Job streaming now sends authorization headers correctly.
- SQL column names in assistant tools match the current health snapshot schema.
- Forecast inference no longer blocks the ML service event loop.
- Health snapshot processing handles nulls more safely.

### Breaking Changes

- The health snapshot table name changed as part of the schema update.

---

## 2026-03-08

### Added

- Added FIT-level fusion and a fusion page with multi-source track overlays and stream-source selection.
- Added multisport parsing with parent/child activity models.
- Added manual grouping and ungrouping of activities.
- Added combined maps for multisport parents.
- Added a map-based activity editor with visual trim and GPS outlier markers.
- Added local vector-map tiles as selectable map styles.
- Added Terra Incognita map view.
- Added URL import handling with server-side safety checks.
- Added multisport export, import progress updates, power-duration charts, summit filters and expanded health charts.
- Added document processing notifications and document review auto-refresh.

### Changed

- Map styles are now shared across map components.
- Segment editor UI and map style handling were refreshed.
- Race and interval indicators moved toward tag-based representation.

### Fixed

- Ownership checks were added to multiple activity detail, stream, sensor, gear and segment handlers.
- Media serving and heatmap tiles now enforce user scope.
- Side-effect and stale-closure issues in enrichment progress and map overlays were fixed.
- Fusion stitching and competition tags now use more efficient and consistent data writes.
- Multisport UI, API calls and map layer race conditions were corrected.

### Security

- Path traversal in the file shadow store and SSRF risks in URL imports were hardened.
- Heatmap tile functions now filter by user.

### Removed

- Removed a legacy race column in favor of tags.
- Removed an unused enrichment module.

---

## 2026-03-07

### Added

- Added a unified analytics filter panel with sport hierarchy, search and tri-state tag/gear filters.

### Changed

- Commute detection moved from a boolean field to the commute tag system.
- Several runtime dependencies were updated.

### Fixed

- Training monotony and monotony formula calculations were corrected.
- Recompute-all progress now reaches 100% even when individual activities fail.
- Segment distance uses geodetic length.
- Import redirects, request body serialization and gear update methods were corrected.
- Map filters now reload tiles correctly after tag or gear changes.
- Heatmap, Terra Incognita and map style overlay updates were fixed.
- Import progress and module error reporting were corrected.
- Segment recompute now passes a valid user context.

---

## 2026-03-06

### Added

- Added cursor-based segment pagination and infinite scroll.
- Added segment filters for ridden-only, sport groups and terrain types.
- Added a segment detail page with minimap, performance chart and activity list.
- Added segment overlays on the main map with favorites and sport filters.
- Added OSM import assistant progress steps.
- Added global background job tracking and active job indicators.
- Added persistent status for segment and activity recompute jobs.
- Added Strava photo import.
- Added calendar year-picker and health overlays.
- Added a reusable modal system and toast notifications.

### Fixed

- Export actions now use authenticated downloads and correct filenames.
- Heatmap line tiles use precomputed projected geometry and new indexes for performance.

---

## 2026-03-05

### Added

- Added persistent map viewport and default map style settings.
- Added redesigned location pin popups with images, photo gallery, color picker and linked activities.
- Added magnetic drag-and-drop assignment for activities and location pins.
- Added custom map marker editing and images.
- Added system weather tags and weather-tag normalization.
- Added full reprocessing controls for enrichment modules.
- Added map-based segment editor, lap detection, trail difficulty, favorites and segment detail views.
- Added automation rules with condition/action builder, geofences, segment conditions and pace calculation.
- Added gastronomy stop detection, visited POI endpoints and map overlays.
- Added an import hub in the header.
- Added lift candidates, lift segment import and lift statistics controls.
- Added health monitoring imports from Garmin archive data.
- Added browser ZIP uploads for Garmin and Strava archives.

### Fixed

- Location pin state refreshes correctly after tag changes.
- Drag-and-drop map timing issues were fixed.
- Lift segment import now uses the correct map-data identifier.
- Gastronomy and stop detection database constraints were corrected.
- Automation rule ownership checks were added.
- Lift candidate confirmation and rejection update aggregate statistics.
- Body battery, monitoring FIT classification and import buttons were fixed.

---

## 2026-03-04

### Added

- Added an analytics page with training, health, statistics and insights tabs.
- Added a global analytics filter panel with presets, custom ranges and saved filter presets.
- Added new analytics API endpoints.
- Added running dynamics, respiration and RR-interval parsing.
- Added ML-based readiness, anomaly detection, clustering and insights.
- Added dashboard redesign with readiness and compact activity cards.
- Added polygon privacy zones and color settings for privacy zones.
- Added split difficulty editing for climbing activities.
- Added hotfolder imports through the central upload path.
- Added GPS-similarity duplicate detection and a fusion queue.
- Added duplicate review in the import wizard.
- Added Garmin and Strava archive importers for profile, gear, activities and health data.
- Added import job status with logs, progress and module tracking.
- Added document processing, document review and LLM settings UI.
- Added multi-source import conflict strategies and activity enrichment/replacement flows.

### Fixed

- Garmin archive import parsing issues for gear, thresholds, weight and purchase dates were fixed.
- Imported activity title fallback now uses automatic titles when source titles are missing.
- HRV charts and analytics now read the correct source data.
- Yearly overview counts, accepted empty responses and recommendation language were corrected.
- Indoor activities without GPS hide GPS-only sections.
- Privacy-zone wording was standardized.

---

## 2026-03-03

### Added

- Added dashboard widgets, calendar views, climb tables, grouped geo tags and gear document upload/review.
- Added activity-list page memory, right-click actions and reprocessing dialogs.
- Added a reusable color picker with hex input.
- Added tag merge and location sync actions.
- Added lap, split, swim length and climb event tables and endpoints.
- Added custom maps, map markers and activity photos.
- Added heatmap glow, configurable track colors, custom map panels and photo overlays.
- Added multi-select activity actions, bulk export, batch recompute and batch delete.
- Added automatic segment backfill and creating segments from activities.
- Added global sport color settings and a hide-unused-sports option.
- Added support for storing ANT+ device numbers.
- Added rule conversion and manual geofence radius input.
- Added year calendar redesign and navigation.

### Fixed

- Sport filters no longer send subtype filters when only a parent sport is selected.
- Export URL construction no longer duplicates the API prefix.
- Lap tables handle missing indexes safely.
- JSON field names for lap and split responses were corrected.
- Map drag-and-drop and location-pin reset logic were fixed.
- Location tag activities can now be listed.
- Component image limits and supported formats were expanded.
- Map style race conditions and dark-mode filter panel rendering were fixed.
- Sensor labels and hide-unused-sports settings are applied correctly.
- Automation rule deletion, geofence editing and gear preset handling were fixed.
- Bulk ZIP downloads and multi-tab opening behavior were improved.
- Hotfolder settings are persisted.

---

## 2026-03-02

### Added

- Added full single-activity recompute from original files.
- Added filtered recompute-all jobs with selectable scopes.
- Added activity list sorting, date jumping and sortable columns.
- Added full-screen activity maps with synchronized charts.
- Added synchronized chart brush zoom, time/distance axis toggles, hover map markers, temperature charts and min/max annotations.
- Added moving-time calculation from streams with sport-specific thresholds.
- Added extended performance-management chart ranges and clickable activity rows.

### Fixed

- Brush zoom no longer causes browser hangs or missing data points.
- Chart-to-map hover markers use the correct coordinate index.
- Full-screen map initialization waits until the container has dimensions.
- Date-jump cursor construction no longer uses an invalid identifier.
- Activity checkbox events no longer conflict with row navigation.
- Performance-management chart date scanning and full-history recalculation were fixed.

---

## 2026-03-01

First Prototype

### Added

- Added FIT, GPX and TCX activity parsing.
- Added automatic sport-type classification and manual-classification fallback.
- Added source and recording-device detection.
- Added stream data, GPS tracks and sensor recognition.
- Added the initial database, storage and event infrastructure.
- Added file deduplication by SHA-256 hash.
- Added upload, list and activity detail APIs.
- Added initial authentication, refresh, logout and development-auth flows.
- Added performance-management calculations and asynchronous recomputation.
- Added the initial activity detail page, charts, map integration, dashboard and activity list.

### Changed

- API routing was split into public authentication routes and protected application routes.

### Fixed

- Missing initial database columns and performance-management tables were added.
- Initial authentication startup issues were fixed.

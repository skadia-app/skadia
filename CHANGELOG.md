# Changelog

All notable user-facing, administrator-facing, security, operational and API-relevant changes are documented here.

---

## Unreleased

### Added

- Connected programs can import FIT, GPX and TCX recordings in the background and create planned routes from GPX files. Allow changes to activities or routes for that access. The program can request a one-hour token with `prepare_file_upload`, send each file to `POST /api/v1/mcp/files`, check progress and repeat an import without creating duplicates.
- Decide under External agents in the AI settings what each connected program may change. When you edit an access, every area says which changes run right away and which wait for you. Waiting changes, for example deleting or merging tags and applying a rule to older activities, appear at the top with what they do and what stays. You approve or decline them there, and a notification points to them. The history shows what programs changed or wanted to change.
- The assistant shows what triggers a rule and which fields a change affects in your language, and says that a rule changes only the matching activities of a selection. It also says when a rule can change activities that existed before it.
- Connected programs with permission to change equipment can create workshop items, update details and defaults, record maintenance and set up chain rotations. Skadia asks for approval before removing a part or backdating a retirement. When a program updates equipment details, Skadia can point out a known field with an invalid value.
- Workshop approvals mark estimated usage. If the workshop is busy, try the same approval again. If a later move or status change has overtaken a request, decline it and ask the program to submit a new one if needed.
- Connected programs with permission to change equipment can install parts from your storage and swap them for worn ones, for example a new chain and a new tyre in one step. You see what leaves the bike, which maintenance intervals continue and how your recorded activities are counted. Skadia asks for your approval before a swap, for several parts at once and where a place is not clear. Matching limits carry over even if their order differs or only one part states the default warning.
- Connected programs can find lever positions in custom layouts. If the side is unclear, finish the installation in the workshop.
- Ask in chat or from a connected program where a part fits on a bike and its wheels, whether the place is free and which part is there. `workshop_places` answers for a part from storage or for a part type.
- See what a private zone hides while you draw it. The editor shows your trips and leaves out the lines inside the zone under a light gray veil. The gap follows the zone when you move or resize it. Your other active zones are shown too, and you can switch off the trips.
- Connected programs with permission to run free queries can use `describe_sql` to see the tables, columns and types available to their access, with units and usage notes.
- Connected agent programs can change data in the areas you allow for an access: activities, tags and rules, gear, health values and routing profiles. They can for example create a rule, test it and correct it. No access can change anything until you allow it. Deleting, merging, applying a rule to existing activities and rules with sensitive actions always wait for your approval in Skadia. Measured health values are never replaced. A notification tells you when a change waits.
- `PUT /api/v1/agent/accesses/{id}` accepts `write_scopes` together with the `version` from the last answer and returns HTTP 409 `access_changed` if the access was changed since. `GET /api/v1/agent/rights-catalog` lists the areas and changes in `external_write_areas`. `GET /api/v1/agent/operations` returns the change history and the waiting changes, and `POST /api/v1/agent/operations/{id}/approve` and `/decline` decide about one. Keys have no access to these routes.
- Connected programs send a `request_id` with every change, so an unclear call can be repeated without making the change twice. `get_change_status` tells them what became of their changes.
- Account exports include the change history of connected programs. Request contents and previews are excluded.
- See on the map what others may see of your trips. Click Heatmap a second time: only public trips remain, without the parts in your active privacy zones, and a short text says how many trips that is. Trips with a hidden map are left out. Another click returns to your own heatmap. The section, base map and filters stay the same, and changes to privacy zones or visibility show the next time you switch.
- On a narrow screen, base map, layers and view now sit in one row at the bottom of the map. The view is a menu there and also offers the heatmap as others may see it.
- `GET /api/v1/shared-map/tiles/{z}/{x}/{y}` returns your own public trips without the parts in active privacy zones as vector tiles, and `GET /api/v1/shared-map/summary` the number of trips on your map and how many of them are public. Both take the filters of the heatmap and only ever read your own account.
- Ask which parts are free, where a part was mounted, how far it travelled there and what you spent in each currency. Connected programs and chat models with at least medium context and capability can read the workshop. Costs also require document access.
- Gear that was only suggested, for example from an uploaded receipt, is marked as open or declined when the chat assistant or a connected agent program lists or finds your gear. You can still find it there.
- Ask in chat or from a connected agent program for the statistics of your gear and see which entries are whole bikes or shoes and which are parts. `get_gear_stats` counts both, and `find_gear` names the kind of each match, as `gear_list` already does.
- In chat and in connected agent programs, each entry of the service history names the ID of the part, or of the bike for work on the bike itself. `gear_service_events` returns it as `component_id` or `gear_id`.
- Ask in chat or from a connected agent program when maintenance is due and learn whether the date is fixed or an estimate. An estimate names the range of days, and a fixed date next to it stays visible. If days or rides are still missing for an estimate, the answer says how many.
- If nothing matches in a period, connected agent programs and the chat assistant learn the date of the last activity that matches the other filters, or that there is none in any period.
- Connected agent programs and the chat assistant can read several activity statistics in one step, for example distance, ascent and time by month. `aggregate_stats` takes the list `metrics` for this.
- Add activities without GPS directly from the details of a location tag on the map. The list offers the same search, sport filter and selection as the Assignment panel.
- Dictate text instead of typing it. Press Ctrl+Shift+D (Cmd+Shift+D on a Mac) or the microphone at the chat input and at descriptions and notes, and the text appears after each pause in speech. Press the keys again to stop, or hold them to record only while they are down. Esc throws away what is not in the field yet. The recording is recognized on your own server and not stored. Choose the language you speak under Settings → AI & ML; the default is the language of the interface. Dictation needs the `ml` service, and browsers release the microphone only over HTTPS or on `localhost`.
- Administrators choose the model for dictation under Settings → AI & ML: Nano (0.5 GB), Large (2.4 GB, more accurate) or off. Nano is the default, so a server with the `ml` service downloads it once after the update, as soon as somebody signs in. A graphics card set up for the service is used through Vulkan, otherwise the CPU takes over.
- Settings → Keyboard shortcuts lists the shortcuts of Skadia. Change or switch off the one for dictation there. The choice is stored in this browser.
- `GET /api/v1/speech` and `POST /api/v1/speech/prepare` return the state of dictation, and `POST /api/v1/speech/recognize` turns 16 kHz mono PCM audio of up to 40 seconds into text. Only signed-in users can use them, API keys cannot. Administrators read `GET /api/v1/admin/speech` and set `speech.model` to `off`, `nano` or `large`.
- Choose 1920 px as the preview size of photos under Settings, next to 2560 px, 3840 px and Original. The sizes now name the longest side of the image. `PUT /api/v1/settings/enrichment` accepts `1080p` for it and rejects unknown values of `photo_preview_size` with HTTP 400. Existing previews change when you recreate them.
- See measured rain across Europe on the map. Switch on Rain radar for Europe in the layer menu, choose a time from the last 24 hours or play the images, which come every five minutes. Gray areas have no data. Austria, Italy and parts of the Balkans contribute no measurements of their own, so rain can be missing there. Your browser loads the images directly from the European weather services, and only while the map is switched on. Administrators can rename the map or hide it for everybody. The existing rain radar is now called Rain radar for Germany, unless an administrator has renamed it.
- `GET /api/v1/analytics/hrv/today` returns the average HRV of the last seven days and the normal value from the 60 days before. The average is `null` without a night in the last seven days, and the normal value with fewer than seven nights before. `days` lists the seven days with their values, and `limits` the normal range of the device if it sent one.
- `GET /api/v1/analytics/recent-training` returns duration, distance, ascent and descent without lift rides for today and each of the six days before, and for all seven together.
- `GET /api/v1/analytics/year-ridge` returns duration, distance, ascent and descent without lift rides for every year: in total, up to the present day of the year and for each week with activities, with the biggest activities of the week. The first week has days 1 to 7 of the year, and week 52 also takes the days left over.
- `GET /api/v1/summits/collection` returns `first_visit_day`, the local date of the first visit, and `unnamed` for summits whose name is only a stand-in.
- `GET /api/v1/geo/area-map` returns a small map of an area from the imported map data: forest, built-up areas, water, rivers and larger roads as SVG paths, and the names of places and summits with their position. Use `bbox` (up to 3 degrees per side), `width` (up to 2000) and `height` (up to 1000). It returns HTTP 404 `no_map` without map data for the area, and HTTP 503 `area_map_busy` with `Retry-After` while too many maps are being read. Credit OpenStreetMap where the map is shown.
- Readiness shows the recovery reported by your device next to sleep, HRV and training load on the Insights page. It does not change the score.
- `GET /api/v1/analytics/lifetime-stats` returns `lifts_deducted`, which tells for distance, ascent and descent whether the total leaves out lift rides.
- Record a new night in chat by saying when you fell asleep, when you woke up and how long you slept. Until now the assistant could only add to a night that was already stored.
- Draw a segment freehand: choose “Freehand” in the segment editor, hold the mouse button, a pen or a finger and trace the trail. A click still places a single point, and each stroke can be undone in one step. Hold the space bar and drag, or use two fingers, to move the map. This also works for redrawing or extending the course of a segment.
- Redraw a stretch of a finished line in the segment editor: with “Freehand”, start on the drawn line, trace the trail and end on the line again. Only the part in between is replaced, and one step undoes it. Where several parts of the line lie close together, nothing changes until you zoom in or start elsewhere.
- Weather maps are ready in the layer list of the main map: rain radar, rain forecast, satellite image, temperature and wind, from the open data of the Deutscher Wetterdienst. Each map is off until you turn it on, and only then does your browser load it directly from the service. Choose a time or play the times as with other overlays. Notes say what each map shows and where its limits are, for example a coarse model in the mountains or areas without radar data. Administrators can hide the maps for everybody under Admin → Map layers. Existing maps stay as they are, also one that already uses the same key.
- Show current trail closures on the map. Switch on Trail closures in the layer menu to see closed paths and areas in red and other notices in blue-grey. Closures that start within 14 days are dashed and name the day. Click one to read the reason, the period and who published it. Closed climbing rocks are a separate choice. A closure stays visible when the route planner runs its line across it. Administrators can rename the layer or switch it off.
- Ask in chat for places along a route you just planned, such as water or huts. The assistant searches the calculated route directly.
- The route planner warns of trail closures on your route, also when you open a saved route and when the Trail closures layer is off. A strip above the elevation profile names each closure with its period and where it lies on the route, and the closed stretch is marked in red on the map. Select an entry to see the details. Closures that start within 14 days appear paler with their start date. Closures for cycling only are left out on routes that are known not to be rides. If the notices are outdated or the route could not be checked, the strip says so. No warning does not mean that a route is open.
- See the current avalanche danger on the map for Tyrol, South Tyrol, Trentino, Carinthia, Bavaria and Switzerland. Switch on Avalanche danger in the layer menu to colour each region by the highest level in its report. Click a region to read the levels by altitude and time of day, the avalanche problems, the words of the warning service in your language if it offers it, and a link to the official report. A report that has ended is never shown as valid: its region is grey with a question mark for up to 48 hours and then disappears, and the layer menu names the day on which the last report ended. In summer the layer is therefore usually empty. A region without a colour is not a safe one. Skadia asks the services every 15 minutes and says so when an update may be missing. Administrators can change the rhythm or switch off a source under Admin → Scheduled tasks, and rename or hide the layer. Signed-in users can read the reports through `GET /api/v1/geo-notices/avalanche/status`, `GET /api/v1/geo-notices/avalanche/report?region=…` and the vector tiles at `GET /api/v1/geo-notices/avalanche/tiles/{z}/{x}/{y}`. API keys have no access to them.
- The API and the ML service can use database logins of their own that have only the rights they need. In Compose, the container `api-setup` then prepares the database before each start of the API and is the only one with the login of the database owner. Start commands such as `migrate-storage` with `./scripts/compose.sh run --rm api /api`, not in the running container.
- A new installation through `./scripts/setup.sh` starts with its own database logins.
- An update does not change the database logins of an existing installation. To change them, stop the API and the ML service, run `./scripts/setup.sh --database-logins own` and start them again. The command checks the installation and tries the new logins before it changes `.env`; `--database-logins owner` goes back. Until then, the system status and the log at each start say that a service still works as the owner of the database.
- Without Compose, set `API_DATABASE_URL`, `MAPWORK_DATABASE_URL`, `ML_DATABASE_URL` and `SKADIA_ACCOUNT_MODE=strict` for database logins of their own. Run `api setup -check` before the change and `api setup` before each rollout.
- `api setup -check` reports, without changing anything, what keeps the server from using its own logins, with the number of affected rows and the remedy. With such logins, `api setup` warns about the same rows.
- `api setup` prepares the database without starting a server: it applies the migrations and access rules and sets the passwords of the restricted logins where needed. It takes the same environment as the server, can run again and next to running servers, and stops with exit code 1 during maintenance. Without database logins of its own, the server still does all of this when it starts.
- `scripts/backup-restore.sh` saves the database with its roles and restores it on an empty database server. A backup names the versions it needs, and a restore refuses other versions and a database that already has content. It holds no passwords from `.env`; save that file and the uploaded files separately. It does not read archives of the optional archive service.
- `GET /api/v1/activities/latest-tour` returns the newest activity with a track covered outside, with up to 800 points of position, distance and elevation and its totals without lift rides. The track is not cut at privacy zones. Indoor and virtual activities never count as `tour`. If the newest `tour` is older than six days, or there is none, and the newest activity has no track, `tour` is `null` and `activity` describes that activity. Its `pulse` has up to 400 heart rate points, or is `null` if there are too few. Both are `null` without any activity. `lifts_deducted` tells for distance, ascent and descent whether lift rides were left out.
- `POST /api/v1/activities/track-previews` accepts `include_line` for a small track line, with one part per leg outside for multisport activities, and `include_net` for distance, ascent and descent without lift rides. The line is the whole track and is not cut at privacy zones.
- `GET /api/v1/elevation/relief` draws the terrain of an area as a picture with shading, contour lines and a light or dark theme. Use `bbox` (up to 3 degrees per side), `width` (up to 2000), `height` (up to 1000) and `theme`. It returns HTTP 404 `no_relief` if the server has no terrain data for more than half of the area, and HTTP 503 `relief_busy` with `Retry-After` while too many pictures are being drawn. The terrain data must be credited where the picture is shown, see `THIRD_PARTY_NOTICES.md`.
- Skadia loads current trail closures from Digitize the Planet every hour, so that maps can show them. Only notices whose license has been checked are used, and each one names its publisher and license. Notices that the source no longer lists are removed. Administrators can change the rhythm under Admin → Scheduled tasks or switch the task off. Signed-in users can read the notices through `GET /api/v1/geo-notices/status`, `GET /api/v1/geo-notices/{id}` and the vector tiles at `GET /api/v1/geo-notices/tiles/{z}/{x}/{y}`. API keys have no access to them.
- `POST /api/v1/geo-notices/route-closures` returns the trail closures on a route with the affected stretches, their distances and how current the notices are. Send the connected lines of the route with its router, profile and sport. Closures for cycling only are left out when the route is known not to be a ride. The route is not stored. A route can have up to 1,000 km and 100,000 points. One request per second is possible on average, for signed-in users only.
- Compare trips between two points on the map without saving a segment. Add intermediate points, count passages in each direction and sort passages by date, duration or distance. Select a passage to see its track and climb. Timing starts when you leave the first circle and ends when you enter the last. Saved checkpoints still use the previous timing rule for now, so their times may differ. `POST /api/v1/activities/map-search` accepts `passages` searches and returns counts for both directions.
- Find trips that cross the current map view, a circle or a rectangle. Filter the list, see whole-trip totals and preview a track. Open an activity and go back to resume the search. `POST /api/v1/activities/map-search` returns matching trips and their lines. You also find your own trips inside your private zones and trips whose map is hidden from others.
- Start more tools from the menu at a place on the map: compare maps or periods, find trips in the current view, a circle, a rectangle or between two points, and open the summit map in full screen. Right-click the map or hold a finger on it to open the menu.
- Release the remaining recordings from a group while keeping merged recordings with their sources. If all recordings are connected, choose which merge to undo. A merged recording can become a multisport leg when its group contains only the result and its sources. The group is then dissolved and the sources stay hidden. If the group contains independent merges, undo the others first.
- Recording group details and the overview include `separation` with the available action and its targets. `POST /api/v1/recording-groups/{id}/release` requires all displayed `activity_ids` and the proposed `release_ids`. It returns the remaining `group` and `released_ids`, or HTTP 409 `groups_changed` if either list is stale. Dissolving a group containing a merged recording and its source now returns HTTP 409 `group_contains_fusion`.
- Filter a segment leaderboard by period, subtype and e-bike. `GET /api/v1/segments/{id}/leaderboard` accepts the calendar days `from` and `to` and a `sub_type`, with `generic` for activities without one. `GET /api/v1/segments/{id}/versions` lists the available choices in `filters`. The `sub_types` of a sport give all its subtypes in display order. The page offers only choices for which there are times.
- See all your times on a segment in their own tab, with rank, gap to your best time, activity, gear, heart rate and power. Times that cannot be compared, for example on an earlier course, stay in the list without a rank. Sort by time or date and open the activity with one click. `GET /api/v1/segments/{id}/performances` accepts the calendar days `from` and `to` and returns `ranked`, `own_rank`, `own_best_time_s`, `traversal_started_at`, `day`, `is_electric`, `avg_heart_rate` and `avg_power_w` for each time.
- One period and one set of filters now apply to the whole segment page: performance history, your times and the leaderboard. Choose this year, this month, yesterday, today or your own dates, and filter by sport, subtype, e-bike, direction, course and, for your own times, gear. Places are calculated for the chosen period. The selection is part of the address, so you can bookmark or share it.
- Sort the leaderboard of a segment by time or date, see the gap to the best time and load up to 1,000 people. `GET /api/v1/segments/{id}/leaderboard` accepts `sort`, `order` and `limit` and returns `best_time_s`. `GET /api/v1/segments/{id}/performances` accepts `sub_type`, `electric_mode`, `gear_id` (or `none`), `scope` and `leaderboard_equivalence_group_id`, and returns `other_copies` and `filterable`.
- Recording groups now name the recordings that cannot be grouped and link to the multisport activity or merged recording they belong to. `GET /api/v1/fusion-queue/cases` lists each affected `recording_id`, its reason (`multisport_leg` or `fusion_source`) and the related `activity` in `blockers`. The activity is null when unavailable.
- In Recording groups, jump straight to open decisions, sport questions or grouped recordings. The links show the totals and stay visible as you scroll.
- Track either crank arm separately or keep a single crankset record. Replacing one arm preserves the other arm’s and crankset’s mileage. Mark an integrated power meter on the arm or track separate meters and choose which ones to move during a swap. Update all API instances before recording individual arms.
- Track handlebar remotes on either side of a bike or handlebar. Several remotes can share a side with a shifter. Choose which functions each remote controls and change them by date without restarting its mileage or service history. When creating a template from equipment, select matching defaults for the parts in a shared template position or leave the differing defaults out.
- Check an activity rule in chat against the latest 50 recordings or request up to 500. The preview shows how many recordings were selected, how many met the conditions, how many took the fallback branch and how many could not be checked. Examples show the selected actions. This check does not predict actual changes.
- Ask in chat what a saved activity rule would do to up to 500 of the latest matching recordings. The answer counts the recordings the rule would act on and, among them, those where at least one action could run. It lists examples and explains why an action is held back, for example because the tag is already set or you removed it by hand. Nothing is changed. Update all API instances before using it.
- Photo search can index pictures and videos on an AMD or Intel graphics card on Linux. Run `./scripts/setup.sh` with the ML service enabled to choose a card. Setup adds the device group when needed and skips cards that need a group with rootless Podman or rootless Docker. System status shows the card or explains why the CPU took over. If a missing card prevents startup, run `./scripts/setup.sh --quiet` and then `./scripts/compose.sh up -d ml`. Large photo collections now get the next batch sooner.
- Open a GPX file on the map or in Routes to preview tracks, routes, waypoints and file elevations. Save connected stretches as separate planned routes or open one in the planner as an unsaved draft. The planner asks before replacing original sections. After saving a replacement, use Undo and Save as new route to keep the earlier line and elevations separately. The preview stays in the tab and creates no activity. Matching routes are skipped unless you choose to save a copy.
- On narrow maps, the top row of actions folds into a Tools menu. Open GPX follows Planner in both layouts.
- Compare two maps with a movable divider, or view tracks and heatmaps for two years or custom date ranges on the same map. Open Compare from the map toolbar or the Tools menu.
- The map ruler measures distances and bearings across multiple points, along paths or in a straight line. While you place points with a mouse, the total also appears beside the pointer. Explore the elevation profile or close the line to measure perimeter and area. You can pause route planning to measure and keep the result visible as you continue planning.
- Extend either end of a segment along its original activity. Choose where to join the recording and preview the connecting line before applying the change.
- Segment owners can choose a passage from one of their rides, adjust it on the elevation profile and use it as the new course. The original activity stays unchanged. The list is available through `GET /api/v1/segments/{id}/course-activities`.
- Browse your tags in chat, including system tags and restrictions on import conditions. With activity access, the list shows the number of outings for each tag and puts the most used tags first.
- Find automation rules in chat by stored name or ID. See saved warnings separately from current reference checks and check whether a gear rule is still limited to previews.
- Filter activity trends and period comparisons in chat by title, tag, gear or distance. Both periods use the same filters.
- The chat assistant can explain which tags belong to a recording, a multisport leg or another device. Ask about effort, measurements, the recording device or stored weather for one activity.
- Right-click or long-press the main map to copy coordinates, create a location tag without assigning activities, or open the point in an editor. Paste coordinates into the map search to find the point again. The map also shows a distance scale and optional pointer coordinates.
- The Workshop tracks cranksets, bottom brackets and left and right shifters on the bike or on a frame or handlebar. Review conflicts and choose which parts to transfer when replacing an assembly. Adding a missing side keeps the original installation date and mileage.
- On a segment page, owners can redraw a section, trim the course or extend either end on the map. Compare lengths, undo individual steps and save the result as a correction or a change from a chosen day.
- Each segment version shows its distance. Owners and administrators can compare earlier courses with the current one on the segment map and request the lines with `GET /api/v1/segments/{id}/versions?include=geometry`.
- Removing the latest segment version can restore a different course. The confirmation shows both distances and asks before showing a restored course inside a privacy zone.
- Owners can correct a segment course or change it from a chosen day through `PUT /api/v1/segments/{id}/course`. The segment response tells the owner whether this is available. A correction replaces the current course and removes its times until affected rides are checked again. A dated change can keep a shared leaderboard.
- The chat assistant can find activities by their start or destination and tell you where a trip ended, even when the start is unknown. Activity details also show the destination country.
- URL imports now accept gzip-compressed FIT, GPX and TCX files.
- Recording groups list open sport questions separately. Choose a sport, keep each recording’s sport or merge without answering. You can change the group sport later on its detail page.
- Segment pages now include a Versions section showing all versions newest first with their period, surface, difficulty, direction changes, comparability, gaps without a valid version and private notes for owners and administrators. Owners can record that the path changed without editing settings, adjust the start date or note of a version (moving the start adjusts the previous version and recalculates affected rides), and remove the newest version when another precedes it and it was not published from a route; the confirmation lists every restored setting and starts a recalculation for affected rides.
- When editing a segment, you can correct a mistake or choose when a change took effect, whether times stay on one leaderboard and an optional note. A correction keeps the current version. Changing its rules also rechecks rides during that version. For a new version, only rides starting on or after the chosen day are evaluated again. If someone else saves first, the editor reloads the segment, keeps your edits and names those that no longer fit its type. The leaderboard and history include the time of day when the date alone would be ambiguous.
- Recording groups now use the more specific sport when recordings agree. Existing groups are checked automatically after upgrade. A previously stored group sport is cleared unless the recordings confirm a manual choice. New recordings inherit a sport you chose for the group.
- Merging a group without a sport choice uses the primary recording’s sport, even if you leave it out of the merge. The metadata source determines whether the result is virtual. Each original keeps its own virtual status.
- Recording group responses include `sport_question`. API clients can send its `choices` to `POST /api/v1/recording-groups/{id}/keep-sports` to keep different sports. The group sport endpoint ignores `is_virtual`. The fusion queue reports `sport_question_count` separately from the number of cases. `GET /api/v1/recording-groups/overview?sport_question=true` lists only groups with open sport questions.
- You can combine two recording groups for the same trip. Review every recording before you confirm. All recordings stay available and only one counts. The new primary keeps the exclusions from both previous primary recordings, except for the heatmap exclusion of a virtual recording. The API accepts `POST /api/v1/recording-groups/{id}/merge` with `group_id` and the confirmed `activity_ids`.
- On the Geodata page, administrators can see how the current import and the last attempt read the map data of each area and why. If a worker stops unexpectedly while reading in memory, the next attempt for that area uses the database. After a successful import, available memory decides again.
- Geodata shows which areas have not been imported with the current version yet. A new import can add huts, restaurants and shops mapped as buildings.
- Open the leaderboard from a segment or the segment list and choose a sport, period and direction. You can compare all versions or see your own times, including private rides. `GET /api/v1/segments/{id}/versions` now lists sports, public directions and your own counts for each comparison group.
- The segment history shows when the course changed. Your best time, average and trend use only comparable times. Other rides stay visible and are marked in the list. `GET /api/v1/segments/{id}/versions` lists the periods and comparison groups, and `GET /api/v1/segments/{id}/performances` now returns `comparable` for each time.
- Changes to your private zones are applied to your tracks in the background, including zones imported with your account. The job appears in the jobs list and starts again after a server restart. Renaming a zone or changing its color changes nothing for others. Your own map stays the same.
- Connect your own agent program to Skadia. Under External agents in the AI settings you create an access, choose which of your data it may read, and get its key once together with the address and a configuration to copy. The program reads through the Model Context Protocol at `POST /api/v1/mcp` and changes nothing until you allow it. Health data, document text and free queries are off until you turn them on. You can edit an access, give it a new key or end it at any time, also through `/api/v1/agent/accesses`. What a program reads goes to that program and the provider of its model.
- You choose which of your data the chat assistant may read: activities, health, gear, documents, photos, route planning, saved routes and places, tags and rules, and whether it may write its own queries. The switches are in the AI settings, together with the changes it may suggest. The assistant says when something you ask about is switched off. Everything stays readable until you change it; the text of documents stays off unless you turned it on. The API has `GET /api/v1/agent/rights-catalog` and `GET` and `PUT /api/v1/agent/accesses/assistant`.
- You can set your time zone in account settings. It sets the day for the training load of activities without a recorded time zone, for imported sleep and for Readiness, and new schedules of your own use it. A change updates the load in the background. `GET` and `PATCH /api/v1/me` contain the new field `timezone`.
- About Skadia provides project information, searchable third-party license notices and a text download. You can also read the notices at `/licenses` without signing in.
- Map layers can use map services (WMS) and tile servers that count rows from the bottom (TMS) or use quadkeys. The layer form translates addresses copied from other map programs, explains why an address cannot be used and can load a tile to test it.
- Administrators can delete the map layers they created and change everything about them except role and source, for example a wrong address. Before, these layers were protected like the ones Skadia ships.
- Administrators can allow signing in to a mail server without encryption, for example in a home network. It is off by default, and the email settings warn that the password can then be read on the network. Set the encryption to none as well. With Docker Compose, that means `SMTP_TLS=none` in `.env`; the permission itself is `SMTP_ALLOW_UNENCRYPTED_AUTH=true` or the switch in the email settings. Without it, such a mail server counts as not configured.
- A map layer with raster tiles can be limited to the area it covers, so no tiles are requested outside of it, and can use tiles of 512 pixels. The API fields are `tile_size` and `bounds_west`, `bounds_south`, `bounds_east` and `bounds_north`; the four sides are set or cleared together. Exports and imports keep them.
- New map layers can be filled in from templates for official maps of Bavaria: aerial image, topographic map, web map, relief, hiking, cycling and mountain bike routes, protected areas, avalanches, rockfall and landslides. Each template shows its license and brings the required attribution. The form offers the templates for the section the map showed last. Afterwards the layer can be changed like any other.
- The form for a new map layer lists the layers of a map service (WMS or WMTS). Enter the address of the service, search and choose a layer, with WMS also several, and whether to use it as an overlay or a base map, and Skadia fills in name, address, attribution, area and zoom range. The form also shows the terms the provider names. The browser asks the service directly, so the service must allow requests from web pages; otherwise the address of a layer can still be entered by hand.
- The form for a new map layer can load the Editor Layer Index, a public list of aerial images and maps, and offers the entries for the section the map showed last and for the whole world. Each entry shows its source, a link about its license and a warning when the permission of the provider may be for OpenStreetMap only. The browser loads the list, about 7 MB, directly and only on request.
- Skadia can load the tiles of a map layer instead of the browser. This also shows maps from servers that do not allow requests from web pages, that use `http` or that run in the home network. Servers in a private network or with `http`, and every server for a user's own layer, must be listed in the new environment variable `MAP_PROXY_ALLOWED_ENDPOINTS`; every path of a listed server can then be loaded by every signed-in user. The API field is `proxy_through_backend`.
- A map layer that Skadia loads can use a key its server asks for. Enter it in the layer form and name the header that carries it, or write `{secret}` in its place in the address. Skadia stores the key encrypted, sends it only to the server it was entered for and never returns it. The API fields are `auth_header`, `auth_secret` (write only) and `has_secret`. Storing a key needs `ENCRYPTION_KEY`. Exports do not contain keys: an import turns such a layer off until its key is entered again.
- Overlays with a vector style are shown on the main map, your own and those of the installation. They show the areas, lines, points and images of the style; the layer list names what is missing, for example labels, or why a style cannot be shown. Before, such overlays could be saved but were never drawn.
- You can choose the time an overlay of a map service (WMS) shows on the main map, for example a rain radar. A control on the map offers the times the service has at the moment, up to 1,000, with steps back and forward; a slider moves through up to 24 of them around the present or the chosen time, and Skadia can play these one after another. Playing waits for each map to load and stops when the service has none or the page goes to the background. Without a choice the map shows the current state and loads it again every five minutes; when that fails, it keeps the last one, and after ten minutes a note says when it was loaded. A new time replaces the former one when all of it is loaded, or after 15 seconds. A note says when loading takes long or when there is no data for a time in the middle of the map. The form for a new map layer adds `TIME={time}` to the address of a layer with times. Only overlays that the browser loads itself can have a choice of times.
- The main map shows the legend of an overlay from a map service (WMS), if the service offers one. It is in the options of the overlay in the layer list and in the control for its time.
- The layer list of the main map says when a layer you turned on is only visible closer up, for example forests or an overlay with a smallest zoom.
- Map layers have a category such as topography, aerial images, nature or weather. As soon as the layers belong to more than one, the map selection, the choice of the default map and the settings group them by it, and so does the layer list of the main map for the overlays of the installation. The maps shipped with Skadia already form two groups. Templates and entries of the Editor Layer Index bring a category; all other existing layers are listed under “Other” until you choose one. The settings list base maps before overlays, and arrows there change the order of the categories and of the layers within one. The API field is `category`; exports and imports keep it.
- The API has a field `time_mode` for map layers, `wms` for an address with `TIME={time}` and otherwise `none`. A wrong combination returns `422` with `time_mode_mismatch`, `time_requires_direct_overlay` or `invalid_time_placeholder`. The account export and import keep the field.
- An account import keeps the choice to load a map layer through Skadia if its server is listed in `MAP_PROXY_ALLOWED_ENDPOINTS` here. Other layers are imported to be loaded by the browser, or skipped if it cannot load them. A warning names the layers whose server could not be looked up.
- A map requests a tile that Skadia could not deliver in time once more. Before, it stayed empty until the map was moved. The API answers a request for such a tile with `429` or `504` and names the seconds to wait in the header `Retry-After` and the field `retry_after`.
- Activity details show the device timer separately from duration and moving time when the recording provides an exact value. A stopped timer can read zero. An unknown timer stays hidden.
- Garmin imports link all recorded gear to an activity with a single sport, such as a bike and shoes. The item that fits the sport best becomes the main gear, and every item counts the activity once in its usage. Main gear you chose yourself stays.
- Garmin activity imports use the activity type from Garmin Connect to fill in a missing subtype, such as mountain biking, and the electric, indoor and virtual settings, also when you import activities again that you already have. Virtual activities are left out of the heatmap. If the recording and Garmin Connect name different sports or subtypes, the import queue asks which one is right. Existing activities keep their sport unless they have none, and the queue only asks about real contradictions, never about a sport you chose yourself.
- The system status and `/healthz` show routing segments that BRouter cannot read because their format does not match `lookups.dat`. `/healthz` has a new `brouter_segments` entry and then reports `degraded`; each server process checks at most once a minute.
- Strava imports recognise mountain bike and electric bike rides that a recent export lists as plain rides, and take over descriptions. Activities you already have get a missing description, and the commute flag when the import first links them to Strava. A description you clear stays empty from now on.
- You can enter weight, body values, blood pressure and resting heart rate on every page with the plus sign next to the upload button. Enter saves the values. The time is now unless you change it. With a height in your physiological profile you see the BMI as you type.
- The health tab of the analysis starts with the latest value of each measurement from the last 365 days and its day, now also for blood pressure. The HRV chart shows the value of each day next to the seven-day average.
- Every point in `GET /api/v1/analytics/hrv` has the new field `day_rmssd`. The response now also contains days that only have such a value; `rmssd` is `null` there. `GET /api/v1/analytics/health-metrics` contains the daily values as `hrv_day`.
- `POST /api/v1/health/resting-heart-rate` stores a resting heart rate you measured yourself. It counts for the day of `measured_at` in the account time zone and answers `409 Conflict` like the other health entries if it would replace a protected value. These requests now answer `400` for an invalid measurement time instead of using the present time, and for a time in the future or before 1900.
- New sports: softball, ultimate and hybrid racing, plus canicross as a kind of running and skijoring as a kind of cross-country skiing. Canicross does not count for running records. On segments, canicross and skijoring appear in rankings only if the segment allows no other kind of running or cross-country skiing.
- Strava imports recognise more activity types, such as canoe, kayak, surf, sailing, both kinds of nordic skiing and further German names. Garmin and FIT imports recognise ultimate, and Garmin imports canicross, skijoring, badminton and rebreather dives. Activities you already have do not change by themselves. Importing one again adds a missing sport unless you chose one yourself. If it contradicts the stored sport, the import queue asks you.
- Strava imports trim a new activity to the period the export lists if you had trimmed it there and an end differs by more than 30 seconds. Times, distance, elevation and heart rate then come from the trimmed part of the recording. The whole recording is kept, and discarding the edits brings it back. Activities you already have are not trimmed; "Replace everything" gives them the totals of the whole recording if the export lists only a part. If the listed period does not fit the recording, the activity shows the whole recording with its values, and the import result and the import history say so.
- When a Strava export lists the legs of a multisport recording as separate activities, each new leg gets the title, description, commute flag, gear and photos of its own activity, shows the period listed for it, and is linked to it. Before, only the first activity was linked, to the recording as a whole. The next import also links the legs you already have, moves imported photos to them, assigns their gear and adds a missing title and description. Photos you uploaded or assigned yourself stay. If one of these activities is already linked elsewhere in Skadia, only its leg stays without a link, and the import history says so. The first activity decides whether the recording lies in the period you chose for the import.
- When you split an activity on Strava, the import of the export creates its parts again: one activity per entry, each with its own title, description, sport, commute flag, gear, calories and training load. The recording is split where the next entry begins, and a break before it is trimmed off. The parts behave like an activity split by hand; laps and heart rate zones of the device stay with the first one. If an import is interrupted, the next import of the same file completes all parts. Recordings you already have are not split. If you already have only one of the activities, it keeps what it has recorded and its totals, the others are not created, and the import history says that another activity with the same recording is there. If the listed times overlap or do not fit the recording, it is stored as a whole as before. The first entry decides whether the recording lies in the period you chose for the import.
- The route planner can undo and redo the last 20 steps, with two buttons on the map or with Ctrl+Z and Ctrl+Shift+Z (Cmd on a Mac). That covers setting, moving, inserting, deleting and reordering waypoints, drawn segments, the profile, the router, a suggested route and clearing the route. The buttons name the step. Undo works during a calculation too and brings the line back at once, and the steps stay after saving.
- On phones and tablets you can drag the points of a route in the route planner with a finger: waypoints and the points of drawn segments. A tap on the route adds a point there. A long press opens the menu of a waypoint or removes a point of a drawn segment. If a drag is interrupted, for example by a second finger or another window, the point goes back to where it was.
- Activity details of rides show the average power while pedalling below the average power, which counts freewheeling as 0 W. It appears if the recording contains freewheeling.
- The upload menu can cancel files that still wait, one at a time or all at once, including photos and documents. A file that is already being processed finishes and shows its result. After an upload you can clear the finished files from the list; failed ones stay in the list.
- Create a lap course from an activity: choose “Create lap” below its segments and click the finish line on the track. The editor shows every lap it finds on the map and with its time before you save, or says why the spot gives no lap.
- Set the currency of your account in the settings. New purchases, costs and receipts use it. Existing amounts keep their currency, and amounts in different currencies are listed separately instead of being added up.
- More equipment and part types, including power meters, with usage figures that fit the sport, such as days on snow, falls held by a rope or operating hours.
- Mark two similar items as not the same, so that they are no longer suggested as duplicates.
- Routes without a sport can be given one together, from the import result or the route list.
- Sport type conflicts and possible duplicates in the import queue show the activity they are about: title, date, place, key figures such as distance, duration, pace, heart rate or power, and the shape of the track. A conflict also names the sport stored now, and the dialog shows the same summary. The activity opens in a new tab, and the date of the import is labelled as such. `GET /api/v1/import-queue` contains the summary in the new field `activity_summary`.
- You can look at a PDF in the import queue before you choose its type and the gear it belongs to.
- The import queue can be filtered by type, with the number of entries of each, and sorted by the date of the import or of the activity.
- Sport type conflicts in which both sources fit the stored sport are marked in the import queue, and one button closes all of them after a confirmation; the activities keep their sport. In the API these entries have `settled: true` in `GET /api/v1/import-queue`, and `POST /api/v1/import-queue/resolve-settled` closes them and returns their number in `resolved`.
- Imports no longer ask again about a photo you discarded in the import queue. If you upload it to an activity, or an import finds its activity, it is added as usual. Photos you assigned are not asked about again either if Skadia already keeps a nearly identical one. In the API, `GET` and `DELETE /api/v1/import-queue/ignored-photos` count and clear these photos.
- The import queue shows how many photos imports no longer ask about. “Ask again” lets the next import ask about them, after a confirmation.
- A button on the page of the fusion candidates compares all recordings again, as does `POST /api/v1/fusion-queue/rescan`. Dismissed candidates stay dismissed.
- You can take back "No, keep separate" on the page of the recording groups. A message right after the answer offers "Undo" for eight seconds, for the most recent decision. It reopens just the comparisons you dismissed. In the API, `POST /api/v1/fusion-candidates/restore` opens a dismissed pair again.
- The page of a recording group shows whether its primary recording was chosen automatically or by you, or is the result of a fusion. "Choose automatically" hands your choice back, and the primary recording then follows the members of the group again. In the API, send `{"automatic": true}` to `PATCH /api/v1/recording-groups/{id}/primary`.
- Fusion candidates can be grouped without merging them. If one of the two already belongs to a group of recordings, the other joins it. Statistics then count only the primary recording, and both stay as they are. The new endpoint is `POST /api/v1/recording-groups` with `activity_ids`.
- Equipment keeps a complete history. Parts can be mounted, swapped, transferred, stored and retired, also with a past date, and distance, moving time, elevation and other usage are counted for the time a part was really mounted. Corrections and cancelled entries stay traceable.
- The new equipment overview shows bikes, shoes, skis and other gear with their condition, what is due, and your stock of parts. Each item has one page for parts, maintenance, costs, history and documents.
- Plan maintenance by distance, time, elevation, uses or date, record work and measurements, and see when something will be due. Due work appears on the overview and in the calendar.
- Rotate several chains or other parts on one bike. The number of speeds decides whether a chain fits; an unknown number is asked once.
- Record purchases, services and refunds with receipts, split a receipt across parts, and compare costs per distance or hour between parts, items and periods.
- A finished background job can now show a browser notification while Skadia is out of view. Turn it on under Settings → AI & ML → Notifications; it counts for this browser and account, needs HTTPS or localhost and is not available in browsers that cannot show it, as on most phones.
- Templates describe which parts belong to a kind of bike or other gear. Use the supplied ones, change them or create your own, together with your own part types.
- The page of an activity and its edit dialog show the tags of its other recordings and of its parts with a dashed border. On the page, a tag leads to the recording that has it, where you can remove it. In the API, `GET` and `PATCH /api/v1/activities/{id}` have the new field `group_tags`.
- The import of a Garmin export leaves out activities you deleted in Skadia, including single legs of a multisport activity, and tells you how many. Untick “Skip deleted activities” before the start to create them again, or send `"include_deleted": true` in the options of `POST /api/v1/import/garmin/start`. API clients that expect deleted activities to come back need this option now. Activities deleted before this update, or by an older server while an update is running, are generally not recognized.
- The Komoot import and the import of a Strava export leave out activities and planned Komoot routes you deleted in Skadia, and tell you how many. Deleted tours do not count as new after signing in to Komoot. Photos and videos of a deleted Strava activity are added to another activity if they fit its time. The others are left out, and the result names how many. If you add a deleted recording again in another way, for example by uploading its file, the next import normally recognizes it and completes it as usual.
- To create deleted activities and planned routes again, untick “Skip deleted activities” before the start of the Komoot or Strava import, or send `"include_deleted": true` in the options of `POST /api/v1/import/komoot/start` and `POST /api/v1/import/strava/start`. API clients that expect deleted activities or planned routes to come back need this option now. A single deleted part does not always come back: several Strava activities that share one recording are only created again once all of its parts are deleted, and a leg of an older multisport tour from Komoot may need a date range that includes the tour. Activities and planned routes deleted before this update, or by an older server while an update is running, are generally not recognized. Planned routes of a Strava export are not covered.
- For this, Skadia remembers which recordings and planned Komoot routes you delete. It keeps the checksum of the file, the activity or tour IDs at Garmin, Strava and Komoot and when the recording began and ended, but no name, place or measured value. Uploading single files works as before. The entries are not part of a data export and disappear with the account.
- Skadia can import activities from your own Garmin Connect account. Connect it with a key that you create at Garmin, choose which of the missing activities you want, and Skadia imports them. It offers your whole history unless you name a later start. From then on it looks for new ones every 15 minutes, every hour, every 6 hours, once a day or only on request. Activities that you deleted or left out do not come back, and those you already have stay as they are. Activities whose import failed are tried again. You are notified when the first import is done, when your key is about to expire and when Garmin no longer accepts it. You find it under Workshop > Imports > Garmin, above the import of an export archive, and in Settings > Import. The page shows how many activities of your Garmin account are in Skadia, what is still missing, and why an import failed. API clients use the routes below `/api/v1/import/garmin/connection`, which need a signed-in browser session, not an API key. Skadia stores the Garmin key encrypted, so `ENCRYPTION_KEY` has to be set. The import of a Garmin export also leaves out the activities you did not want.
- Your connected Garmin account also brings your health data: daily values such as steps, calories, resting heart rate, stress and Body Battery, your sleep, HRV, weight and fitness age, and the curves of heart rate, Body Battery and oxygen saturation over the day. Skadia reads the whole history, newest days first, and then keeps fetching new values, even before you have chosen which activities to import. Choose this when you connect, or switch each kind on and off in Settings > Import, where you also see how far back it has been read. Connections from before this update start with everything off; one button switches it all on. Switching off or disconnecting deletes no values. Training readiness, blood pressure, Garmin’s training load, partial sleep scores and gear still come only from a Garmin export archive. Garmin hands out heart rate curves only for about the last four months; older ones come from the archive too. For oxygen saturation, only single measurements are taken over, no hourly means.

### Changed

- Use Run now in Administration or the Workshop to run a task once while its schedule stays off. A request made during a recurring run queues one follow-up, subject to the usual minimum interval. Switching off cancels a waiting request. If a one-off has already started, you cannot run it again while its schedule is off, even after a failure, skip or cancellation. Tasks switched off by the server or their source remain unavailable.
- Your Garmin, Strava and Komoot imports in the list of jobs at the top lead to their page: a running one to its progress, also if you started it in another browser, a finished one to the import history.
- The import history shows the title of the imported activity and when it began, instead of a number. Photos and other additions also name their kind. Failed recordings show when they began, as long as the file could be read. Entries that failed before this update keep their number. API clients find `activity_title`, `started_at` and `timezone` in the entries of `GET /api/v1/imports`.
- Connected programs can read up to 2,000 rows and 400,000 characters per free query. Results stop at a complete row and indicate whether more rows are available. The chat assistant keeps its 100-row limit. Both report when a row exceeds the 16 MiB read limit.
- Gear that was only suggested is marked as taken from documents in results for the chat assistant and connected agent programs, like other text from documents.
- Connected agent programs learn at the start what an outing, a leg and a recording are, which values include lifts and which period counts if a question names none.
- When a connected agent program or the chat assistant lists your equipment, each entry says whether it is whole gear or a part, such as a chain that was added as equipment of its own. Both are counted separately.
- Connected agent programs and the chat assistant get each date once, as YYYY-MM-DD, and durations, speed and pace also as numbers with the unit in the field name, such as `duration_s`, `speed_kmh` and `pace_s_per_km`. A recording without a known duration no longer shows up with 0 minutes.
- When you create a location tag from the map menu, Skadia now suggests existing tags within 200 m instead of 60 m. Dragging a pin still asks to merge only within 60 m.
- The chat input shows more of your message: it starts with three lines, grows with the text and allows 4,000 characters instead of 2,000.
- The `Permissions-Policy` header lets Skadia's own pages use the microphone. If your reverse proxy sets this header itself, allow `microphone=(self)` there, or dictation stays blocked.
- The heatmap is easier to read when you zoom out. The dark edge around the lines is narrower and takes on the color of the heatmap, so that it hides less of the map. Routes you use often still stand out with a bright core, and single trips stay as visible as before. Close up, nothing changes.
- The dashboard shows your latest trip on a map with its elevation profile, next to your readiness, HRV and weight. Mountain trips also show the terrain. If your newest activity has no GPS, you see its heart rate instead. Below are your training of the last seven days, your recent activities, everything that waits for you, and your year compared with the last one. Switch between duration, distance, ascent and descent for all of them at once. Point at a curve to read its values. Distance, ascent and descent leave out confirmed lift rides.
- See all your years as mountain ranges on the dashboard, one behind the other, with the present year in front. Each range shows the duration, distance, ascent or descent of the weeks. Choose a week with the pointer, a finger or the arrow keys to compare up to three years and to open their biggest trips. Below are the summits you reached for the first time this year and your biggest trips around this date in earlier years.
- If `ENCRYPTION_KEY` is not set, the Komoot login and the settings for language models say so in your language and explain what the administrator has to add. Before, they showed an English message of the server. In the API, the answer has the code `encryption_not_configured`.
- The control for the time of a map overlay says when some images could not be loaded or when the overlay has no data in the middle of the view, so that an empty map is not taken for one without rain.
- You see your own trips in full on the map again. Private zones no longer cut gaps into your heatmap, your tracks and Terra Incognita, and trips that lie entirely in a zone appear there, too. What lies in your private zones stays hidden from others. “Hide map” also applies to others only. The upgrade adds the missing parts for all existing trips, and Terra Incognita is computed again when you open it. If another database session is changing the stored lines, an activity or an account at that moment and does not finish, Skadia keeps everything as it was and does not start until that session has ended.
- Save a route planned in chat with only a name and a sport. The assistant gives every route a short label, such as K47, so that you can tell several suggestions apart. The confirmation shows the label with the sport, distance, routing profile, waypoints and how long the preview stays valid. The saved route keeps the calculated line, stops, climb and descent. If a route cannot be saved, for example because it has more than 2,000 points, is longer than 200 km or has a stop beside the path, the assistant says so when it plans the route. Saving a route from chat now needs access to both routes and route planning. After the update, plan a route again if you had not saved it yet.
- Deleting several activities at once asks what should happen to the originals if the selection contains a merged or multisport activity, as for a single one. `DELETE /api/v1/activities` accepts the optional field `sources` for this: with `delete`, the originals are deleted too, otherwise they are kept. Before, it always deleted the parts of multisport activities and the originals of older merges. If another change is using one of the activities, it now answers HTTP 409 `fusion_busy` instead of 500.
- `api import` works with the rights of the account it imports into.
- Asked what the documents of a piece of equipment add up to, the chat assistant now adds only the amounts saved with the documents, per currency. A saved 0 stays 0, and a number from the document text no longer replaces a missing amount. Documents without an amount or a known currency are counted separately, and the total is marked as partial. A document without a processing status no longer makes the request fail. With a small model context, the totals are shown for all currencies or for none.
- Activities are now fused within a recording group only. Group separate recordings first. A group offers fusing while at least two of its recordings are not yet part of a fusion. The fusion page ignores `?ids=` and explains how to fuse within a group. Earlier fusions without a group stay as they are and can still be undone. API clients must send `group_id` to `POST /api/v1/fusion-merge`; a request without it gets `400` with the code `fusion_group_required`, a source outside that group `400` with `fusion_source_not_member`, and a recording named twice `400`. Recordings in `GET /api/v1/recording-groups/overview` and `GET /api/v1/fusion-queue/cases` now report `fusion_source_count`.
- Segment leaderboards give each person one place, for their fastest time that others may see, and show how many people take part. If more than a hundred people are ahead of you, your own place follows at the end of the list. Dates are the day the ride began, where it began. `GET /api/v1/segments/{id}/leaderboard` adds `participant_count` and `local_date` to each row, `sub_type` is the current subtype of the activity, and `personal_rank` and `is_personal_best` are set only on the viewer’s own times.
- The leaderboard of a segment is now a tab on its page instead of a window. Links to a tab can be shared.
- The segment page starts with your place, best time and gap to first place. Exports and editing moved into two menus, and on a phone everything follows in one column.
- Activities and the lists of best times give each person one place on a segment, the same place as on its leaderboard. For every segment time an activity shows how it stands among your own times, private ones included, and how far it is from the best time of everyone. Your place is added when that time is your entry among the first ten, for example “Place 3 of 14 people”. A time that others cannot see and that is faster than the best time shows a negative gap and no place. “Global top 10” lists one row for each ranking, leaves out rankings in which you are the only person and loads when you open it. Both lists name the sport and direction of a ranking, and its period if it belongs to an earlier course. Places follow a change of an activity at once. `GET /api/v1/activities/{id}/segments` adds `own_best_time_s`, `course` and `segment_hidden` and no longer returns `rank_overall`. The new `GET /api/v1/activities/{id}/segments/comparison` returns `place`, `participant_count` and `best_time_s` for the times of your own activity. `GET /api/v1/segment-prs` and `GET /api/v1/segment-prs/global-top` add `leaderboard_sport_type`, `own_best_time_s` and `course`. The second also adds `participant_count`, and `athlete_count` now carries the same number.
- The chat assistant no longer reads the ranks stored with segment times in its free database queries. They are no longer kept up to date.
- Recording groups explain when one track follows only part of another and show how much of that track it covers. Small positive values that round to zero now read “less than 1%”.
- Photo search now runs faster on the CPU. Existing photos need no reindexing. ONNX Runtime product telemetry is disabled before model initialization. Administrators can check the image and text models separately in System status. The ML service downloads about 3.2 GB of model files once and resumes interrupted downloads. After all ML containers have switched, you can remove `hf_cache/hub/models--google--siglip2-so400m-patch14-384` under the ML data directory (default `data/ml`) if you no longer need the previous version. The ML service needs more RAM than before: in a test, up to 5.9 GB with both models loaded instead of 4.4 GB, and up to 6.6 GB while indexing a 4K video. Raise a memory limit you set for its container. Old `ML_TORCH_*` settings have no effect.
- Startup no longer rebuilds segment eligibility data. Lift imports are faster and the database needs substantially less space for segments.
- **Before upgrading, stop all processes running the old version.** The migration removes two tables they require. Restart any recalculation interrupted by the upgrade.
- Recalculation now includes activities with an unknown sport on general segments. GPS segments from account imports can match immediately. Account imports reject versions with invalid sport rules and keep the segment. An unreadable rule excludes only the affected version.
- Checkpoint course exports omit `source_eligibility_source_hash`. Health and readiness responses omit `maintenance`.
- The storage settings and dashboard show how many earlier file versions to keep and where the setting comes from. Automatic cleanup is paused even for “Keep none”. Existing archives stay in storage. Stop all previous server processes, importers and maintenance jobs before upgrading.
- The storage dashboard API adds `keep_versions_setting` and returns `keep_versions: null` for an unknown choice. An unreadable `LIBRARY_KEEP_VERSIONS_FILE` now keeps the field locked and prevents fallback to `LIBRARY_KEEP_VERSIONS`.
- Compose now passes `LIBRARY_KEEP_VERSIONS` and `LIBRARY_KEEP_VERSIONS_FILE` to the API. Nonempty values in `.env` that Compose previously ignored now override the saved choice and lock the field. Check them before upgrading.
- When a database operation fails, API responses and background jobs show a fixed error message and the server log contains the details.
- On phones, the question about when a segment changed opens at the bottom of the screen and adjusts to the on-screen keyboard.
- Segment revision records now contain the length and checksum of each course. Earlier records keep their original format. Privacy zone confirmation expires when the current course changes, even for private segments or when publishing a route again.
- New and imported segments need a course longer than 40 m with at least two distinct points and at most 100,000 points. The editor and file import explain invalid courses, including files with only one track point. Lap courses still have stricter limits.
- Importing a corrected segment keeps the first version open to earlier rides even when the original version has been retired.
- The chat assistant now shows distance and climbing without lift rides unless you keep them in your totals. It also shows recorded values when the difference reaches 100 m of distance or 1 m of elevation. Distance filters, sorting, records and duration still include lifts.
- The import settings now explain when Skadia suggests two recordings as the same trip and when it groups them automatically. Notifications and background jobs use the same terms as the Recording groups page, and the notification no longer shows a count.
- New FIT recordings can fill empty profile fields however you import them. New recordings and Garmin or Strava exports no longer raise a maximum heart rate already in your profile. Weight, heart rate and power thresholds come only from the last 12 months. Birth year uses your age at the time of recording. Account imports use the newest recording available for each missing value after importing the export profile. Deselecting that profile also skips values from recordings.
- Before you change a tag location in chat, the confirmation shows how many recordings are directly linked, the proposed changes and what an external weather service may receive. Removing the location is shown separately.
- Setting a tag location in chat now refreshes daylight and weather for eligible linked activities, just as editing the tag in the app does. Saving the same location again also refreshes them.
- The chat assistant asks you to confirm a location change or removal for a tag linked to activities, even when automatic confirmation is on. If the first activity is linked while the request is open, ask again to review the change.
- Reading map data can take less time during both imports and updates. Existing areas do not need to be imported again.
- The first map import can finish faster once the source file has been read. This also applies after you remove all map data. Updates and additional areas use the same process as before.
- Map imports can run faster and use less temporary database space when the file fits in memory. The in-memory mode accounts for container limits and database buffers, reserves 2 GiB and sets a hard limit on the importer’s data allocations. If it runs out of memory, the import retries once using database storage. Cancelling the job stops either mode.
- When a map feature is tagged as both a road and a ferry, importing both categories keeps the ferry.
- On a segment page you choose one sport and one direction for your rides and the trend, and each choice shows how many times you have. Directions are called uphill and downhill if the segment has such an elevation profile, otherwise course direction and opposite direction. If your times cannot be loaded, the page says so and offers to try again.
- The direction of a segment time now refers to the course as it is today, also for rides from before the segment was reversed. In the API this applies to `is_reverse`, as a filter and in the answers, of `GET /api/v1/segments/{id}/leaderboard`, `GET /api/v1/segments/{id}/performances`, `GET /api/v1/activities/{id}/segments` and the lists of personal and overall best times. The history of an activity on a segment keeps the direction on the version it names. `performances` also returns `leaderboard_sport_type`, and the segments of an activity return `segment_type`.
- Reversing a segment switches its elevation profile between uphill and downhill, and the dialog says so beforehand. Lifts and flat or mixed segments keep theirs. Segments reversed before this update are not changed: if uphill and downhill are the wrong way round there, change the elevation profile by hand. After reversing or saving a segment, its times and lists reload at once.
- Training and lifetime statistics (year progression, rolling year progression, training volume, zone distribution, personal records, lifetime stats, Eddington numbers, sport, country and distance distributions, yearly overview and streaks) now read from a single account-bound database snapshot per response. Existing visibility rules, filters, response shapes and API-key scopes are unchanged; gear-name distributions stay on their existing path. When the database fails, these routes answer `500` with a fixed message. Before, most of them returned the text of the database error.
- Before startup and `api import`, Skadia looks for older and newer files in the library folder or on S3. In each bucket it checks activities and health data, media and documents, and other files separately. It warns if some files are missing.
- After the update, Skadia will not start if it cannot find any of the older files. This happens if the library folder is not mounted, a bucket setting is wrong or missing, you switched storage without moving any files, or only recent uploads are in the new bucket. Check the mount and bucket settings. For a move between local storage and S3, follow the commands in the message. If uploads went to two buckets, combine their contents before switching back. Use `SKADIA_ALLOW_STORAGE_MISMATCH=true` only for confirmed loss or an intentional split. The write buckets must still be reachable.
- `api migrate-storage` checks the S3 buckets and any files registered at the destination before entering maintenance mode or copying files. It also checks on `-dry-run`. An empty destination is allowed. The override cannot bypass the bucket check. Both `-workers` and `-batch-size` must be at least 1.
- While `SKADIA_ALLOW_STORAGE_MISMATCH=true`, scheduled and manual storage checks report missing files and keep their records, even after more files have been uploaded.
- The changes the assistant may suggest are grouped by the data they belong to. A change that needs data the assistant may not read is locked, and your selection is kept. The settings can also be saved if a function that is already turned on is not available at the moment.
- Lift detection runs faster on long, steady stretches, especially when no lift is present.
- Statistics load faster for accounts with many merged recordings and soon after a large import.
- Permanently removing a deleted account takes far less time if it has many activities, and deleting a single activity is faster too.
- The heatmap and the tracks on the map load much faster in places you visit often. Lines are smooth instead of jagged, stay sharp when you zoom in further, and far fewer small recordings disappear when you zoom out.
- The setting for hiding teleportation gaps now applies to every map with a heatmap, including the full-screen map, lift review and the segment editor. The settings also name the 2 km limit for the map.
- Changes to the opacity and color of the heatmap and tracks appear immediately, without loading the map data again.
- The minimum gap length for hiding teleportation gaps counts real metres on the map, as it already does for activities. In Central Europe, the default of 2 km hid gaps from about 1.3 km on before, and 300 m hid gaps from about 200 m on. Such gaps are connected with a straight line again. Set a lower value if you want to keep hiding them. Gaps of more than 2 km are not connected, even if the filter is off, because recordings are split there when they are saved. For very old heatmap data, administrators can run `scripts/cleanup_heatmap_teleport.sql`.
- `POST /api/v1/admin/backfill-heatmap` returns the number of activities in `processed`. Before, it was the number of points. It now also removes the lines of virtual activities and of activities without GPS.
- The map overlays for nature, noise, traffic and urban areas are only served to signed-in users, like the other tiles of Skadia. `GET /api/v1/coverage/info` and `GET /api/v1/coverage/tiles/{layer}/{z}/{x}/{y}.png` answer `401` without a session and `403` to API keys.
- Lists of your saved routes, route details and the GPX download of a route are read from one consistent account-bound snapshot. Their response fields, sort orders, filters and API-key scopes are unchanged.
- Health lists, the health overview, the health context of an activity and the analyses of HRV, sleep, weight and health metrics are each read from one consistent account-bound snapshot. Their response fields, date ranges and API-key scopes are unchanged. A failed analysis answers with a fixed text, and its cause is in the server log. The read access is granted on the health tables themselves, not on their time partitions. The update stops without changes and says what to do if a health table has row security settings, row rules or grants that affect this access, or if a health table that had no row security yet already has row rules or grants for other database roles.
- Notification lists and unread counts now use account-bound database permissions. Job streams keep their personal unread count separate for each account, share the count across its open tabs, and keep other accounts' updates when one count fails.
- Running-form baselines and trends now use an account-bound database snapshot. Standard recording visibility, metric calculations, date filters and API-key scopes are unchanged.
- Workout lists and details read templates, steps and linked activities from one consistent account-bound snapshot. Their response fields and API-key restrictions are unchanged.
- Lift candidates and effective lift settings are read in one account-bound snapshot. Reading default settings no longer creates a settings row. Optional lift labels require a matching own effort and a visible segment.
- A new privacy zone also covers segments you have already published or shared. When you add, enlarge, move, switch on or import a zone, your segments in the added area become private. Skadia names them after saving and in a notification, and the segment list has a filter for them. On the page of each segment you can share it again or keep it private. Deleting a zone does not show a segment again.
- `POST` and `PUT /api/v1/privacy-zones` name the segments that became private in `hidden_segments`. Your own segments contain `zone_hidden_at` while a zone keeps them private, and `GET /api/v1/segments?zone_hidden=true` lists them.
- Your time on a segment counts for others only if the part you rode lies outside your privacy zones. Otherwise it is missing from leaderboards, records, counts and place observations of others. Each recording of a ride counts by its own GPS points. You still see it, with your personal ranks. This follows when you change a zone or the GPS points of an activity.
- After you save a privacy zone that covers more than before, a background job checks your times against it. Until it is done, usually within minutes, others see none of your times on segments. After the update, the same job applies the zones you already have to your existing times and segments: segments in a zone become private unless you chose to show them despite the zone, and a notification says how many.
- Skadia asks for a confirmation when a segment that others will see lies in one of your active privacy zones: when you create, share or publish it, and when you change its course or restore an earlier version. The course and checkpoints of the segment itself count, no matter which activity they came from. The confirmation holds for one request. Without it the API returns `409` with the code `segment_publish_privacy_confirmation_required`; the field that confirms is `privacy_zone_confirmed` everywhere, and `source_activity_publish_confirmed` still works for creating and publishing.
- Privacy zones now also cover your places and areas. When you add, enlarge, move, switch on or import a zone, your public and shared places and areas that lie in the newly covered part or reach into it become private. Skadia names them after you save a zone, a notification says how many, and the list of places and areas has a filter for your private ones. The upgrade does the same once for the zones you already have. You can show each of them again; deleting a zone does not do that.
- Skadia asks for a confirmation when you create a public or shared place or area in one of your active privacy zones, show one there to more people or change its shape. Without it the API returns `409` with the code `segment_publish_privacy_confirmation_required`; the field that confirms is `privacy_zone_confirmed`, as for segments.
- `POST` and `PUT /api/v1/privacy-zones` also name the places and areas that became private, in `hidden_places` and `hidden_regions`. `GET /api/v1/target-places` and `GET /api/v1/target-regions` list only your own with `owner=me`.
- Only the owner of a place or area decides who sees it and which shape it has; a role on it no longer includes this, also if it was given before. Places and areas of organizations are not affected.
- Only the owner can show a segment to more people or change its course. Administrators can still withdraw a segment, edit its details and manage lifts from map data.
- Administrators can correct surface and difficulty of the segments of others, but no longer their type, sports or direction, and cannot create a new version by editing them. The dialog does not let them reverse the direction there either. `PUT /api/v1/segments/{id}` then answers `403` with `segment_settings_owner_only`.
- `PUT /api/v1/segments/{id}` requires the edit `state` from the segment or versions response for changes to settings or visibility and for any `version_change`. A stale state returns `409 segment_changed`. The answer is either `correction` or `changed_since` with `valid_from_day` (1900-01-01 or later), `time_zone`, `comparable` and an optional `note` of up to 500 characters. The former `new_version` is rejected. Editors receive `current_version_valid_from_at` on the segment. The `409 segment_change_kind_required` response includes changes, state, current start, read-only status and `comparable_default`. A start outside the allowed period returns `422 segment_version_start_invalid` with a reason. The response names a started recalculation in `recalculation_run_id`. The endpoint is limited to about 30 requests per minute and user. Beyond that it responds with `429`, the code `rate_limited` and `Retry-After`.
- `GET /api/v1/segments/{id}/versions` now includes each version’s surface, SAC scale, MTB scale, difficulty color, `comparable_with_previous` and `reversed`, plus `note` for owners and administrators only, and `removal` for the owner on the newest version (`changed` settings or `blocked_reason: "from_route"`). `PATCH /api/v1/segments/{id}/versions/{version}` lets the owner update a version’s start day (`valid_from_day` and `time_zone`) and `note`, adjusts the previous version’s end, checks privacy zones when the course differs and recalculates the affected period. `DELETE /api/v1/segments/{id}/versions/{version}` lets the owner remove the newest version, restores the previous version’s settings, supersedes active efforts on the removed version, updates ranks and recalculates affected rides. Both require `state` (`409 segment_changed` if stale) and share the rate limit of `PUT /api/v1/segments/{id}`. `PATCH` rejects invalid starts with `422 segment_version_start_invalid` (including `not_before_end`). `DELETE` rejects non-removable versions with `422 segment_version_not_removable` (`only_version`, `not_newest` or `from_route`). New ratings, reports and `scope=version` leaderboards for retired versions return `404`. Route publications cannot continue a retired version’s leaderboard. Collection entries and governance bindings now reject a supplied segment version if it is retired, missing or belongs to another segment.
- Choosing another type while editing a segment no longer changes whether it counts in both directions.
- New segments and checkpoint courses are private until you choose another visibility. Before, they were public unless a checkpoint course came from an activity. `POST /api/v1/segments` without `visibility` now creates a private segment as well. Existing segments keep their visibility.
- The segment list shows the segments you have ridden and your own ones, also before the first ride. Before, a new segment disappeared from the list until you turned on “Show all”. If you create a segment from the list and its type is hidden, the list turns on that type or checkpoint courses and keeps your other filters. Lifts imported from map data do not count as your own. `GET /api/v1/segments` has the new parameter `ridden_or_own`; `completed_only` works as before.
- Drawing a segment is reworked. The line runs straight from one point you place to the next, and what is already drawn does not change when you go on. Points can be dragged at any time, inserted by clicking the line, deleted and moved with the arrow keys, and every step can be undone and redone. The number of points and the length are shown from the first point on. “Done”, Enter, Escape or a double-click ends drawing, and a line can be continued afterwards. A line has at most 2,000 points.
- The segment editor shows drawn lines, selected sections and checkpoints in red. Lines have a white border, so that they stand out on every base map, on roads and on the heatmap. Every second lap, the former course and an extension from an activity are black. Start and finish of a drawn line and of a checkpoint course carry a letter.
- While the heatmap is on, the segment editor offers its color next to the switch, also on a phone. It is the same color as on the other maps.
- The surroundings data of the route planner (forest, water, noise, traffic and others) takes about a twentieth of the disk space. Existing files stay readable and shrink when their area is built again. Earlier versions cannot read the new files: with several API processes, update all of them before map data is rebuilt, and if you go back, build the surroundings data again.
- The amenities overlay of the map no longer shows gates, bollards and other barriers, which makes its tiles smaller. Restart the `martin` service after the update so that it reads its new configuration.
- The segment editor can be used on phones. The map fills the width, name and details open as a sheet from below, and saving stays in view; with the phone on its side, the tools are beside the map. Buttons, points and the slider are large enough for a finger, and a double tap while drawing or placing checkpoints neither zooms nor places a second point. If the name or the sharing scope is missing, saving opens the details at that field.
- Lap courses give lap times. A lap counts from one pass of the start of the line to the next if the way in between is about as long as the course, so a detour that comes by again is no lap. A stop within 30 m of the finish is left out of the lap time when you stay at one place for at least a minute, or when the recording pauses there for at least 20 seconds. While the position jumps about, a stop is only left out after 3 minutes, or after 10 if it jumps far. A lap course can only be saved with a length of at least 150 m. Before, activities got no times on a lap course. Start a recalculation on the page of a lap course you already have to time earlier activities. Riding direction is no setting of lap courses any more.
- `POST /api/v1/segments/lap-preview` returns the lap course that starts at a point of your activity, with the laps and times it gives this activity. Without a lap, `reason` says why.
- The segment list shows lap courses without a choice of types. Before, you had to turn them on in the filter.
- A segment cannot be changed to a lap course later, nor a lap course to another type. `PUT /api/v1/segments/{id}` then answers `422` with `segment_type_change_unsupported`, as do publishing a route as a new version and going back to an earlier version when they would change it, and `finish_lat` and `finish_lng` in `segment_type_meta` are no longer read or stored.
- When you cut a segment out of an activity, the buttons for resetting are named “Reset selection” and “Reset everything”, and the hint at the elevation profile describes what works there. Resetting also shows the whole profile again, and the profile follows the width of the window. Two fingers no longer zoom it, which had no way back.
- BRouter is updated to 1.7.11 with a new segment format. After the update Skadia replaces the routing segments of your areas on its own, by download or build as configured, also for areas without automatic updates. BRouter cannot calculate routes through a region until its segment is replaced, so allow for a gap while they load. The new scheduled task “Replace unreadable routing segments” shows the progress and repeats failed replacements daily. Other geodata is not rebuilt.
- Routing segments outside your areas are not replaced: the update moves them away, and BRouter has no routes there until you add an area or run `scripts/brouter-download-segments.sh` again. This affects segments you downloaded with the script or copied by hand.
- The replaced routing segments and `lookups.dat` are kept for 30 days in case you go back to the previous version: as `rollback-10` in the segments directory and `lookups.dat.rollback-10` in the profiles directory. While a segment of an area cannot be replaced, the old `lookups.dat` stays longer. The kept segments need as much disk space again as the old ones. Without enough space Skadia replaces as many as fit; to free space, delete `rollback-10` if you do not want to go back. Going back means restoring both by hand.
- `lookups.dat` now belongs to the BRouter version: every start of the Compose stack replaces the file in the profiles directory when it differs from the shipped one, so your own changes to it do not last. If you run BRouter without the `brouter-profile-init` service, update the router image and `lookups.dat` together. BRouter profiles in the profiles directory stay as they are. A custom profile that asks for a tag or value the new `lookups.dat` no longer has fails with every route. For ways these are the tag `indoor` and, among others, the values `cycleway=cyclestreet`, `cycleway=street`, `bicycle=opposite`, `oneway:bicycle=opposite` and `highway=byway`, `crossing`, `driveway`, `mini_roundabout`, `turning_loop` and `unsurfaced`; for nodes, among others, `traffic_calming=speed_bump` and `highway` values of ways such as `track`, `path`, `service` and `residential`. The included profiles work unchanged.
- BRouter now applies the `JAVA_OPTS` of its Compose service, which earlier versions ignored. The service therefore gets 512 MB of heap instead of 128 MB, and the limit of 300 seconds per route is set there explicitly. A Compose file of your own that sets `JAVA_OPTS` needs `-DmaxRunningTime=300` in it, or routes stop after 60 seconds.
- When Strava and the recording name different sports, for example because the device was set to cycling on a hike, the activity gets the sport from Strava. This also applies to activities you import again, even if a rule set their sport, unless you choose to ignore existing ones. The import queue still asks which sport is right. Until you answer, the activity follows a sport you change on Strava; imports from other sources leave it alone. A sport you chose yourself is neither changed nor questioned.
- Strava, Komoot and Garmin imports only ask about a sport when it contradicts the recording. A missing subtype, such as mountain biking, the electric, indoor and virtual settings, or a precise sport instead of a general one, such as tennis instead of training, are filled in without a question. If a Komoot tour contradicts the recording, the recorded sport stays until you answer.
- The route planner shows the names of waypoints on the map.
- A recording in a group can become a multisport leg once it leaves the group. For a merged recording, Skadia can dissolve its group in the same step. A multisport leg cannot join a recording group. The dialogs explain this. After dissolving a group, recordings count separately unless they are sources of a merge. Before, one recording could belong to two activities at once. Importing an export that still contains such a recording keeps it as part of the multisport activity and reports it. `POST /api/v1/activities/group` rejects a recording from a group without a merge with `409` and `activity_in_recording_group`. `POST /api/v1/recording-groups/{id}/members` rejects a multisport leg with `409` and `multisport_leg`.
- The dialog for saving a new route no longer asks for a routing profile. Skadia stores the profile the route was planned with, also that of BRouter, and opens the route with it; the choice in the dialog did not change the line. BRouter routes saved earlier open with the BRouter profile that matches the stored one.
- A route in the route planner can be saved once its line and its elevations have loaded. Before, only the line counted, so a route could be saved without the elevations of a segment. Updating the elevations of an old route waits as well.
- The panel of the route planner names the saved route you are changing, and its button then says “Update” instead of “Save”.
- Closing the route planner asks first if the route has unsaved changes, and the browser warns you when you reload the page or close the tab. Before, the route was gone.
- The server time zone in the setting `tasks.timezone` must be a named zone such as `Europe/Berlin`. The value `localtime` now means UTC.
- Training load counts for the day on which an activity started in its own time zone, no longer for the day in the account time zone. Activities without a recorded time zone still use the account time zone. The load also uses the resting heart rate of that day and ignores a resting heart rate of zero. Training load curves are recalculated when the server starts, so some values can move by one day. The load stored for an activity keeps the resting heart rate it was calculated with, also a zero, until the activity is recalculated.
- Your own base maps now appear in every map, not only on the main map, and can be chosen as the default map in the settings. Each map picker marks them as your own.
- The main map and route planner now remember the last map view in the signed-in account instead of shared browser storage. The new session-only `GET` and `PUT /api/v1/settings/map-viewport` read or replace that account’s view; API keys cannot access it.
- In running, walking, hiking and other sports on foot, the power of a foot pod now takes precedence over the power of the watch everywhere: average, maximum and normalized power, laps, charts, power records, power curve, intervals, segments, exports of recordings that Skadia generates, and training load. Before, only the training load used it, and a run with power from the foot pod alone had no power records and no power chart. The watch counts if the foot pod covers less than half of the recording and the watch covers more. In other sports the power meter of the device keeps precedence in the same way, and a second sensor steps in when it has no power or stops early. A background job recalculates existing activities after the update. `GET /api/v1/activities/{id}/streams` returns the power that applies in `power_w`; `values=stored` still returns the power of the device.
- The lap table shows power for sports on foot as well.
- When you merge recordings and choose one of them as the source of the power, its foot pod is taken over too, and the merged file holds no foot pod power of another recording. Maximum and normalized power of a merged activity come from the merged points like its average. Existing merges have to be undone and merged again for that.
- The API accepts a new or changed map layer address only with at most one server list `{switch:a,b,c}` of up to 20 names, no other placeholder in the host name and no user name or password. It answers `422` with a code for each of these cases instead of `invalid_url`. Stored addresses stay as they are. An account import skips map layers whose address contains a user name or password.
- The API checks a new or changed map layer as a whole, for layers of the installation and your own alike. Zoom limits that would be swapped together with the stored ones return `422 invalid_zoom_range`, a cleared address `422 url_source_kind_mismatch`, and wrong value types a code for their field instead of being ignored or answered with `400`. An address that is sent back unchanged is not checked again. For your own layers, a new one sent with `"enabled": false` is stored switched off, and an empty role or kind of source is refused instead of read as the default. A style address of your own layer returns `invalid_style_url` instead of `invalid_url`, and a change of an address that another request has changed meanwhile returns `412 stale`. An account import skips map layers that break these rules and names the field.
- For a raster layer with an `http` address or a private IP address, the API now answers `422 proxy_required` instead of `https_required` or `private_address_blocked`, unless Skadia loads its tiles. `GET /api/v1/map-layers` leaves out the address of layers that Skadia loads.
- The API reports `is_system` as `true` only for map layers shipped with Skadia, no longer for those an administrator created. A new layer cannot have a key that starts with `user-` (`422 reserved_key`).
- A new or changed map layer address may no longer lead to a multicast, broadcast, site-local or further metadata address; it is refused with `422 private_address_blocked` like other internal addresses, and an account import skips such layers.
- Webhooks and map layers refuse the names of all containers of an installation, now also `nats-box`, `brouter-profile-init` and `traefik-acme`, and for map layers `ollama`, `proxy` and `tiles`. The names of their containers such as `skadia-martin-1` and other names of the local machine are refused as well. An entry with such a name in `WEBHOOK_ALLOWED_ENDPOINTS` or `LLM_ALLOWED_ENDPOINTS` now stops the API at startup; `ollama` stays valid for LLM endpoints.
- Importing monitoring data from a Garmin export shows its progress and adds one entry per archive to the import history instead of one per file. Workouts, courses and segments keep their own entries.
- `GET /api/v1/activities/{id}/track-summary` now returns `404 Not Found` instead of `403 Forbidden` for another account's activity, matching an unknown activity. These responses use `Cache-Control: no-store`, and requests for another account's activity no longer produce a warning log. Successful responses and their conditional caching are unchanged.
- Dependency inventories are now available as a download from the Third-party inventory workflow or through the local generator. Generated lists are no longer checked into the repository.
- Upgrades no longer stop because unrelated database roles belong to `pg_read_all_data` or `pg_write_all_data`. After the upgrade, non-owner roles without `BYPASSRLS` are subject to row-level security and may not see every enrichment error. API requests remain limited to the requesting account.
- Import responses omit internal details. Media upload results omit `filename`. Import jobs omit `source_path` and `user_id`. Import queue items omit `user_id`, `storage_backend`, `storage_path` and internal `metadata` entries. The upload warning `time_overlap:<id>` is now `time_overlap` with the activity in `overlap_activity_id`.
- Every day has one HRV value, and calendar, readiness, insights and chat assistant all use it: a value you confirmed, else the mean of the night, else a single reading. Seven-day averages are shown apart from it. Readiness scores can change. An activity only shows HRV readings taken before it started.
- If a weight or blood pressure entry would replace a protected value, `POST /api/v1/health/weight` and `POST /api/v1/health/blood-pressure` answer `409 Conflict`. Repeat the request with `"override": true` to replace the value. The chat assistant asks before it replaces one. `source_type` in weight requests is ignored. `POST /api/v1/import/health-data` keeps answering `200` and lists values it did not store in `not_stored`.
- `GET /api/v1/health/hrv` returns every reading, also those without RMSSD, and a separate entry for each seven-day average. That average moved from `rmssd_ms` to `weekly_avg_ms`. The new fields `calendar_date`, `series_kind` and `is_day_value` tell the entries apart.
- `GET /api/v1/activities/{id}/health-context` leaves out `hrv_measured_at` if only the day of the HRV value is known. This also applies to values that you entered without a time. Before, the field named a time at which nothing was measured.
- Every page and the chat assistant show the same sleep duration: the time asleep without the time awake, and for nights without sleep stages the time from falling asleep to waking. Nights without a duration or score no longer lower the averages of the chat assistant. `GET /api/v1/health/sleep` and `GET /api/v1/health/overview` contain the new field `sleep_seconds`.
- If Garmin names two different nights for the same day, the one from the newer state of your Garmin data counts, even if it is shorter. Before, the longer one always stayed. A night whose times you confirmed still stays.
- Weights of which Garmin knows only the day are stored at noon of that day. Those that earlier imports stored at midnight move there with the next import or fetch, and duplicates of the same measurement disappear. A weight or blood pressure that you confirmed stays, and the import of a Garmin export no longer reports it as not saved.
- Health lists such as `GET /api/v1/health/weight` contain the whole present day of your account if the request has no `to`. Before, they ended at the second of the request.
- The chat assistant no longer stores health values for a day in the future or before 1900.
- One date range applies to all charts of the health tab. Charts without data take one line, sleep is shown as hours and minutes, and days are written in your language.
- Daily health summaries have the new fields `resting_heart_rate_7d_avg` and `resting_heart_rate_origin`. On days without a measured resting heart rate, the training load uses the seven-day average before the value of the profile.
- The training load follows your resting heart rate. If the value of a day changes, today included, Skadia recalculates the activities of that day, whether it comes from you, a device, your Garmin account or an export archive. Before, they kept the load from the earlier value.
- Visibility and sharing of a segment can be changed without a new version, so it keeps its leaderboard. This also works for checkpoint courses. `PUT /api/v1/segments/{id}` accepts `visibility` and `access_scope_id` on their own, and values that equal the stored ones no longer count as a change.
- Looking up the paths and roads of an area, for example for the surface of an activity, needs less disk access. This applies to regions you import from now on, because the import stores neighbouring ways together.
- Best efforts in activity details load much faster in accounts with many activities, most of all for activities without best efforts (#361).
- An open Skadia page causes much less database work while no jobs run. The server checks every 5 seconds with one query for all open pages whether jobs changed, and reads and sends only what did. Every open page still receives the complete state once a minute.
- Malformed equipment and component IDs in API paths return `404 Not Found`, like unknown ones. Rate-limited endpoints consistently report the error code `too_many_requests`.
- Merging equipment shows a preview first: what moves, what is combined and what stands in the way. `POST /api/v1/gear/{id}/merge` now requires the `digest` returned by `POST /api/v1/gear/{id}/merge/preview`.
- Equipment imports report every item, part and assignment they could not match with certainty, with the original text, instead of guessing. Same-named items stay separate, parts are offered for review, and importing the same export again creates no duplicates.
- Imports recognise more part types and accept exports with missing columns. Shoes, helmets and other gear recorded next to a bike are offered for the activity, and an activity whose recording already has a bike does not get a second one.
- The import history shows why a file was skipped, for example because it is already present, disabled on the device or outside the selected period. Before, every skipped file was called a duplicate.
- FIT files that add nothing count as skipped in the import history: a course or segment that is already present, a segment that is disabled on the device, and a sensor file or workout without usable data. The response to such an upload contains `skip_reason`.
- The dialog for a sport type conflict shows each source once, as a card you select. The third card keeps the current sport and names it. Before you apply a sport, you can switch electric assist, indoor and virtual on or off if they fit the sport. The import queue calls the matching button “Keep current” instead of “Discard”.
- The search for possible duplicates (fusion candidates) compares only new and changed recordings with those of the same time instead of all of them after every import, deletion or change. Changes during a run no longer repeat the whole search, and an interrupted run continues where it stopped. The first search after the update compares all recordings once. Saving the import settings compares only the pairs that a changed overlap threshold or time window concerns.
- The jobs menu shows whether the search for fusion candidates compares all recordings or only new and changed ones, and counts the compared pairs.
- Requests that add a member to a group of recordings, change its primary recording, dissolve it or undo a merge answer with `409` and the code `fusion_busy` while another fusion runs, as a merge does. An activity that was merged into another one and therefore cannot join is answered with `400` as before, now with the code `fusion_source`.
- “Recording groups” shows one card per decision and one per existing group. Compare routes, start times, overlap, distance and elevation gain before you group recordings or keep them separate. You can load all groups in batches of 50. Fuse recordings from their group card. Dissolving a group asks for confirmation. The activity list and import page show the exact number of open decisions.
- The API accepts the displayed members as optional `activity_ids` on `POST /api/v1/recording-groups/{id}/members`. If membership changed, the request returns `409 groups_changed` and leaves the group unchanged. `GET /api/v1/fusion-queue/cases` returns decisions and their total, and `GET /api/v1/recording-groups/overview` returns pages of groups with recording previews. Both the cases route and `GET /api/v1/fusion-queue` accept `trigger=debounced` to wait for uploads to settle before starting a comparison.
- Existing equipment is converted to the new history automatically after the upgrade. Everything recorded so far is kept; what the old records leave open, such as an unknown mounting date, is marked and can be clarified later. Dates follow the time zone of your account. Until an account is converted, its previous pages stay in use.
- Deleting an item in a converted account keeps its parts in stock instead of deleting them.
- Administrators can stop further accounts from being converted with `WORKSHOP_AUTO_TAKEOVER=false`. Accounts already converted stay converted.
- Skadia now reads only encrypted values bound to their setting, account or destination. Before converting older values, back up the database and keys. If any server cannot read bound values, stop all API processes before the conversion. Use a compatible revision such as `d80cdfd79c` with all original keys. In System → Encryption, check that all values are readable and use the current key.
- If you skipped conversion, restore the pre-upgrade backup separately and convert it there. Versions that cannot read bound values need the pre-conversion backup or newly entered credentials. They cannot send mail from a converted queue.
- Set `ENCRYPTION_KEY` to the current key used for conversion. Skadia stops at startup if only the former per-service variables are set. To keep additional keys for reading, list them in `ENCRYPTION_KEY_PREVIOUS`, separated by commas. Both settings also support files (`ENCRYPTION_KEY_FILE` and `ENCRYPTION_KEY_PREVIOUS_FILE`).
- Changing the encryption key no longer means entering all passwords and API keys again. Set the new key as `ENCRYPTION_KEY`, move the earlier one to `ENCRYPTION_KEY_PREVIOUS` and restart Skadia. After startup, Skadia converts readable values to the new key in the background. Under “System”, the new section “Encryption” shows when an earlier key is no longer needed and which values cannot be read. A new encryption key does not help if passwords or API keys have leaked; renew those at the provider. Keep earlier keys with your backups, because older backups can only be read with them. If several servers run, first add the new key to `ENCRYPTION_KEY_PREVIOUS` on all of them.
- `scripts/setup.sh` and `scripts/init-garage.sh` stop without changing anything if `.env` defines a password or key in a form they do not read, for example with `export` or a space before it. Before, they took it for missing and generated a new one that replaced it.
- `scripts/setup.sh` creates only `ENCRYPTION_KEY` for new installations instead of four separate keys. For an existing installation without it, the script takes over the key that Skadia already uses, also if it comes from a file, and leaves the older variables unchanged. If it cannot tell which key is in use, it leaves the choice to you. Older keys you have removed are not created again.
- Without `READONLY_DATABASE_URL`, most tools of the chat assistant that read your data say that they are not available, and so do the changes that need such a read first: creating and editing rules, switching them on or off, applying a rule to earlier activities, and tagging or assigning gear to several activities at once. Deleting a rule needs the read too when the rule names tags, gear or other targets. The gear overview and the list of routing profiles keep answering. Installations started with Docker Compose have this access set and see no change; for an API started directly, set `READONLY_DATABASE_URL` as shown in `.env.example`.
- The database column `tags.activity_count` is no longer maintained and no longer part of the data export. Skadia calculates the number from the assignments. If you read the column in your own queries, count the rows in `activity_tags` instead.
- On every run that sets up a public domain with HTTPS, also with `--quiet`, `scripts/setup.sh` points out that making Skadia reachable from the internet is not recommended at this stage and refers to `SECURITY.md`. The other modes print nothing new.
- The API sends `Cache-Control: no-store` by default, including for JSON responses and exports.
- The API sends gear documents, route photos and import previews with `Cache-Control: no-store`. Activity photos, tag covers and other files of yours carry `private, no-cache` and an `ETag` that names one version of the file, so a browser asks before it reuses its stored copy; they carry no `Last-Modified`.
- An activity analysed without routing tiles now gets its shares of forest and protected area when the surroundings data of its region is installed. The shares are measured under the points of the track and can differ from those taken from routing tiles, which take the value of a whole way for each stretch. A share stays unknown, `null` in `GET /api/v1/activities/{id}/track-summary` and for the chat assistant, when a surface-detection analysis cannot measure it because the surroundings data does not cover every point of the track or no way lies along it. A run with both surface and difficulty detection switched off leaves previously stored measurements unchanged. An explicit surface re-evaluation enables detection for that run. Activities analysed earlier get their shares when they are analysed again. With several API processes the result depends on the surroundings data of the process that runs the analysis: a process without it stores no share, which also replaces one measured before.

### Removed

- The setting “Heatmap sampling interval” is gone from the map settings. It had no effect on the map. `GET /api/v1/settings/heatmap` no longer returns `sampling_interval_m`, and `PUT /api/v1/settings/heatmap` ignores it.
- Skadia no longer stores single heatmap points next to the lines. No map showed them. The tile source `heatmap_points` is gone; the heatmap looks the same as before. The upgrade deletes the stored points and frees their disk space. If another database session, such as a running backup, is still using the stored points, Skadia keeps them and does not start until that session has ended.
- The four notification switches under Settings → AI & ML had no effect and are gone.
- `POST /api/v1/admin/backfill-heatmap-points` is gone. It did the same as `POST /api/v1/admin/backfill-heatmap`, which stays.
- The chat assistant no longer offers a search for lakes, rivers, water and forests as route targets. It never found any. Give coordinates or a named place instead.
- The route suggestion dialog no longer shows the switch “Prefer Terra Incognita”. It had no effect on the suggestions. `POST /api/v1/routes/suggest` ignores `prefer_unknown`; a request that still sends it gets the same suggestions as before.
- The environment variable `SKADIA_WRITE_COVERAGE_TO_DB` no longer has an effect. Map imports do not write landscape values such as forest share, noise or traffic into `osm_ways` any more; routing tiles take them from the coverage files as before. The seven columns stay in the table for now and are no longer read.
- The standalone OSM import script has been removed. Use the map data import in the administration area to update regions.
- `GET` and `PUT /api/v1/chat/preferences` are gone. `GET` and `PUT /api/v1/agent/accesses/assistant` replace them. Account exports contain `agent_accesses.json` instead of `chat_user_preferences.json`; an import still reads the old file, but only for an account without saved assistant rights.
- The ML service settings no longer show switches for nightly jobs. The switches had no effect because Skadia has no scheduler for these jobs. `GET /api/v1/admin/settings/ml` and `PUT /api/v1/admin/settings/ml/{key}` are gone with them.
- The ML service no longer includes the time series models and their internal endpoints under `/ml/forecast`, which no part of Skadia used. `GET /ml/models` no longer returns `tsfm`. Readiness, change points, clustering and photo search are unchanged.
- `GET /api/v1/health/monitoring` no longer returns `body_battery_delta`. Garmin sensor files do not contain the change of the Body Battery; the import had stored a different value under this name. The upgrade deletes the stored values, and account exports no longer contain them.
- `POST /api/v1/segments/{id}/versions/revisions/{revision_id}/rollback` is gone. It reset a segment and all its versions to an earlier state, and no page of Skadia used it.
- `PATCH /api/v1/segments/{id}/versions/{version_id}/validity` and `PATCH /api/v1/segments/{id}/versions/{version_id}/geometry` are gone. No page of Skadia used them.
- `GET /api/v1/target-collections` no longer takes `bbox`, and collections no longer contain `bounds`. No page of Skadia used either. Stop all older API processes before the upgrade: they still need the stored values.

### Fixed

- Uploaded and imported photos without a named activity now find it by the same rules. A trip that was under way when the photo was taken comes first, otherwise one at most five minutes before or after the photo. Before, an import could pick the next trip because its start was closer, and an upload asked about a photo taken a minute before the start.
- If a photo has a location, Skadia compares it with the track. Within 500 metres it decides between several trips, and more than 10 kilometres away Skadia asks you instead of assigning the photo. Virtual and indoor activities are not compared.
- Several recordings of the same trip no longer lead to a question. The photo goes to the main recording of a group, to the result of a merge, or to the leg of a multisport activity in which it was taken. Photos of two nearly equal recordings without a group all go to the same one.
- Photos without a time zone are read in the time zone of the trip they belong to, also while Skadia looks for the trip. In the hour that clocks show twice in autumn, the time closer to the trip counts.
- A photo without a time zone that you upload to one recording of a group is read in the time zone of the trip, as when you answer a question with it. Before, a recording without a time zone of its own led to the time zone of your account.
- The import queue shows which activities a photo may belong to, with date and time in the time zone of the activity, and always offers the search below. Before, the suggestions of new questions did not appear. Older questions show them too: merged recordings appear as their result, and deleted activities are left out. In the answer of `GET /api/v1/import-queue`, each entry of `ambiguous_candidates` also has a `timezone`.
- If you pick an activity for a photo in the import queue and then change the search text, the activity is no longer selected. Before, the photo still went to the activity you had picked first.
- Skadia asks only once about a photo it cannot assign, no matter how often you upload or import it. As soon as the photo is on an activity, the question disappears from the import queue and its file is removed. Before, a photo uploaded twice waited twice, and a question stayed open although the photo had been added. Existing surplus questions are closed when their photo comes again or you answer one of them, also if Skadia keeps a nearly identical photo instead.
- Uploading a photo you discarded in the import queue asks about it again. Imports still do not, now for every photo you discard, also those you uploaded and those without a capture time.
- A photo in the import queue whose file is missing gets it back when you upload or import the photo again, and can then be assigned.
- Questions about uploaded and imported photos follow the same rules and always have a thumbnail if the photo is large. `POST /api/v1/upload/media` now also returns the `queue_type` `image_no_match`, for a photo with a time but without a matching activity. `image_ambiguous` always comes with suggestions.
- If the original of a photo is missing from the storage, uploading or importing the same photo again restores it with its thumbnail and preview. Before, the photo counted as already present and stayed without a file. If you edited the original in the library folder, the same photo becomes the original again and your edited file is archived. If the storage cannot be reached, you get an error, and nothing is replaced or deleted.
- If a photo in the import queue was assigned or discarded in another window, answering or discarding it there says so and updates the list. The API returns HTTP 409 with the code `photo_question_closed` instead of HTTP 500 for an answer. It now also does so when a question that was answered or closed is to be discarded or opened again.
- An upload you cancel no longer stays in progress in the import history.
- After you choose a place in the search on a map, the keys belong to the map again. In the segment editor you can hold the space bar and drag to move the map while drawing freehand; before, the search field kept the space bar and a line was drawn.
- The lists of routes and segments keep the entries already shown if loading more fails while you scroll. A note with a button to try again appears at the end of the list, and scrolling then loads on. Before, an error page replaced the whole list.
- Scrolling to the end of the list of activities, routes or segments no longer discards a refresh that is running in the background. The next entries load once it is done.
- With endless scrolling, the list of activities no longer reports the rows of the previous search as all activities of the new one while that is still loading.
- The activities list says when a page you jump to or a refresh in the background could not be loaded, and offers to try again. Before, nothing happened.
- If the activities list gets shorter than the page you are on, for example after deleting, it goes back to the last page with activities instead of showing an empty table.
- Without a network connection, the lists of activities, routes and segments say that they could not be loaded and load when the connection is back. Before, the activities list kept saying that it is loading, and the routes list could look empty.
- When an installation date is unknown, the full mounting history, the evidence for the part, the exchange record and the approval all show recorded usage as a minimum. A period entirely within the records can still be exact.
- A workshop change confirmed in chat is saved together with its result. If saving fails, the change rolls back too.
- The rolling year comparison and the sport picker in its full-screen view count activities on the local day they began. On accounts without workshop history, activity rules use the local recording day to check the last day of gear use.
- For accounts with many activities, Skadia finds out faster which recordings belong to the same trip.
- Opening an old gear link in the workshop now leads to the current part even if the gear was converted to a part and later merged with another one.
- New summits appear in the summit collection as soon as an import or a new evaluation of an activity is finished. The list could keep its old entries for some minutes.
- A saved polygon zone keeps its stored pin when you switch on the offset pin or change the outline, as long as the pin lies inside. Before, it moved to the center of the zone.
- If the offset pin of a private zone lies outside the zone, saving puts it back to the center, as the editor says. Before, the pin stayed outside.
- The map in the editors for private zones and location tags shows changes to a zone right away, also while map tiles are still loading.
- When you ask the chat assistant or a connected agent program for commutes, lists, places, segments and selections now decide by the same rule as the statistics which activities are commutes. Activities you tagged as a commute by hand were missing from them.
- The commute filter of the activity list and its totals finds the same commutes as the statistics: by the flag or the tag, also at a part of a multisport activity or at another device. Activities you tagged as a commute by hand were missing. Each activity in the list of the API now has its own commute flag, which was always false. The chat assistant and connected agent programs also name them as commutes when you do not ask for commutes.
- Times on segments in answers of the chat assistant and of connected agent programs have the local date on which the activity began, like the list of activities and the segment page. Rides late in the evening or early in the morning could show the day before or after. A period, such as the last seven days, also selects them by this date.
- The chat assistant and connected agent programs also use the local date of the activity when they search your tracks, visited places, terrain or activities by name. Until now they had the date in UTC or only the time of the start. A visit on New Year’s Eve or New Year’s Day now counts for the right year. Places of a multisport activity or a recording group have the date on which the whole outing began, unless you ask for the places of one recording.
- Dates the chat assistant writes as 2026-12-06 appear in the date format of your language. Code and links stay as they are.
- Connected agent programs and the chat assistant can read all maintenance tasks that belong to a bike itself. If it had more than two, the answer named an offset for the rest, and the next request with it was rejected.
- In chat and in connected agent programs, maintenance and service work that you entered with a date only shows exactly that day. Until now it could appear one day earlier, depending on the time zone of your workshop.
- The Assignment panel on the map no longer shows an empty list when loading fails, and offers to try again. “Select all” applies to the visible activities and keeps a selection hidden by a filter. Activities that left the list are no longer assigned along with others.
- Route suggestions can use your current planner settings. A custom profile with the same name as a built-in one now works as selected. When you accept a suggestion and extend the route, the new section uses the same profile and difficulty limits. `POST /api/v1/routes/suggest` accepts `profile_id` for a saved profile or `profile_config` together with its base `profile`. Each suggestion includes the settings used.
- Saved routes keep their settings when you reopen or edit them, even if you changed or deleted the profile. Renaming a route keeps its original profile. If the planner does not recognize it, you can see which profile it will use when you recalculate.
- Bike routes may use one-way streets against the direction without a detour where this is allowed for bikes.
- The route planner uses trails that are released for bikes even if the way is otherwise closed or private. Before, a route made a detour around them.
- Bike routes no longer lead along ways where cycling is prohibited as if they were open. Where walking is allowed, a route can include a short stretch to push the bike. Where it is not, the way is closed. The same goes for main roads closed to bikes, unless they have a sidewalk or are released for walkers.
- Hiking routes stay off ways that are closed to walkers, and use ways that are released for them even if the way is otherwise closed or private.
- Routes can use a trunk road where it is explicitly released for bikes or for walkers. One-way trunk roads stay closed to bikes, and motorways to everyone.
- A route point placed on a via ferrata stays there if your limit allows its grade. Points no longer land on ways the profile must not use.
- In rare cases, the route planner missed the best route, for example when a short way led over a hill. It now looks again without a limit.
- Save an adjusted routing profile without having to pick its sport again.
- Maintenance that is less than a day overdue names the time in hours or minutes. Before, the notice said “Overdue by 0 days”.
- “Recreate previews” replaces existing thumbnails and previews. Before, it skipped every photo that already had one, so a new preview size had no effect on them, and it ignored the chosen size. Previews of videos show a frame from the middle, as after an import. The job reports an error if a photo fails.
- `POST /api/v1/admin/storage/backfill-thumbnails` now finds imported photos without a thumbnail.
- Photo lists name the newest thumbnail in `thumb_file_id` if a photo has several.
- Deleting an activity while its thumbnails or previews are being recreated no longer leaves some of them behind.
- JPEG, PNG, WebP and TIFF photos that the camera stored on their side, as phones do for upright pictures, get upright thumbnails and previews. This also applies to photos on routes and covers of tags. Images made earlier stay as they are until you recreate them.
- Thumbnails and previews of pictures with transparent areas have a white instead of a black background, and small videos and HEIC, JXL or AVIF images are no longer enlarged.
- The preview size “Original” shows the photo itself. Before, it made a copy of 2048 pixels. Formats that browsers cannot show, such as HEIC, get a preview of up to 3840 pixels.
- Replacing a photo with a better version no longer keeps showing the preview of the old one if the new photo needs none.
- When you ask the chat assistant for photos of a subject, it lists the closest matches and asks you to check them, because it cannot see the photos. Before, it could say that there were none although the search had found some.
- Photos you upload on the page of an activity keep the time and place from the picture, also HEIC photos, and appear on the map. Before, both were lost. If the picture has no place, Skadia takes it from the track of the activity, when the photo was taken within a minute of a recorded point or during a pause in one spot. Parts you trimmed off are not used.
- Photos whose camera stored no time zone get the right time: the time zone of the activity counts when you upload them on its page, import them from Strava or Komoot or assign them in the import queue, also if they already wait there. Before, the time zone of the server counted. While Skadia still looks for the activity of a photo, the time zone of your account counts.
- Importing a photo again fills in a missing time and place for the activity the photo is on. Photos from Strava and Komoot no longer name the track as the source of a place that does not come from it.
- The photo view says when you placed a photo on the map by hand. Before, it named the track as the source.
- The dashboard compares your average HRV of the last seven days with the 60 days before. It used to compare the seven days with themselves.
- Readiness recovers on its own when the last calculation is more than two days old. Opening it now starts a new calculation; before, it stayed unavailable until new health data or an activity arrived.
- Lists, statistics and the calendar show the right totals as soon as you confirm, reject or restore a lift ride, and a new title appears everywhere at once. When an import ends, the new activities and its open questions show up without reloading the page.
- A request in chat that you do not answer in time ends as expired. On a busy server it could end with an unknown outcome.
- If the database fails while tags are checked before merging, Skadia reports an error instead of a conflict with a rule.
- Saving a health value in chat and checking a rule at the same time no longer hold each other up when few database connections are free.
- If the database connection breaks for a moment just as a change from the chat is saved, the work that follows still runs, for example updating gear mileage or the weather of a tagged place.
- When you set the main gear of activities in chat, the confirmation says that any previous main gear is replaced.
- A trip recorded on several devices now counts once in the heatmap and Tracks. The map uses the primary recording when available, so stretches recorded only by another device may be missing. Find trips, passage comparisons and Terra Incognita still use every allowed recording. A multisport activity no longer counts twice either, once as a whole and once through its legs. Map filters apply to the trip, including tags on any recording. Search results also match the sport of the recording that crosses the selected area.
- A ride may deviate from the line of a segment by 30 m at every latitude. The limit used to shrink with the distance from the equator, to about 20 m in the Alps, so rides with less exact GPS were missing. Recalculate a segment to find earlier rides.
- A ride no longer counts for a segment if it leaves out a long straight part, for example the straight road back of a loop. Times already found stay until the segment is recalculated or the activity is processed again.
- Importing a segment no longer skips it because of an existing one that passes the same points but takes a different way between them.
- Accepting a suggested route also switches the route planner to its routing profile, for example Mountain bike. Further legs are planned to match and the route is saved with the right profile. Undo brings the previous profile back.
- The credits at the edge of the map stay readable in dark mode.
- On a phone, the activities page is no longer wider than the screen. The search, filters and page size wrap, and the table scrolls sideways, so all its columns can be reached.
- Clicking a segment on the map no longer opens its page while you plan a route or choose a point for a marker or place.
- Importing a long segment no longer takes up to minutes when other long segments lie nearby. The check whether you already have the same segment now rules out most of them right away. Which segments count as the same has not changed.
- Imports find the segments of long recordings again. The search for segments near a recording could take minutes when a long segment lay on it, and gave up. It now takes a fraction of a second. Recalculate the segment or process the activity again to get missing times. A recalculation also skips activities that only cross a segment or reach one end.
- Importing a multisport recording again no longer leaves an unfinished multisport activity behind when you had deleted the activity but kept its legs. The recording is left out then, because an import cannot put the kept legs back together. You can delete an unfinished one from an earlier import.
- The activity list now says when it is loading, when loading failed, when there are no activities yet and when no activity matches the filters. A failed next page is no longer requested over and over; load it again with the button.
- Lift candidates that cannot be loaded are now reported on the activity and in the review window. Before, the section stayed empty or the review window failed.
- Changing the lift detection of an activity now asks before it discards your confirmed and rejected lifts. They stay if the new detection fails, and the review shows the new lifts as soon as it has ended. The lift section stays visible when all lifts are rejected, so you can restore them. A restored lift from map data counts again after you confirm it, if the detection with map data is switched on and finds its ride. A ride made of several lifts counts whole as long as one of them is confirmed and not rejected. `POST /api/v1/activities/{id}/lifts/recalculate-all` answers 409 with the code `LIFT_DETECTION_OFF` if lift detection is switched off in the settings, and `LIFT_MAP_DATA_MISSING` if there is no map data to detect lifts from. Decisions during a detection get 409 `LIFT_RECOMPUTE_RUNNING`.
- An error in one part of a page no longer takes away the whole interface. The navigation stays, and a failed map or chart leaves the rest of the activity usable. The technical error message is now only written to the browser console.
- A chat message that could not be sent returns to the input, unless something new has been typed there.
- A weather setting changed right before going to another page in the app is now saved. Reloading or closing the tab right after a change can still lose it.
- Several weather setting changes in a row are saved one after the other, so a late answer no longer brings back an older value.
- A location created on the map keeps its name and color when saving fails, and the dialog says why. A click on the map then opens the dialog for a second try. If the location was created but assigning the activities to it failed, the dialog says so, and a retry only repeats the assignment.
- Your own instructions for document recognition stay in the field when saving fails. The error is shown below the field, or as a notification if you have left the page.
- Adding a member to a collection keeps the selection until the member has been added.
- The summary table of a recording group scrolls sideways within its card when the recordings do not fit, and the metric names stay in view. Before, the right columns were cut off and could not be reached. On narrow screens long device names now wrap, and the next recording shows at the edge of the table.
- Large files upload over slow connections without being cut off after 30 seconds. This applies to activities, export archives, photos, videos, documents, GPX routes and account imports. An upload ends if it stalls for a minute or takes longer than 12 hours. The API then answers with HTTP 400 and the code `upload_stalled`, and the pages for imports and account data explain what happened. Without HTTPS, this answer may not get through the bundled proxy while the connection stalls. Recreate the `proxy` container to apply its new time limit. If you use your own reverse proxy, check its limit for request bodies.
- An account import of a single file whose upload breaks off no longer blocks the next one for up to 30 minutes. When you import several parts, a part that breaks off can be sent again.
- In the color picker, Escape after choosing a color closes only the picker and no longer the dialog below it. Colors can also be dragged with a finger.
- “Delete all” on a merged activity also deletes its originals if you merged them within a recording group. Before, they appeared in the activity list again. The same goes for everything below the originals, for example when one of them is a merged or multisport activity itself. A recording that another merged or multisport activity still needs is kept.
- Photos are no longer deleted with a merged activity while one of its recordings remains. A photo of a deleted original goes to what is left of that original, otherwise to another remaining recording of the merged activity.
- Place detection with Photon now finds place names, and your own Photon or Nominatim server can be entered without `/reverse`. Choosing another service or switching place detection off removes the entered address. Activities imported before only get their missing start place when you press "Add now" in the place detection settings. The public Photon server is asked at most once a second.
- Confirmed lift and cable car rides no longer set best efforts. Their distance and ascent are left out of the best efforts over distance and ascent and of the longest distance, most ascent and biggest climb, as they already are in the totals of the activity. Confirming or rejecting a lift updates the best efforts. If you count lifts for an activity, they still count here.
- The climbs of an activity no longer include rides in a confirmed lift, and rules on climbs leave them out too. The average speed on the activity page now fits the distance without lifts next to it, while the moving time shown there still includes the lifts. If an activity counts its lifts, its climbs and average speed do so as well. `GET` and `PATCH /api/v1/activities/{id}` return the moving time spent in lifts as `lift_moving_time_s`.
- Signing in to Komoot now counts only the tours that an import would add, as a scan does. Before, it counted every tour as new. If the tours cannot be counted, you stay signed in and the page searches again.
- A Komoot import now fetches tours that failed in an earlier import, also when newer tours were imported since. It reads the whole tour list, so it also imports older tours you never imported. If a later part of the list cannot be read, the tours listed so far are still imported and the import reports the failure.
- A Komoot import whose result cannot be saved no longer stays running and blocks further imports until a restart. Skadia tries again and then ends it as interrupted. You can now cancel a running Komoot import in the list of running jobs, and it stops when the server shuts down.
- Importing no longer creates a second activity when the check whether it already exists fails. The import reports the error instead. Run the Komoot import or the import of your Garmin or Strava export again to fetch what is missing.
- Garmin exports without their top folder now import activities and gear, not only health data.
- When a whole file or archive of a Garmin or Strava export cannot be read, the affected category no longer looks missing or empty. It shows a note that part of it cannot be read, and uploading a whole export records the failure in the result.
- Impossible best efforts no longer take first place, for example from a fast car ride left in the recording or a faulty sensor. Skadia marks distances and ascents far beyond what people reach in the time in this sport and ranks them behind all other efforts, on the activity page and in the record charts too. The same applies to power values marked before. After the update, the best efforts are calculated again in the background.
- Dissolving a multisport activity or removing a merged recording keeps its photos. Each photo returns to the recording it came from. A photo you added to the whole activity goes to the recording closest to the time it was taken. If several fit equally well, it goes to the one shown for their group, otherwise to the first.
- The administration names every registration source, audit event and background job, and success messages in user management say what happened. Before, many entries showed as unknown and could not be filtered.
- The audit log can be filtered by time, shows a failed request as an error with a retry, and links to and from the user administration. Changing a filter starts on the first page again. Before, a time filter always showed an empty list.
- Deleting a map area or removing its map data no longer clears the results of activities recorded there. Activities that also lie in another area loaded in the same run are still recalculated with the remaining map data.
- An offline map run no longer ends as successful while requested parts are missing because the source could not be used. The job says whether the source was unavailable or Skadia needs an update, also when the map is built for the first time and while a later run waits to try again.
- The backfills for track enrichments and activity countries wait while map data is loading or being removed and then continue on their own. The jobs list shows the wait. After a server restart they go on if their work began, or last continued after a wait, less than four hours ago; downtime counts. A run with `force` starts again from the beginning. `POST /api/v1/admin/backfill-activity-enrichments` and `POST /api/v1/admin/backfill-activity-countries` return `waiting_for_map_data` instead of HTTP 409 with `status: blocked`. They return HTTP 503 with `feature_unavailable` if there is no map data and no job is loading or removing any. Track enrichments also do so if the API process does not read the installed routing tiles. Filling in missing countries without `force` still works without map data. With `force`, activities outside the remaining map areas are recalculated too. Update all API instances before starting a backfill.
- The large year comparison now has a close button and scrolls when it is taller than the screen. On phones it shows the chart above the sport list instead of squeezing it to a sliver, and the number fields of the analytics filter fit the screen.
- Clicking the note that the analytics filter does not apply now scrolls to the filter panel it opens and moves the focus there. Before, the panel could stay out of view.
- In the large year comparison, a sport of the page now shows with its sub types checked and stays selected when you change the sports there. Before, the first click could drop it.
- The load curve now shows the CTL buttons for each sport group with a training load. They never appeared before.
- The year comparison now keeps one color per year on buttons and lines. Once the colors repeat, earlier years are drawn dashed or dotted, and the year buttons are easier to read.
- The large year comparison now applies the page filter and names it. Its rolling view applies everything but the period, says so, and shows all its years when none of the chosen ones is among them.
- In the year comparison, clicking a month end now counts that month.
- Saved analytics filters with a relative period such as 30 days now move with the current day. Filters saved earlier keep their fixed dates, deleting one no longer removes others with the same name, and damaged entries are skipped.
- Resetting the analytics filter now also clears the chosen tags and gear, so they no longer come back with the next click.
- The summary of the analytics filter now names every active filter, also a time of day or intensity from an older link.
- The analytics filter now stays when you switch tabs.
- The analytics page now says where its filter does not apply: once on the Health and Insights tabs, and on each chart of the Training and Stats tabs that leaves it aside.
- Reprocessing an activity keeps the feel and effort you entered. Values from the file are only added where the activity has none. The lowest feel is now also saved when you add an activity by hand.
- Changing the steps or targets of a workout no longer changes the workout shown for earlier activities. The changed version is stored as a workout of its own. Activities that already show the wrong targets are corrected when you reprocess them with "Laps/splits" selected, if their original file is available.
- Reprocessing only the streams or metrics of an activity no longer removes its workout.
- Workout steps are labelled correctly: warm-up, rest and cool-down were mixed up, 1 km showed as 100 km and repeats had no count. Steps by repetitions and open steps are now named, a stored exercise is shown, and the overview draws very short steps too. Steps that end at a heart rate, calorie or power goal still show a dash, and only repeats by number say how often. Workouts imported earlier are correct without a new import.
- Strength sets no longer swap work sets and rests, exercises carry the right names, including newer ones, and a rest without an exercise stays with the block it interrupts instead of splitting it.
- The activity page now shows variability, efficiency and decoupling, which Skadia calculates and which never appeared before. Where Skadia and the device both have a training load, it shows Skadia's. It also shows Skadia's normalized power where the device has none, and so do both comparison tables. Variability is based on the device's normalized power and is mostly missing without it. After a change such as a trim, a merge or a new FTP, the previous training load, normalized power and TRIMP stay with the note "Being recalculated …" until the recalculation has run; the page then shows the new values by itself. The chat assistant also knows when a load is being recalculated. In the API, `GET /api/v1/activities/{id}` contains `load_recompute_pending` during that time.
- Smoothing heart rate spikes in the editor now always renews the training load and TRIMP. Before, both could keep counting the spikes, for example for recordings without a distance or already trimmed ones. Activities you smoothed earlier get the right load when you recalculate the training load of all activities.
- When Skadia is set up without HTTPS, for example in your home network, its pages open on other devices too. Before, every page showed only an error after signing in, because the browser offers a function Skadia relied on only over HTTPS and on `localhost`.
- Visibility, map display, counting areas and the indoor, e-bike, virtual and commute flags that you set by hand stay as they are when rules run, for example after an import, a recalculation or an enrichment, and also when you choose **Apply rules**. Before, a matching rule could overwrite them. For activities stored before this update it is unknown who set the visibility, so a rule can only make them less visible.
- The preview of **Apply rules** shows which values set by hand the rules leave alone. The new option **Override values set by hand** replaces them, including a visibility of unknown origin. It is off by default and separate from the option for removed tags. In the API it is `override_manual_values=true`; without it, applying rules now keeps these values.
- Uploading many documents at once holds up photo search, analytics and the documents of other users far less. At most three documents are read at a time. After a normal restart, unfinished documents continue after about 30 seconds instead of up to 15 minutes. Analytics updates that wait for an earlier one of the same user no longer slow down other jobs.
- Applying edits in the track editor works on servers without imported map data. Before, the trim was saved, but smoothed heart rate and positions were not, and the editor reported an error. Recomputing a whole multisport activity and answering an open sport question no longer fail there either.
- **Recompute everything** covers the same on every server: everything except the parts the server cannot serve, for example summits and surfaces without map data. The editor, the activity, Reprocessing and, for a single activity, the recompute dialog name the parts that were left out. In the menu of an activity, **Recompute everything** now also refreshes weather and training load on every server and follows your analysis settings: if you have switched off lift detection or a detection of places, it removes the stored lifts or places. On servers without map data this applies wherever you recompute everything, which refreshes place names there too; stored places stay. In the API, the answers contain `skipped_scopes`.
- Without imported map data, the recalculation after an edit no longer replaces places, stops and surfaces with empty results. Smoothing keeps them. After a trim, a split or a merge on such a server they no longer fit the track: they are all removed and count as not calculated yet, so rules that need them wait and an automatic title built afterwards does not name them. Once map data is imported, recomputing an activity that has its own original file finds them again. Parts of a split activity without one do not get them back by recomputing.
- An indoor or e-bike flag that you switched off by hand stays off when the activity becomes part of a group of recordings of the same trip. Before, the other recordings could switch it on again.
- The analysis of a track that crosses a full degree of latitude or longitude follows the same way across that line. Before, it could switch there to another way within 25 m, or store the way behind the line with the difficulty and forest share of the way before it. The surface and difficulty suggestion for such a segment is fixed as well. A stored analysis changes when its activity is analysed again.
- Segment times show the gear that is assigned to the activity now, also after you change or merge gear.
- The outlines from `POST /api/v1/isochrone` follow the edge of the reached network and no longer cross themselves, and the same request gives the same outline again. Before, they often broke off and left out much of the reached area, mostly for long times. An outline covers the largest connected part, which may not contain the start. Places searched within an outline follow the corrected shape. The fields of the response are unchanged.
- Email now works with mail servers that only offer LOGIN and with STARTTLS on port 25. Skadia used port 587 instead of 25 before. If a test email no longer arrives, set the port to 587. With a user name and password, the server log points this out at the start.
- Settings can be saved again when open registration is set in the environment without a mail server. The email settings can also be saved when the environment sets some of their fields.
- Customized emails for verification, password reset, invitation, address change and account deletion can only be saved with the link `{{.ActionURL}}` in both the HTML and the text version. Templates saved earlier are still sent.
- Restarting the server while it sends email no longer delays the remaining emails by about 15 minutes. An email is also no longer repeated when the mail server closes the connection right after accepting it. If the mail server rejects the password or the recipient, Skadia no longer tries three times in a row.
- Emails that wait at the same time are sent in the order in which they became due. Before, the order could vary.
- The chat assistant can again estimate how large an area you can reach on foot within a given time, up to three hours. It uses the same calculation as `POST /api/v1/isochrone` for the hiking profile, states the size in km² and says when only part of the area was calculated or no size can be given. Time counts from the nearest path in the network. Before, the request always failed.
- Best times, leaderboards and the segment times of an activity are up to date at once after you delete or publish a segment, or add, change or delete a privacy zone. Before, they could show the earlier state for up to five minutes.
- The chat assistant now finds your stored activity clusters. For clusters and correlations it says when they were computed and whether they have expired or were stored without an expiry. Results read before this change are not reused in follow-up replies.
- The chat assistant no longer offers checks for unusual values, DFA alpha1 or similar routes, which never returned a result.
- The chat assistant can answer questions about the length of stops, intervals and videos with its own queries. It also reads years taken from a date, parts of a name and number series correctly, and it finds titles such as "copy shop". Before, such queries failed or were refused. The data it may read has not changed.
- ID columns that the chat assistant reads with its own queries appear in their usual form with hyphens, so it can look up the same activity, tag or gear again. Before, they arrived as a list of numbers. When two result columns share a name, the assistant is asked to rename one instead of losing a value.
- The chat assistant no longer reports 0 km or 0 m of ascent for a single activity whose distance or ascent is unknown. It now receives the value as unknown, so it can tell it from a real zero.
- Asked for the longest activities or the ones with the most ascent, the chat assistant now leaves out lift and cable car rides, like the longest distance and most ascent in your best efforts. Before, a day of skiing could come first because of its lifts. Distance filters still include them.
- Extremely small or large numbers in a chat query reach the check exactly as they were sent. Before, a limit such as 1.1e-1000 or a tiny negative number was read as 0 instead of being rejected.
- IDs inside a whole record that the chat assistant reads with its own queries also appear in their usual form instead of as a list of numbers.
- When the chat assistant loads a tool that does not fit next to a long conversation, it now learns that the tool is missing instead of being told it is ready.
- When a routing profile does not suit the planned kind of route, the chat assistant now names profiles that do, and it no longer asks which of several profiles with the same name is meant if none of them suits.
- When a tool of the chat assistant fails, single words in the internal error no longer make the assistant blame missing permissions or wrong input.
- When the chat assistant writes a free query, it now knows the duration, lap, photo, tag, rule, route and device columns that exist and keeps fractions of an hour.
- When you ask the chat assistant about the weather at a certain moment of an activity, it uses the stored value closest to that moment and says which time the value belongs to and how far away it is. Values from outside a trimmed activity no longer appear, and values without a time are only counted. If the activity has stored weather but none that fits, the assistant says so. Before, a value from the start could pass for one from later on.
- When the chat assistant looks up weather with the external service, the confirmation says whether it is about the current or past weather and shows the time in UTC, the rounded position, the elevation that is sent and the weather model. If any of this changes while the question is open, nothing is sent and a new confirmation is needed. The answer names the full hour the value is for and never one in the future.
- Checking an activity rule in chat no longer blocks the rule preview in the app when all database connections are in use. While it reads, the check waits up to five seconds for a further connection and then reports an error without partial counts.
- Checking a stored activity rule in chat reports an invalid definition even if the rule also uses an old time of day such as "morgen". Before, only the old time was named and every activity counted as skipped.
- The chat assistant checks a route request before asking the routing service. An unclear, expired or incomplete place stops the request, no matter how the route is planned, and is no longer skipped or guessed. Legs that are too long, missing or incompatible routing data and unknown profiles are reported with the reason and the next step.
- Place searches in chat put the match nearest to the point you name first, saved places included, before the list is cut. They say when more places match. The point of a street, trail or area only shows where it lies, so the assistant asks for an access point before planning from it.
- Route suggestions no longer include a round trip of 0 km where few ways are within reach. `POST /api/v1/routes/suggest` answers 404 when there is no other.
- `overlap_pct` of `POST /api/v1/routes/suggest` describes the way back that the suggested loop takes. Before, it kept the value of the direct way back even when another one was used instead.
- The chat assistant uses exactly the routing profile that was chosen. A profile of your own is no longer replaced by a similar installed one for a direct route, and two profiles of the same name are no longer mixed up: the assistant asks which one you mean. The list of profiles says which of them suit a direct route, a round trip or a variant of your own.
- Round trips suggested in chat follow your routing profile with all its own values. The assistant asks first when a wish would override the profile, for example a difficulty limit above that of the profile. It says when a suggestion misses the wished distance or ascent, leads back the same way or comes from a search that was cut off. A fixed end, a duration, landscape wishes and via ferrata limits have no effect on round trips and are now refused.
- A routing profile variant created in chat keeps the sports, modifiers and own values of the profile it is based on. The confirmation shows the base and every change with its old and new value, and you confirm each variant yourself, even when automatic confirmation is on. If the base changes in the meantime, nothing is saved and the assistant asks again. Changes without effect are refused.
- Places and routes from a chat can be used on every API instance and after a restart, for 30 minutes as before. Before, only the instance that had found or planned them knew them. If saving a planned route fails, the preview stays available for another try, and confirming the same preview twice saves one route. When a preview is gone, the assistant says so and first looks whether the route is already saved. The database holds up to 128 MiB of previews for this, for all instances together. Stop all older API processes before starting the new version: they do not know the stored places and routes.
- The details of a chat tool call and the data export no longer contain the temporary keys the assistant uses for places it found and routes it planned. Your messages and the assistant's answers stay as they are.
- The calendar in the map filters applies a date range only after the second day is chosen, and Escape closes it without changing the filters. Before, the first chosen day already filtered the map.
- A run that applies a map area discards the removal of the area's map data, and the enrichment of its ways, when the run was cancelled, has ended or no longer belongs to this server. Before, a server that had lost its run, for example after it stalled, could still complete such a change while the next run was already working on the map data. Map imports already stopped in that case.
- Updating a map area makes the database grow less. Map objects that are the same in the new source file stay as they are, including paths and roads. Repaired polygons, some objects of areas drawn as a rectangle, and paths that differ between the files of two areas are still written each time. The space of replaced objects becomes available for later updates. The update itself can take longer than before, above all when most objects differ. Tables that have already grown keep their size. The log shows how many rows of each table were kept, removed and added.
- A damaged page in the database table of paths and roads no longer makes updates of a map area fail. Skadia repairs the table and starts the update again, as it does for the other map tables. Paths on the damaged page that only other areas have are missing until you update those areas; the log shows how many rows were lost. With PostgreSQL 18, Skadia did not recognise which table the error was about.
- Before you install this update, let running imports and removals of map areas finish. A server with the earlier version that loses its run while removing an area can delete map objects a server with the new version has kept. If that happens, update the area again.
- A map import leaves a file named `import-ready.osm.pbf` in the map data directory (`OSM_DATA_DIR`) alone. Before, an import that filtered its source deleted a file of that name when it finished, although it never creates one.
- `GET /api/v1/activities/{id}/track-summary` and the chat assistant no longer report 0 % forest and 0 % protected area for an activity whose shares were not measured. This happened when the activity was analysed without routing tiles or no way was found along its track. Both now report `forest_pct` and `protected_pct` as `null` in that case; the activity page already hid such a zero. An analysis without routing tiles that cannot measure a share also replaces one stored earlier with `null`. A zero stored for an activity that was not measured goes away when the activity is analysed again.
- An activity analysed without routing tiles keeps the known grade of a via ferrata. Before, every via ferrata on it was stored with unknown difficulty, and a grade tagged on another kind of way was dropped.
- Via ferrata sections with an unreadable grade now count as ungraded in route planning and in the difficulty of a recorded or planned tour. This applies to numbers above 6, to ranges with an unknown part such as `7-3`, and to ranges written from hard to easy such as `6-1`. Before, such a value could be read as an easy grade. Routing data built earlier and stored tour evaluations keep the old reading until the routing data is rebuilt or the tour is evaluated again.
- The size hints of the map areas in the catalogue match the current source files. The area list shows them for areas whose size has not been stored yet, and the import preview and its space check fall back to them when the size of a source file cannot be requested. Before, some hints were several times too small or too large; Slovenia was listed with 100 instead of about 300 MiB. An area that already has a stored size keeps it until its size is requested again.
- Every map area in the catalogue has a size hint, not only 97 of the 557. The area list shows a size for each area; a stored size still comes first. When no size is stored for a source file and its size cannot be requested, the import preview counts the hint for these areas too. Before, it counted nothing for the download, disk space and duration of such an area and warned that its size was unknown. The estimate also decides whether the preview asks before a run of more than 12 hours and how long the run of an area may take. When an installed file is replaced and the new size cannot be requested, the preview reserves temporary space for the larger of the installed file and the hint; the download size stays unknown. Map areas taken over from an older installation without their source file start with the hint as their stored size.
- A map import on a server with less than 1 GiB of available memory reads the map data through the database, like every import that does not fit in memory. Before, it wrote the coordinates to a temporary file in the map data directory (`OSM_DATA_DIR`). The space check did not count this file, which could take more than 100 GB even for a small country. Skadia does not delete `.osm-import-*` directories that an interrupted earlier import left there.
- The fusion page preselects heart rate, power and the other data fields also when it opens before the data has loaded. Before, only the GPS track was selected then.
- The space check for the first map import of an area no longer counts the lasting growth of the database twice. The highest growth during the import already contains it. Without figures measured on your installation, the preview and the import now count 14 instead of 18 times the size of the source file for the database, before the safety margin. Updates count as much as before.
- On narrow screens, the field table of a fusion scrolls sideways within its card instead of widening the whole page. The field names stay in view.
- Maps that compare recordings now drop the track of a recording you remove or replace, and the track colors keep matching the list.
- The period picker of analytics, segment pages and segment leaderboards stays open after the first day, so a period takes two clicks in one go. Click the same day twice for a single day. Its reset and close buttons can be reached with the keyboard, and Escape returns to the button that opened it.
- When you search by date in chat, each recording now appears on its local start day. Records use the start day of the whole outing and also show the leg’s own date if it started after midnight.

- Previously saved activity edits stay available if saving a new version fails. The editor reports a failure if the new edits cannot be linked to the activity.

- Rule previews stop loading when you change the selection or close the dialog. Applying rules or enabling delivery requires a fresh preview for the current selection.
- Photo search retries failed photos when the ML service starts and every 24 hours after that. Photos already waiting in your account go first.
- Photos waiting for photo search indexing are no longer queued again every minute.
- Photo indexing jobs now finish even when storage is unavailable and the last waiting photos have been archived.
- Transfer maintenance keeps records for files on a previous storage backend, bucket or prefix. It logs the affected job and continues with other transfers.

- Startup explains when a symbolic link or missing permissions prevent access to a transfer directory or the watched import folder.

- Chat confirmations apply only to the displayed request. If the conversation ends before a decision is known, the card shows that the decision is unknown.
  - Pause chat confirmations at the shared entry point, finish or stop pending requests and update every server before resuming. Refresh older clients. On rollback, keep confirmations paused until late replies from newer clients are blocked before reaching older servers.

- Account cleanup retries directory synchronization even when the previous run already removed the folder. The task reports when the filesystem does not support this operation.
- The search in the photo gallery now finds photos by their content. Before, every search ended with an error while the ML service was running, and a search without any match could make the page fail.
- If the ML service takes too long to answer, the photo gallery search shows matches by activity title after at most 30 seconds. Before, it could wait without a limit.
- Photo search no longer depends on whether you capitalize a word. Before, German nouns such as “Bergsee” mostly led to unrelated photos, also in the chat assistant. Stored photo data stays valid.
- When a photo gallery search matches many activity titles, the photos of the newest activities come first, in the order they were taken. Photos already found by their content no longer take up places. `%` and `_` in the search text are ordinary characters.
- Scheduled account deletion gives the longest-waiting accounts priority so an interrupted cleanup can yield to other accounts on the next run.
- Uploads and the hot folder no longer reject gzip-compressed GPX and TCX files as too large just because they unpack to more than ten times their size. They accept them as long as the unpacked file is within the upload limit and no larger than 500 MiB.
- After merging duplicate equipment or parts, you can correct or undo maintenance, measurements, expenses and opening balances on the remaining item. Records confirmed as the same event change together. You can also edit imported maintenance intervals and service records there.
- A multisport activity and its legs on the same gear count once in all totals. Before, the distance and time could count twice for the gear, its components, chains in a rotation and the summary of all gear. The first move of your gear to the workshop now removes this double count instead of keeping it as an opening balance, and the summary of the move shows how much was removed. Existing component and chain rotation totals outside the workshop are corrected when their usage is refreshed. If your gear was moved to the workshop before this update, its opening balances stay unchanged; check them.
- When you remove a selected opening balance, the workshop preview lets you choose another balance or use only recorded usage. When removing maintenance with a linked expense, use the preview to decide whether to keep or reverse the expense.
- Stop all older API processes and workers before starting the new version. They cannot read new workshop corrections and balance selections after a merge.
- The segment history now loads when a ride has no recorded moving time. `GET /api/v1/segments/{id}/performances` leaves out `moving_time_s` for such rides.
- The chat assistant can reuse activity IDs from activity details and route searches to look up the same recording again.
- A click or right-click on a custom map marker no longer saves a new position. Move it by dragging with the primary mouse button.
- The assistant displays activity titles according to your preferences and finds both entered and automatic titles. Lists, statistics and records also match titles on legs and other recordings of the same outing. Bulk changes only match a recording’s own titles. Confirmations identify untitled activities by sport and local date.
- Searches in the activity list and name searches in the assistant now treat `%`, `_` and `\` as ordinary characters.
- The assistant removes invisible characters from activity, place and other names it shows or saves. Flags of regions such as Scotland or Wales stay intact.
- You can give a sub-sport such as road cycling or trail running its own color. Before, choosing it recolored the whole sport. Without its own color, a sub-sport follows its sport. Sub-sport colors are on the map filters and, below each sport, in the sport color settings. `PATCH /api/v1/settings/sport-colors` accepts keys such as `cycling:road`, and multisport tracks and photo activity summaries include `sub_type`.
- Deleting activities no longer fails when segment times are updated at the same moment.
- Account imports now preserve unrestricted sport settings and retired versions on multi-version segments instead of copying the latest version's restrictions onto earlier versions or closing active versions at retired boundaries.
- The English fallback notification for possible recording groups no longer contains the number of matching pairs.
- Updating a map area keeps neighbouring areas’ hiking and cycling routes intact. Paths pick up or lose route markings when an area is imported or removed, even if a different area supplies the paths. The assistant shows each matching route once.
- Undoing “Keep separate” leaves newer decisions in place and no longer brings back a match ruled out by a later comparison. If there is no current comparison, the match returns once a new one confirms it. A new dismissal returns its `dismissed_at` timestamp. Send it unchanged to `POST /api/v1/fusion-candidates/restore` to detect a newer decision (409).
- After a failed comparison, recording groups wait before they try again on their own, at first one minute and at most 16. You can still start a new comparison immediately.
- The API response for detecting the maximum heart rate reports `updated: true` only if the profile changed.
- When a sport change affects how movement is counted, Skadia now updates moving time in the background and keeps your selected time source.
- Statistics can load faster after importing activities, including for a new account.
- Import history shows the final outcome even if the connection closes during import.
- The watched folder keeps the source file when an import only fills in missing details, including for multisport recordings.
- Recordings imported from a gzip-compressed file keep the original file name without the `.gz` suffix.
- Import history now includes unreadable files from uploads and URL imports.
- The chat assistant can again search for streets and named trails, alone or together with places and points of interest, on installations where the map importer created the tables.
- Imports count a replacement recording as updated. When replacing a multisport recording, each leg counts once. The Komoot import also shows the results by category. Its job response includes `module_results` for new imports.
- Filling missing details keeps your recording unless the new file adds a measurement and preserves the existing measurements, time span, laps and other recorded details. A file with cadence and temperature alone can no longer displace one with heart rate.
- When you replace a recording by importing a file, Skadia saves that file so you can read it again or split the activity. If saving fails, the existing activity stays unchanged. A Strava entry without a readable file no longer replaces an existing recording.
- A file stays in the watched folder if it only added details to an activity and was not saved.
- Importing the same file again restores a missing original when you choose to fill in missing details or replace everything.
- If two activities use the same original file and one of them gets a new file, the other keeps its original.
- Newly restored activities now include segment laps, lap zones, events, sets, jumps, heart rate samples, dive details and developer apps from the original recording.
- Activity imports keep recorded time in zones for laps and segment laps. Imports that pair an activity list with recording files also keep the files’ segment laps, sets, jumps, heart rate and beat intervals, dive details, developer apps and recorder. Duplicate numbering no longer drops recording details. If one group contains invalid data, the other groups are still saved. A temporary failure keeps the previous details so importing the file again can finish the import.
- When an account is deleted, segments of other owners keep all their versions and recorded times.
- Reversing a segment twice from the same open dialog now changes its direction only once. If the segment has changed, the dialog reloads it and asks you to confirm again. Only the owner can reverse a segment. Owners and admins receive `state` from the segment and versions endpoints. Segment details also include `versions_read_only: true` when no version applies today or a future version exists. `POST /api/v1/segments/{id}/reverse` requires `state`. Reload older pages before reversing.
- Choosing a sport for a recording group or a merged activity now updates moving time when the movement threshold changes. Records, training load, heatmap and library files catch up after an interruption. Your choice of moving time source stays in effect.
- Chat now reports a saved tag merge as successful even if a later activity update fails. Updates continue for the remaining activities, including when you close the chat.
- When you add or remove a tag in chat, the assistant shows how many recordings would change and keeps your selection fixed. It skips unchanged recordings, never substitutes a replacement tag with the same name and only offers to create missing tags when adding them.
- If the selected recordings already have the requested tags or a tag you want to remove is absent, chat tells you right away and skips confirmation. Other recordings of the same outing keep their tags.
- After changing tags in chat, the assistant checks file paths for the changed recordings. Adding a tag with a location can fill in missing daylight and weather data. The confirmation explains which data an external weather service may receive.
- Before asking to delete or merge tags, the chat assistant checks for protected tags and conflicting rules. The confirmation shows affected rules, route links and zones. For a merge, it also shows how many activities gain the target tag, already have it or cannot use it for their sport.
- The chat assistant no longer stops when a tool call contains an extremely large or small number.
- After an interruption, chat reports the saved outcome of a tag, gear or recalculation change for many recordings and never runs the same request twice. If the outcome cannot be proven, it says so instead of showing the change as failed or declined.
- Before chat changes tags, gear or calculated values for many recordings, it runs a preview and applies the change to exactly those recordings. If the selection has changed or the preview is older than five minutes, it needs a new one. The confirmation lists the filters with their days and countries, the total and sample recordings. An invalid country or date is reported instead of being ignored. Update all API instances before using this.
- Saving sleep or HRV in chat now requests a Readiness update. A failed update leaves your measurement saved.
- Health confirmations in chat show sleep in minutes and include any sleep stages or body fat percentage you entered, even zero. Shortened HRV results still say whether the reading counts for the day.
- The chat assistant checks weight, sleep and HRV before asking you to save them. It checks that the night exists, rounds weight to the nearest gram and asks you personally before giving an entry priority. The result leaves out measurements you did not supply.
- When you start recalculating a segment from the list, the button follows your own job and results refresh even if the run finishes in a few seconds. If it cannot start, you now see an error.
- Segment leaderboards across all versions now award each place once per sport and direction, including when a course has been reversed.
- The segment leaderboard keeps keyboard focus inside the dialog. Escape closes it and returns focus to the button that opened it.
- Segment times, leaderboards and personal records refresh after a recalculation, even when it finishes between updates or only some activities are processed successfully.
- When an import cannot save a file, for example because the disk is full, the error now says that file access failed instead of naming a network error.
- The date range on the segment page uses the days shown in the list. Before, rides recorded in another time zone could be missing on the first or last day.
- The page of a checkpoint course without a version valid today opens again. Before, it said that the segment was not found.
- The activity map keeps short sections of the track visible when you zoom out, both in the activity details and in full screen.
- Updating cycle and hiking routes no longer leaves a high memory allowance on database connections used by later jobs. When the database buffer size is available, the update sets a working memory allowance of 32 to 128 MiB per operation. Otherwise it keeps the server setting.
- Lift segments no longer show an unknown elevation profile on the segment page.
- The performance trend of a segment no longer has bright grid lines in the dark theme. Over less than half a year its axis shows days instead of repeating the same month.
- When importing activities, the wizard now respects your choice to skip, fill in or replace existing activities. The date filter includes both selected days in your account time zone.
- With S3 storage, uploading the same photo or document twice no longer endangers the first one. Both used one stored file, so replacing the cover image of a tag with the same image, trying to add a photo to a route again or discarding one of two equal documents in the import queue deleted it. Every photo and document now has its own file, and each one counts towards the storage limit. Files that were already shared stay shared: deleting one still deletes the other.
- Moving the stored files from local storage to S3 no longer stops when the same file is stored twice for one item, for example a document that waits twice in the import queue. Before, the move failed and the installation stayed in maintenance mode. If this happened to you, start the move again after the update.
- Moving the stored files from S3 to local storage with several workers (`-workers` above 1) no longer mixes up files that get the same name, for example photos of one activity. Before, one photo could replace another and the move failed. If this happened to you, single local files can still have the wrong content, even if you repeated the move. The originals are in the S3 bucket, so do not empty it before you have checked your files.
- Sport colors now follow your account across devices, maps, charts, the calendar and the dashboard. New sports inherit your category color. You can give individual sports a different color. Set previously browser-only colors once in your account. Uniform tracks and metric scales keep their own colors.
- Recording groups now check the distance as well as the route before grouping recordings automatically. A recording of just the outward leg stays open for you to review even if you returned along the same path. New recordings must match every member of the group. Tied matches are processed in a consistent order.
- When you import an account archive, each completed part of a split activity gets its measurements back from the matching original recording. If the recording is missing or has changed, the import reports a warning.
- The chat assistant reports which activities and dates its statistics cover, counts outings in each group and leaves missing averages unknown instead of reporting zero.
- When a database migration stops an upgrade, the start log of the API also shows what the migration advises you to do. Before, it held only the short error message.
- The page of a device or sensor keeps its activities when you go back to it from one of them. Before, it claimed that there were none. If they cannot be loaded, the page says so and lets you try again. After merging two devices, the remaining one shows the added activities at once.
- The extended HRV values and the features of an activity answer `500` when the database fails. Before, they answered `404` as if the activity did not exist.
- Readiness answers `500` when your source setting cannot be read. Before, it could show an outdated result.
- The chat assistant can read the service history of gear and parts again. After the workshop was set up for an account, reading it failed with a permission error.
- Health routes that need the time zone or the height of your account answer `500` when the account profile cannot be read. Before, they used UTC as the time zone.
- Restaurants, huts, parking lots and other places mapped as outlines appear after the next import of a region, including automatic updates. The map, search and reachable area use the same point inside each outline. Airfields mapped as closed ways are imported once. Existing stops and places on activities change when you reprocess those activities.
- Parking lots marked as private or closed to access are hidden on the map and in reachable areas. Search and the assistant can still find them.
- Place searches filtered by amenity now find restaurants, parking lots and other matching places. Reachable areas list only places inside the displayed boundary.
- The administration Save button, the assistant button in Insights and selected controls are visible in the light theme. Confirmation and input dialogs follow your chosen accent color.
- The pages for places and areas offer editing and archiving only to accounts that may do it, and saving a place or area sends only what you changed. Before, someone who may only change the name of an area could not save it. An area whose outline is not closed is refused with `400` instead of `500`.
- Activity details now show a message when disciplines, the combined track, dive details, heart rate and power zones, or best efforts cannot be loaded. The activity list also reports a failed discipline load when a multisport row is expanded; reopening the row tries again. Empty results are not shown as errors.

- If part of the dive details, heart rate and power zones or best efforts of an activity, or of the legs or combined track of a multisport activity, cannot be read, the API answers with an error instead of leaving that part out.
- Reading the combined track of a multisport activity through the API answers `500` when the database fails while looking up the activity. Before, it answered `404` as if the activity did not exist.
- Failed tool cards in chat now explain when an action was stopped because of invalid or missing arguments, both during the reply and in chat history.
- Bulk tagging and bulk gear assignment in chat now require an explicit activity selection or an explicit full-history choice, and stop without partial changes if any named activity is unavailable or excluded by filters.
- Updating gear details through the chat assistant now changes only the named attributes and keeps existing values such as the serial number.
- Renaming or editing the brand, model, or notes of equipment kept in the workshop now works even when an older detail is no longer valid.
- When loading the legs of a multisport activity fails, the activity page tries again when you come back to it. Before, it kept showing the activity without legs for up to five minutes.
- Restoring an activity from the file library with `-conflict replace_all` now finishes the replacement and leaves the activity ready to edit. The restore keeps the existing measurement points and skips activities with an import in progress.
- Indoor activities and other recordings without GPS get detected intervals if they have power or heart rate or the device recorded a workout, and climbs if they have altitude and distance. Before, only single recalculations and merged activities had them. A background job adds them to the activities you already have.
- Automation rules about stops, summits, lifts, borders, surfaces, detected laps, climbs or intervals are also evaluated for activities without GPS when you import, reprocess or backfill them. Before, most of them never were, so a rule such as "no stops" can now apply to an indoor activity for the first time.
- An activity without GPS no longer shows stops, places, surfaces and detected laps of a recording it does not have: those of a file that was replaced, or, in a merged activity, those copied from its sources. The sources keep theirs.
- Merged activities get their detected laps, training load, running form, places, surfaces, lifts and segments from the merged recording, also if Skadia restarts right after the merge. Before, some of these were missing or came from one of the sources, and the training load could count on the wrong day. If the search finds no place name for the track, the field stays empty. Skadia recalculates existing merged activities in the background, except those with GPS whose recorded positions are no longer stored; the training load can shift slightly.
- When you merge recordings, automation rules about a detection that is switched off, failed or does not exist for the sport are not evaluated, as after an import. Before, such rules treated the missing value as a result.
- Deleting several activities at once no longer fails when Skadia is still working on one of them that was just merged.
- The activity list keeps filters for tags, equipment and devices when you reload the page or open a link to it. Before, they stayed in the address but no longer had an effect.
- Filters by tag name the tags Skadia provides in the language of the interface also after you choose one, and no longer offer names without a tag entry, which had no effect.
- Strava bikes and shoes without default sports in the export, or only with sports Skadia does not know, are no longer assigned on their own to new activities you enter by hand. Their type still decides which sports they are suggested for.
- Equipment without sports stays without them when you correct its type under “Set start” or change it through the API without stating sports. Before, it got the sports of the new type and could be assigned on its own to new activities you enter by hand.
- When you change the type of equipment from one of your own types in the same two ways, the usual sports of the old type now give way to those of the new one, as with the types Skadia provides.
- Gear the assistant adds without naming sports no longer gets the sports of its type, so it is not assigned on its own to new activities you enter by hand. The assistant can still set sports when you ask for it.
- Garmin gear without default sports in the export is no longer assigned to new activities on its own. Its type still decides which sports it is suggested for. Importing Garmin gear again with a more precise type changes only the type and keeps the sports.
- If a Garmin export lists the same gear several times, the import now also finds default sports that only a later entry names.
- Stopping the task that permanently removes deleted accounts ends it at once, also when the server shuts down. Before, it reported an error for every remaining account, ended as completed and could leave the account in progress marked as running. The next run finishes that account.
- The daily storage check also finds files in the S3 buckets of the library whose account does not exist, for example because their deletion failed. For each directory with such files it writes a warning with their number to the log; it deletes nothing. A bucket that cannot be listed makes the check fail; before, this went unnoticed. The files that belong to activities without an original of their own no longer count as leftovers.
- The daily storage check is marked as failed when one of its steps fails. Before, only the log said so. The other steps still run.
- The daily storage check keeps the entries of files in S3 when their bucket is missing or cannot be read, for example after a typo in its name, and fails. Before, a missing bucket removed them, and Skadia no longer knew the files.
- It also keeps them, and fails, when more than half of the files of a type cannot be found in S3, for example in the empty bucket of a new storage. Before, it removed the entries although the files still existed in the old place. For local files the check already kept the entries in this case, but only the log said so; now it fails too.
- The daily storage check keeps the entry of a file that is moved or stored again while the check runs. Before, it could remove the entry of such a file in S3.
- The gear overview and the page of a piece of equipment name its type in words. A part recorded as equipment shows the name of the part and an unknown type shows “Unknown type”; before, a technical key such as `bike.chain` appeared. The link “Check type” leads to the page where you correct it.
- The timelines of the workshop name the positions of crank arms, shift levers and bottom brackets. Before, they appeared as an unknown position.
- The workshop, the gear totals and the automation rules call the hours of use of equipment “Operating time” instead of “Elapsed time” or “Time”.
- The workshop form of a part shows the type of equipment it is limited to and lets you change it. The message that such a part does not fit names this setting.
- Lists of types name the type above also when both have the same name, as with gravel bikes.
- When the status changes of an item prevent merging it, the preview names each of them and says what to do. Before, it asked for the same status even if both items had it.
- Documents and photos of equipment and parts can be up to 30 MB, as the server already allowed. All upload forms say when a file is too large; before, the document dialog ignored files over 10 MB without a message.
- Creating or changing a service interval through the API answers `500` when the database fails. Before, it answered `400` as if the request were wrong.
- Requests about a part of equipment answer `500` when the database fails. Before, they answered `404` as if the part did not exist.
- Creating a chain rotation follows the same rule for the name as renaming it: 1 to 100 characters without surrounding spaces. The limit counts characters, so a name with umlauts is no longer refused too early. The form for a new rotation says when saving it fails.
- A one-off maintenance task that was done before your equipment moved to the workshop stays done after you rename it. The API also rejects a second completion, even if you backdate it.
- After you cancel the maintenance entry a task's start came from, the start is unknown again, also if you renamed the task in between.
- You can record maintenance done before your equipment moved to the workshop if the start of the task is unknown. Before, the form refused the date.
- After you correct the start of a maintenance task, usage from before that start no longer marks it as overdue, also if a later activity lacks a value.
- `GET /api/v1/gear/components/{id}/service-intervals` returns the completion time of a one-off task in `last_service_at`, also if there is no maintenance entry for it.
- Changing equipment through the API with a part that belongs to other equipment answers `400` instead of `500`.
- Restored workout templates without a source hash can be listed and opened again.
- An import no longer changes training zones you entered yourself. Before, a device file replaced the values, and the zones were still marked as manual. Values replaced this way cannot be recovered, so check your own zones once. Saving zones also keeps the thresholds a device stored with them.
- Training zones of a sub-sport, such as mountain biking, have their own tab in the physiological profile and are saved for this sub-sport. Before, only one of several zone sets of a sport was visible, and saving it changed the zones of the sport as a whole. The colors of a track on the map use the zones of the sub-sport too. Zones from a device file without a sub-sport now count for the whole sport. `GET /api/v1/training-zones` lists each sub-sport on its own with `sub_sport`, `sport_type` and `sub_type`, and `zone_names` and `zone_highs` are always lists.
- Training load and the form chart now update when you change or clear your FTP or heart rate thresholds, or when an import or heart rate detection fills them in. Earlier activities use the current values too. In `PATCH /api/v1/settings/profile`, sending `null` clears `birth_date`, `ftp_w`, `lthr_bpm`, `max_hr_bpm` or `resting_hr_bpm`. Omit fields to keep them unchanged. If saving the detected maximum heart rate fails, `POST /api/v1/admin/detect-max-hr` returns HTTP 500.
- The training load, the intensity of an activity and the physiological profile use the same FTP: your own entry in the training zones first, then imported power zones, other zones, and the FTP of the profile. Within each of them, zones of the sub-sport come before those of the sport. The profile shows the value for each sport and where it comes from, and you can add your own power zones for a sport that has none. The hint about estimated thresholds takes the FTP of each sport into account. Thresholds for heart rate and speed follow the same order. Stored training loads change with the next recalculation. The API field is `effective_ftp`.
- The time in heart rate zones that the activity page estimates without zones from the device counts the time between the measurements. Before, each measurement counted as one second, so a recording with one value every five seconds showed a fifth of the time. A value counts for at most 10 seconds, so the total stays too low if a device records less often. After a trim or split, the estimate covers only the part the activity shows.
- The zone distribution of the analysis no longer counts laps in addition to the whole activity, which doubled the time of many activities. If a device stored the zones only for the laps, their sum still counts, except after a trim or split. Zones stored for the whole activity keep counting in full after a trim or split.
- Garmin imports keep the FTP for running and cycling apart. The export names both; before, the running value was stored as the FTP of the profile and used for cycling. If the profile still holds exactly the running value and the export contains one for cycling, the import corrects it. Otherwise your value stays, and the import result asks you to check it, unless it is the cycling value of the export. The FTP of a recorded activity fills the FTP of the profile only for cycling; the one of a run counts for running.
- The physiological profile shows the gender from a Garmin or Strava export. Before, the field stayed empty.
- Lifts you confirmed keep counting after you restore your own data archive, also when the lift statistics of an activity are computed again, and restored lifts can be confirmed.
- Restoring your own data archive restores FTP, threshold heart rate and resting heart rate of the profile. Before, they were missing, and the training load used estimates.
- When the same sensor file, course, workout or segment is imported twice at the same time, its original file is stored once. An import no longer fails because another one takes the same file name at that moment.
- Importing Garmin sensor files also reads heart rates and activity levels with a shortened timestamp. Before, they were left out, and many devices write every heart rate this way. Only values whose time stays unclear are still left out, for example after a gap of many hours. Import the export again to add the others to days you already have.
- Importing Garmin sensor files reads the training readiness of the device, such as the score, the sleep score, the recovery time and the weekly HRV average. Before, these values stayed empty unless the export also listed them separately.
- Importing Garmin weight files leaves out entries of a scale that was still measuring. Before, each of them became a weight of 655.34 kg. Entries you already have with this weight stay until you delete them.
- Sensor files, workouts, segments and other Garmin files without a timestamp of their own are archived under the day they were created. Before, they were filed under the day of the import. Files you already have stay where they are.
- `GET /api/v1/health/monitoring/daily`, and `GET /api/v1/health/monitoring` with `bucket=1d` or for more than 90 days, combine the sensor values of each calendar day in the time zone of the account. Before, the days followed UTC, and older days could be missing, for example after restoring an account export. The answers now also contain the temperatures.
- Importing a health file from a device again reports a problem when the original kept from the first import is missing or its storage is not configured, and the import folder keeps the file. Before, Skadia took it for stored and removed it from the folder.
- If the measurements of a Garmin sensor file cannot be stored completely, the import keeps the rest, such as the resting heart rate of the day, and the import history says that some records failed.
- Restoring an account export keeps the saved edits of an activity available in the editor, and they can be applied right away. Before, the editor showed none. Accounts restored earlier stay as they are.
- If the storage cannot be read for a moment, the editor reports an error instead of showing no edits, and a new trim or split no longer replaces the edits saved before.
- Renaming the files of the library to a new naming scheme no longer deletes a file that an import stores under the same name at that moment. A file also gets a new name if the wanted one belongs to a record whose file is missing, and a numbered file keeps its number when the files are renamed again.
- On narrow screens the import history can be scrolled sideways. Before, the duration, the activity and the date were cut off.
- The import history lists a sensor file, course, workout or segment from the hot folder under its own type when the import fails. Before, it appeared as an activity.
- The place search lists a street with a very common name once. Before, a long street could appear as several results when the map data splits it into many parts.
- The number of activities on the page of a segment counts an activity once, also if it passed the segment several times.
- The buttons above a segment wrap on narrow screens. Before, some of them were outside of the page.
- Segments you publish again, and segments whose earlier version you restore, get their efforts calculated again. The same goes for a second manual recalculation. Before, Skadia returned the finished run of the first request and calculated nothing.
- Publishing or changing a segment while its efforts are being calculated no longer fails now and then. One step waits for the other.
- The number of rides and riders of a segment matches its leaderboard. Before, a ride with several recordings was counted although its main recording is private, and the rider could see it counted twice.
- Observed rides at a place no longer list segment times that were replaced or deleted.
- Leaderboards of segments with thousands of efforts load in less than a second. Before, they could take minutes, and so could the update of the ranks after an import.
- The arrows in the settings change the order of map layers that you or an administrator added one after another. Before, these layers shared a position and the arrows did nothing. New layers from the forms are listed after the others, and a failed change is reported for your own layers too.
- When a map layer cannot be saved for an unexpected reason, both layer forms say so in plain words. Before, they showed the raw answer of the server, and too many requests were explained with a technical header name.
- The forms for map layers no longer suggest “Load through Skadia” for `localhost`, from which Skadia never loads. `POST` and `PATCH` for map layers now return `proxy_required` if the host name of a tile address leads to a private network, and `private_address_blocked` for the addresses Skadia never loads from, also with `http`.
- The address of an activity page always names the recording that is shown. Before, switching to another recording of a group and then to another chart brought back the address of the first one, so reloading the page showed that recording.
- The full-screen map of an activity shows the legend for the colour of the track. Before, it was outside of the map.
- On narrow maps of activities in full screen, comparisons, lifts, photos and segments, the choice of the base map takes several lines. Before, other buttons covered some of the maps or the edge cut them off.
- The base map menu of the main map is wide enough for the names of your own maps, and its button shortens a long name with an ellipsis.
- The settings show the names of your own map layers on narrow screens. Before, the labels beside a name left no room for it.
- Editing a segment from the segment list shows whether it counts in both directions as it is stored. Before, the switch was always off there. `GET /api/v1/segments` returned `bidirectional: false` for every segment.
- Reversing a track while you select a section of it counts as an unsaved change, so the editor asks before it closes. Resetting everything also restores the original direction.
- You can edit and delete lifts you have drawn yourself, in the segment list and on the segment page. Before, both were missing for every lift. Lifts imported from map data still have neither.
- Your rides on lifts imported from map data keep the times of the lift detection. Before, recalculating segments, merging recordings or trimming an activity could replace or remove them. Times that were replaced come back when you recompute the activity. These lifts no longer offer a recalculation; the API answers such a request with `422` and the code `segment_lift_managed`. Publishing one answers `200` without a recalculation.
- Lifts you have drawn yourself keep their times when the lifts of an activity are detected again. The lift statistics count detected rides only; before, a ride on such a lift could count twice.
- When the lift detection fails while an activity is recalculated, the lift rides found before stay. Before, they were removed. A new recording for an activity no longer keeps the lift rides of the former one if it has no GPS, the detection is turned off or the sport uses no lifts.
- The lift detection no longer uses a course of a lift that was withdrawn.
- You can recalculate and publish segments on installations without map data and in the core profile. Before, the buttons were missing there, choosing “Public” in the edit dialog failed when you saved, and the API answered both requests with `503`. The features `segment_recompute` and `segment_publish` are now always available.
- A change of an activity or a segment during an import or a recalculation no longer leaves segment times of the former state.
- After a change of the period in which a version of a segment applies, all times of the activities in that period are recalculated. Before, a time after the end of the period could remain next to the new one.
- You keep your times on a shared segment if you cannot see it while it is recalculated. Before, they were removed and did not come back when the segment was shared with you again.
- After you change the course of a shared segment or the period of one of its versions, reverse it or restore an earlier version, the times of everyone it is shared with are recalculated. Before, only those of its owner were. When two people recalculate the same segment, each of them gets their own times recalculated; before, the second request had no effect while the first one was running.
- Several recalculations of a segment run side by side. Before, a new one ended those that were still running, and times they had not reached yet stayed out of date. Recalculating only your own times goes before the recalculations for everyone.
- A recalculation of a segment goes on within a few minutes after a server process has stopped in the middle of it or the database was unavailable. Before, it could stay unfinished until the next restart or the next recalculation. It is shown as running until the counts are up to date, and as failed if they cannot be updated for more than 15 minutes or an activity could not be processed after several attempts.
- A segment that you change into a lift counts for all sports, also if it was restricted before. The same applies when `PUT /api/v1/segments/{id}` removes the restriction with `allowed_predicates: null`. Before, the segment kept counting only for the former kind of sport, for example cycling.
- Changes to different segments no longer wait for each other. Before, one with many activities to evaluate again could hold up all others.
- Skadia evaluates a ride with the direction setting that applied when it started. Before, today's setting applied to all rides: if you had restricted a segment to one direction from then on, recalculating it removed your earlier times in the opposite direction. “Recompute” brings them back; you see them in the segments of the activity. The other way round, if you had switched a segment from one to both directions with a new version, times in the opposite direction from before that change disappear with the next recalculation. Both happen too if the earlier setting was a mistake, because Skadia cannot tell.
- The segments of an activity show the difficulty that applied when the ride started. Before, they showed today's, also after the path had changed. Versions from before this update get the difficulty their segment has at the time of the update. If a segment has several versions, a difficulty you enter or correct later appears only on rides since the current one began.
- When you create or edit a segment, the editor offers only the sports that its type allows. Before, saving a standard, trail or lap segment failed after you had chosen “Other”, or after you had changed the type from winter or water sports. If a new type allows none of the chosen sports, the segment counts for all sports of that type instead of none.
- The segment list no longer shows a segment you have just deleted on its page. The sport filter, with unused sports hidden, follows as soon as you create, change or delete a segment. Before, both could stay out of date for minutes.
- Segments can be edited from the list on phones and small windows: the buttons for leaderboard, editing and deleting are visible on touch screens and with the keyboard, and the edit dialog scrolls when it is taller than the window. Before, “Save” could be out of reach.
- The editor of a custom map marker offers "Use map color", which removes the own color of the marker. Saving a marker without changing its color no longer stores the current map color on it, so it keeps following the map. A marker that already got a color this way follows the map again after you choose "Use map color".
- Apps that added data to a recording now appear under Sensors in the device list, marked as an app. You can choose them in activity filters and automation rules, and rules with sensor conditions now also run for activities that used an app. Reprocess older activities to add their apps.
- You can remove the description of a custom map marker. Before, an emptied description was not saved.
- `PUT /api/v1/custom-maps/{mapID}/markers/{markerID}` accepts `"color": null` to remove the own color of a marker, which then shows the map color. Before, `null` left the color unchanged, as a missing or empty color still does.
- Messages are shown in front of the segment editor and of dialogs. Before, the message why a segment could not be saved was hidden behind the editor. On phones they appear at the top instead of covering the buttons at the bottom, and in dark mode nothing shines through them any more.
- When you cut a segment out of an activity, moving one end no longer brings back the other end from before a click on the map, a reset or a change of direction.
- The drift between power and heart rate (Pw:Hr) is shown only for steady efforts with at least 50 minutes of power and heart rate. It leaves out the first 10 minutes, splits the rest by time and counts freewheeling. Before, short, hilly and interval sessions got a value as well, although it mostly followed the change in power there. The colors are gone, because the value alone does not show whether endurance is good or bad. The update removes the stored values, and a background job calculates new ones for steady efforts from the stored recording. Merged activities get the value of the merged recording instead of that of one source. Rules that compare this value apply only to activities that have one.
- Trimming, splitting, discarding a trim and editing the heart rate recalculate the drift between power and heart rate.
- FIT imports keep samples of 0 W. They had been dropped, so freewheeling was missing from the recording. In activities imported earlier the samples return when the activity is recomputed from its original file. Until then Skadia reads a recording that has power but not a single 0 W as if the missing samples were 0 W. This does not apply to merged activities: recompute activities imported earlier before you merge them. For an existing merge, undo it, recompute the originals and merge them again.
- A recording that contains nothing but 0 W is treated as one without a power meter.
- FIT imports keep a cadence of 0, so charts show coasting and standing still instead of a gap. In activities imported earlier the samples return when the activity is recomputed from its original file. Average cadence still leaves out these samples, now also in a selected range in the comparison and, after they are calculated again, in intervals and merged activities. A recording that contains nothing but a cadence of 0 is treated as one without a cadence sensor.
- Power records cover exactly their duration, count freewheeling and count a pause as 0 W after 10 seconds. Activities without a power meter no longer get records of 0 W. After the update a background job recalculates the stored records, training load, segment efforts, detected laps and intervals of every activity with power, which can take a while; until then old and new values are ranked together.
- Average power counts freewheeling for trimmed and split activities, segments, detected laps, intervals and a selected range in the comparison. A background job corrects the stored values of trimmed and split activities, including the second part of a split. An older second part that contains no pedalling at all keeps its values.
- Normalized power, variability index and efficiency factor of a trimmed or split activity follow the part that remains. Before, they kept the value of the whole recording, or the second part of a split had none. Discarding the trim restores the value.
- Charts, route colors and the comparison show freewheeling as 0 W in activities imported earlier. Before, the line had a gap. `GET /api/v1/activities/{id}/streams` returns `power_w` accordingly; `values=stored` still returns the stored samples. Exported GPX, TCX and FIT files contain the 0 W as well if Skadia generates them.
- Normalized power counts freewheeling like average power, but leaves out pauses and dropouts, which had counted as 0 W. If power covers less than half of the activity, the training load is calculated from pace or heart rate instead, if the activity has them. A recording without a single 0 W does not show such a gap, because its missing samples are read as 0 W. Before, normalized power could be too low, missing or 65,535 W, which also distorted the training load.
- The average power of merged activities counts every point in time once, even if the recording has several entries for it.
- The power curve in the training analysis counts freewheeling and pauses. Before, it joined the pedalling sections without the time in between, which made longer durations too high. It also leaves out the parts of a recording that were trimmed off.
- Opening an imported route in the route planner keeps its named waypoints, such as huts, springs or turn hints, and saving no longer drops them. The route planner used to keep only start and finish. Courses that an earlier version imported from FIT files still show only these two.
- Removing a waypoint of an imported route in the route planner keeps the current line of the route, including a detour to a waypoint you have moved. If the line is interrupted there, leads off the ways or is still being calculated, the route planner calculates it between the neighbouring waypoints.
- Removing a waypoint in the route planner while the route next to it is being calculated no longer brings back a part of the old line.
- Updating the elevation data of an old route saves the route as currently edited. Before, segments of removed waypoints could come back.
- The route planner measures everything along one distance, also when a waypoint lies off the ways. The elevation chart marks drawn segments and names way types at the right place, and the marker on the map follows the chart. Before, all of them could be shifted by the approach or by the first part of a way. The distances between waypoints now include the approach and add up to the total.
- Drawing a segment by hand in the route planner replaces its length, elevations, climb and way types, also in a saved route. Before, the route kept those of the calculated segment.
- A saved route with a single segment that has no elevations of its own shows its saved elevation profile again when you open it in the route planner.
- GPX downloads of planned routes with several segments contain the right elevations. Before, every segment started with the elevations of the route's start.
- The route planner calculates with the way costs of customized BadRouter profile files and shows them in the profile editor. Before, it showed the costs built into Skadia and replaced those of the file with them. `GET /api/v1/routing/profiles/defaults/{name}` now also returns the costs of the file, and the snap distance the router uses when the profile sets none.
- The route planner calculates a saved route with the routing profile of that route. Routes saved with a profile BadRouter does not know used the profile selected before; now their sport decides. Choosing a profile no longer calculates the route twice, and a chosen or reset profile follows the current defaults of the server.
- Moving a slider in the profile editor of the route planner calculates the route once, when you let go. Before, every position on the way started a calculation of the whole route. Leaving a number field without a change no longer calculates it either.
- Lines in the route planner always lead to the current places of their waypoints. Before, a line could end at an earlier place when a waypoint was moved again during the calculation, or when a later calculation failed. The planner cancels requests it no longer needs, and a route can be saved once all its segments are calculated.
- BadRouter finds the route between two points on neighbouring sections of ways, such as shortly before and after a junction. Before, it reported that there is no route.
- The ascent and descent of a route calculated by BadRouter include the ways it uses only partly at its start and end. Before, they were missing, so the values could be lower than those of the elevation chart. Suggested loops also count every climb on the way out, not only the difference between two junctions.
- Difficulties, forest and protected areas of a route end at the right point, in their lengths and on the map. Before, a range could count one step of the line too many at a waypoint, and the highlight on the map could stop one step too early or miss a short range. In the API, `to` of a range is now always the index of its last point; before, it was the one after it for some ranges.
- The way types and surfaces of a route calculated by BadRouter cover the whole line, also the ways it uses only partly at its start, at its end and at waypoints. Before, these parts were missing in the bars, the elevation chart and the highlights on the map, and a short route could show no ways at all. The same applies to difficulties, forest and protected areas. In the API, `from_dist_m` and `to_dist_m` of the `segments` count from the start of the line instead of the first junction. Saved routes get the complete details when they are calculated again.
- Suggested loops begin and end at the chosen start, also when it lies beside a way or between two junctions. Before, the line began at the nearest junction and ended at the start or on the way next to it, and its length and elevations did not fit. The list of suggestions shows the same length as the planner afterwards. Its order and labels, and whether a loop reaches your target distance and ascent, refer to these values. When a loop cannot begin there without going back and forth, a long way to it or leaving out a longer part of it, it still begins at the nearest junction.
- The route planner says that a target distance or ascent cannot be reached only when none of the suggested loops reaches it. Before, one loop outside the range was enough. This note and the one about a limited search are now part of the list of suggestions and no longer cover its buttons. On narrow maps the rows of the list wrap instead of cutting off their buttons, and a list that is too high scrolls.
- When the route planner cannot calculate some segments, “Try again” in the notice calculates all of them once more. Before, you had to move a waypoint, and the planner remembered only the last segment unless map data was missing. If the router of a route is not available, the notice says so.
- Routes calculated with BadRouter start and end on the way your point is on. Before, a point near a crossing or beside a parallel way could be moved up to 10 m to another one, which made short routes longer.
- BadRouter calculates direct routes where its map tiles meet. Before, a route between points on both sides of such a border could lead past the target and back, sometimes with a detour of more than 100 m, or was not found.
- The line of a BadRouter route begins with the way the router chose. Before, when the start lay on a long way and another way led to its far end sooner, the line followed the long way.
- On the way at your destination, BadRouter counts the climb up to your point. Before, it counted the climb in the opposite direction. Suggested loops also avoid the way there on the parts of ways at both ends.
- Suggested loops between two crossings that one way joins directly can return over another way. Before, they could come back over the way there even when another way was better.
- BadRouter finds routes over steep hills between two crossings. Before, it could report that there was no route when the profile avoids climbs strongly.
- Suggested loops recognise a way back over the same way more reliably. Before, one that led there and back over a single way could be called a loop, and whether a short tour there and back was offered depended on the direction. Such short tours can now appear more often.
- The elevation profile of a BadRouter route with several legs no longer runs back or leaves a gap where two legs meet. The end of the profile and the distances of the ways fit together.
- The assistant gets the length of a suggested loop with the way from your start to the first path. Before, it could say that a loop reaches your target distance and name a length that does not. In the API, suggestions have this length as `total_distance_m`.
- The values at the crosshair of the elevation chart in the route planner use the number format of your language and your units, like the axes.
- The values at the crosshair of the charts for health, training and statistics are rounded and use the number format of your language and your units. The bar charts of the distributions show distances and times in your units on the axis too, instead of metres and seconds, and the times in zones and in the distributions have their marks at whole hours or minutes.
- On the map in Tracks mode, the highlighted track follows the pointer at once when you move quickly through the list of activities at a spot. Before, the map highlighted every track you passed one after the other, also after the pointer had stopped.
- On phones, the buttons at the top of the main map, the place search, the undo buttons and the zoom buttons no longer cover each other. Next to an open side panel, buttons and search are hidden when there is no room for them.
- On the main map, the panels “Custom maps” and “Assignment” are below their buttons and fit the screen on phones. Before, their left part was cut off there, and when both were open, one covered the other.
- On phones, the route planner folds its panel away when it has found suggested routes, so the list and the routes on the map are visible.
- The marker on the map follows the elevation chart of the route planner exactly, also where segments have no elevations. Before, it jumped to the edge of such a gap, and selecting part of the chart there showed the wrong section of the map.
- Removing a waypoint in the route planner calculates the route between its neighbours instead of leaving a gap. Reordering waypoints calculates only the segments between new neighbours and keeps the others, including drawn ones. Way details of the whole route, such as the share of forest, are shown again once they are known for every segment.
- The elevation profile in the route planner follows every change of the line. Before, a saved route that you shortened could keep its longer profile, also after saving, when one of its segments had no elevations, and drawing one segment hid the elevations of the others. Where a segment has no elevations, the chart shows a gap, and the planner loads elevations for every segment that comes without, also in routes that are not saved yet.
- Segments drawn by hand in the route planner stay as drawn when you move a neighbouring waypoint, change the profile or switch the router; their end follows the waypoint. Before, each of these replaced the drawing with a calculated route. Removing the waypoint between two drawn segments joins them, and a drawing that you put back on ways stays until the new route is there, or when there is none. A segment you draw no longer counts the way details of the route it replaces, and the highlights behind a drawing keep their place when you change it.
- A right click in the route planner only opens the menu of a line or removes a control point. Before, it also inserted a waypoint, or moved the point under the mouse. A click on a point without dragging it no longer moves it either.
- Saving a new route in the route planner stores its distance, climb, elevation profile, way details and router, as updating a route already does. If only the tags cannot be saved, the planner says so, and saving again adds them instead of creating the route a second time.
- The route planner asks for the sport before it saves a new route that has none yet, for example one that starts from an imported route without a sport. Before, saving failed.
- If an imported route without a sport gets one elsewhere, for example in another tab, while it is open in the route planner, the planner offers to reload it when you save. Before, saving failed each time.
- The route planner tells you when updating a route fails, or when it cannot load the elevations of an old one again.
- If a route you have just created in the route planner is changed elsewhere, for example in another tab, the planner tells you when you save it again. Before, it overwrote the other change. The message disappears when you go on to plan another route; its “Reload” used to replace that one.
- The map no longer moves when you save a new route in the route planner.
- With the keyboard, you stay in the panel of the route planner after a button in the notice about a failed calculation, such as “Try again”. Before, the next Tab started at the top of the page.
- The highlights for forest, protected areas and difficulty start at the right point on routes with several segments. Routes that are already saved need a recalculation.
- Saving a route after removing a waypoint no longer gives a later waypoint the name of a removed one, or a segment the approach and elevations of another.
- The API returns the correct `route_schema_version` after creating or changing a route. After saving changes to an existing route, the route planner no longer treats it as one in an old format.
- Open charts take on the new colors when you switch between light and dark.
- Your own map overlays keep their place in the layer list when the map is opened again.
- The layer list of the main map no longer opens partly outside the window when only a few base maps are offered or the window is narrow.
- Map overlays below the activities stay below the tracks while a route is planned. In the views without activities and in Terra incognita they follow the order of the layer list.
- On narrow screens the buttons at the lower edge of the main map no longer cover each other or the sources of the map. The sources can be folded away there and make room when the map is moved.
- The choice of the map, the view modes and the suggested routes stay at the lower edge of the main map when no visible map or layer names a source, for example with a base map of your own without one. Before, they were moved out of view.
- The forms for map layers can be scrolled when they are taller than the window, so the button to save stays within reach.
- The track preview in the photo gallery shows the map attribution below the map, so a long one is no longer cut off.
- Personal exports preserve separate originals with the same filename and keep each file's companion metadata with it. Restore accepts the new layout and unambiguous older native archive layouts.
- Offline map tiles no longer return intermittent `503` errors when concurrent requests evict a cached archive before its reader acquires it.
- Maps that are already open show a changed tile address, zoom range or attribution of their base map without reloading the page. Position and unsaved edits are kept.
- Emptying the attribution or a zoom limit of a map layer is saved. Before, the old value came back. The forms also point out zoom levels that cannot be saved and explain why the server refused a layer.
- The limit for your own map layers also holds when several are created at the same time. Before, such requests could exceed it.
- Regional base maps are no longer replaced by the offline map just because their server has no tile for the whole world.
- Base maps whose server does not name the image type of its tiles are no longer replaced by the offline map.
- The settings no longer replace the default map while it is switched off or cannot be loaded.
- A built-in map that an administrator renamed shows its new name on the main map too.
- Settings sliders also save changes made by touch or keyboard. Analysis, photo and import settings that cannot be loaded are locked and offer a retry, a failed save is reported, and leaving a threshold field empty no longer stores 0.
- Training zone bounds can be typed without the value jumping back or moving the following zones. A bound that cannot be saved is marked while you type.
- `GET /api/v1/activities/{id}/streams` applies the same activity time window to effective measurements whether the activity ID uses uppercase or lowercase letters.
- Statistics count a merged activity once. Totals, yearly overview, active days, streaks, Eddington number, distributions, personal records and training load no longer include the original recordings behind it, and merging or undoing a merge schedules a training load chart refresh (#546). The same applies to the running form baseline, the maximum heart rate estimate and training clusters.
- Garmin imports now tell apart running and trail running shoes, road, mountain and gravel bikes, skis and electric bikes, however the export spells the type. If the export names no default sports, the type decides which sports the gear is suggested for. Rackets appear as other gear.
- Garmin imports find the gear used on an activity in more exports, including those that spread it over several files. Gear from an older export is recognised when a newer one adds another identifier for it, instead of being created a second time.
- Importing Garmin gear again corrects the type and electric setting of gear added by earlier versions, once per item. Types you choose after this update stay. If you had already changed an item back to exactly the type earlier versions assigned, the import cannot tell and corrects it as well.
- Imports no longer add gear again that you removed from an activity or replaced with another item, not even when the recording is replaced. This applies to gear removed after this update. Assign the item again to lift the block. Automation rules still assign gear as configured.
- Importing Garmin activities again adds the recorded gear to activities that have no gear at all. Activities that already have gear keep their list, even if it is incomplete, unless the recording is replaced. That also happens automatically when the new file holds more sensor data. The option to ignore existing activities skips this step.
- Strava gear imports recognise gear and parts you merged or renamed, whatever their order in the export. They no longer create such an item again or link two entries to the same item. If several items fit, the entry stays open.
- The result of a Strava gear import names parts it could not match to exactly one item. Before, they were counted as skipped.
- Restoring a data export no longer drops the activity links of Garmin gear whose type or name has changed since the export.
- After a recording group is dissolved, the original recordings behind a merged activity no longer count again. Gear totals of groups dissolved before this version are corrected with the next change to the gear or its activities.
- The chat assistant counts a merged or grouped activity once in statistics, period comparisons, records, segments, visited places and searches.
- When training load refreshes overlap, a new refresh waits for the one already running. After a change of which activities count, Skadia tries again every minute until the other one is finished.
- Merging duplicate gear reports an error when it fails and requests a list refresh. Accepted UUID spellings are normalized, and concurrent assignment changes return `409 Conflict` so the merge can be retried.
- Adding or swapping a component, or saving it in the gear form, rejects an invalid parent. A replacement keeps its selected gear-type preset.
- Deleting a parent component clears its children’s parent links. Deleting its gear removes components on that item; linked children on other gear remain.
- Restoring a data export keeps the link between a gear component and its parent component, whatever their order in the export.
- Saving a gear item together with components added in the edit form no longer fails with a server error.
- Webhooks, downloads from a file link and language model endpoints reach a server with several addresses even if the first address does not answer.
- Activity duration now includes pauses from start to finish, including long breaks between recorded sections. Trimming, splitting, merging and recalculating activities use the same time boundaries. Generated FIT and TCX files keep the full duration.
- Operating hours of gear and components now count the device timer, or moving time when no timer was recorded, instead of the duration with its pauses. Totals can therefore drop the next time an item is updated, which also affects cost per hour and automation rules. Service reminders based on operating hours can appear later.
- The usage of a part since mounting is shown as a minimum if its mounting date is not known. Rides before its position was recorded count as well if it stayed mounted, so a reminder to change the chain can come earlier.
- If you state how much of a starting value belongs to the current maintenance interval, the workshop refuses an amount that contradicts your recorded activities and accepts a value rounded for display. An amount you leave as it is no longer blocks the correction of another one.
- A usage counter that does not include the starting value also points out missing readings from before that value. Before, it could appear complete.
- Deleting a leg of a multisport activity updates the totals of the whole activity. Recalculating a manually entered multisport activity keeps its values.
- Discarding the edits of an activity restores its trimmed parts even when the original file is no longer available.
- Trimming or splitting an activity that was itself split off another one takes the timer and its pauses from the original file also if that file was stored only after the split.
- The reprocessing page shows how many activities could only be processed in part because their original file is missing, and which steps were skipped.
- Strava imports check privacy zones before importing activities. An unreadable or ambiguous zone file, including one that lists the same address with different areas, stops the import. Existing zones with the same name stay unchanged.
- A Strava export in a language Skadia cannot read stops with an explanation instead of finishing without any activity. The import page names the readable languages, German and English, and where to set the language before you request an export. Scanning such an export answers `422` with the code `import_unsupported_language`.
- Strava imports recognise commutes in exports of any age. Reprocessing the sport of an activity keeps its commute setting.
- Strava imports keep the title and commute flag of a recording with several sports, count it once in the result and no longer store its file again with every import.
- Strava imports recognise activities that share a recording also if the export has a file of its own for each. Before, the sport of one of them could replace the sport of the whole recording. The earliest activity creates the recording, whatever the order in the export. If the times of the others do not divide it, they are not created; the import history names the reason, and when the recording is created, the import result lists them.
- Strava imports read decimal numbers such as `0,125`, dates that start with the day and the maximum heart rate from either of its two columns. Recordings without GPS show the local time of the device, and an activity without a recording file is no longer marked as indoor for that reason. Recordings are stored under their own file name, without the folder and the `.gz` ending of the export.
- Strava imports tell routes with the same name apart, recognise a renamed route and take the sport of a route from its file.
- Strava imports no longer attach a photo to the last of several activities that list it. Its time decides instead, or you choose the activity in the import queue. Repeated imports no longer add a photo to the queue that already waits there or belongs to an activity.
- Imported GPX recordings with heart rate now also have a maximum heart rate.
- Garmin and Strava export jobs show localized errors with the affected item number where available. Export, hot folder, upload and URL history entries omit source names. Strava imports also report gear files they cannot read.
- Garmin course imports find courses in the current and older export layouts, keep distinct courses that share a name when course IDs are missing, recognize road cycling courses and store named course waypoints, also from FIT files. GPX exports contain them, but the route planner does not show them yet. Courses you imported earlier do not receive waypoints afterwards.
- Segment files from Garmin exports, uploads, URL imports and the hot folder are stored as private one-way segments and matched with your existing activities. A file is skipped if one of your segments, or a public or shared one, already covers the same course in the same direction for the same sport group in its currently active version. Rolled-back and future versions do not prevent importing a new course.
- Creating a segment, changing its course or sport, and publishing it is faster, most of all if the database runs on another machine.
- Recalculating a segment is much faster when many other segments are nearby. Ranks and target observations are refreshed for all efforts after each batch and at completion.
- Choosing the sport of a recording group or a merged activity also answers open questions about it in the import queue.
- Reprocessing an activity keeps a sport that you choose while it is running.
- Choosing the recorded sport while the import queue asks about it counts as your answer, so later imports do not change it or ask again. The second part of a split activity keeps a sport you chose, and an open question is asked for both parts.
- An import that completes an interrupted Strava import of a recording with several sports counts it as imported instead of skipped.
- The steps of the import page fit on phones.
- A sport question you have answered does not come back when you import the same Garmin, Strava or Komoot activity again.
- Recalculating activities from their original file keeps the subtype and the electric, indoor and virtual settings that a connected service added.
- Importing a route with elevation data again recognizes the identical route right away.
- Garmin activity imports find the Garmin Connect ID of multisport recordings and of files whose start time differs slightly from the export summary. Recordings of two devices on the same ride stay separate. Only an unambiguous recording receives the summary’s ID, gear and activity type.
- Garmin imports of multisport activities respect the date filter, link the recorded gear to each leg, also to legs without gear when you import them again, and no longer store another copy of files that were already imported.
- Scanning a Garmin export counts the activities you already have correctly.
- Scanning a Strava export with many photos and videos is faster.
- Hot folder, upload and URL imports report file, storage and download failures. URL downloads return HTTP 502 for upstream failures and HTTP 413 for files over 100 MiB.
- `POST /api/v1/upload/media` returns HTTP 413 instead of 400 for files that are too large. Uploading an export returns HTTP 503 when the server cannot reserve storage for it, instead of reporting an invalid archive.
- Multipart restore uploads cannot start after expiry. Cleanup of expired uploads leaves started imports untouched and retains failed cleanup attempts for retry.
- Routing segments whose format does not match the lookup file `lookups.dat` are no longer downloaded. Before, such a segment was stored and every route through it failed. A present segment of that kind is downloaded again and replaced as soon as a matching one is available; until then it stays and the area names the cause when it checks for updates.
- The chat assistant no longer reports routing segments as available when BRouter cannot read them.
- `scripts/brouter-download-segments.sh` downloads segments again. It used file names the server does not have. It now runs in the API container, checks the format of each segment and replaces segments BRouter cannot read.
- `scripts/setup.sh` no longer stops before it writes `.env` if `flock` is missing, as in Git Bash or on macOS with Bash 4 or newer. Without `flock`, setup only skips the git hooks, which contributors need.
- The database starts on a new installation with rootless Podman, when `scripts/setup.sh` runs as root and for users with a number other than 1000. Setup gives an empty database directory to the user of the container and never changes one with files. With rootless Docker, mapped user numbers or Docker Desktop on Linux, or if Docker does not answer or runs on another machine, it changes nothing and prints a notice.
- After you change the storage backend, `scripts/setup.sh` shows storage migration commands that work. The commands it showed before could not start the migration in the API container.
- `scripts/setup.sh`, `scripts/compose.sh` and `scripts/init-garage.sh` read quoted values and values with a trailing comment in `.env` correctly. Before, quotes and comments counted as part of the value, so setup could reject such a setting or replace it. Setup also keeps the quotes and comments of values that stay the same, except empty ones. If `.env` defines a key more than once in different ways, setup and `scripts/init-garage.sh` now stop and name the key.
- Stopping `scripts/setup.sh` before it has all answers no longer changes the configuration. Setup now replaces `.env` once, after the last setting and the Compose check, directly followed by `garage/garage.toml` and the HTTPS redirect of the bundled proxy. Before, Ctrl+C, a closed terminal or an error during `--reconfigure` could leave a mix of old and new settings, for example a new S3 access key with the old secret key. Setup also stops if `.env` was changed by something else while it was running.
- `scripts/setup.sh` writes a `GARAGE_RPC_SECRET` or `GARAGE_ADMIN_TOKEN` with an `&` into `garage/garage.toml` as it is. On Bash 5.2 and later, a part of the template appeared in place of the `&`.
- `scripts/setup.sh` and `scripts/init-garage.sh` read the storage settings in `.env` like the API does. The address of the bundled Garage may be written with capital letters and several slashes at the end, and an address that is only set in `GARAGE_ENDPOINT` is kept instead of being replaced by the default. If `SKADIA_STORAGE_MODE`, `STORAGE_BACKEND`, `SKADIA_S3_PROVIDER` and the address contradict each other, setup stops, changes nothing and names them. Before, it silently switched to one of them. With `--reconfigure` your choice of the storage resolves the contradiction.
- `scripts/setup.sh --quiet` accepts external S3 without bucket names and with credentials that are only set in `GARAGE_ACCESS_KEY` and `GARAGE_SECRET_KEY`, like the API. Without bucket names, the API and Compose use `skadia-originals`, `skadia-exports`, `skadia-imports` and `skadia-offline-map`.
- `scripts/setup.sh` and `scripts/init-garage.sh` choose the same credentials for the bundled Garage as the API. If they are in a file named by `GARAGE_ACCESS_KEY_FILE` or `GARAGE_SECRET_KEY_FILE`, the reference is kept and the content no longer copied into `.env`. If such a file is empty or holds a placeholder, both scripts stop; before, they could generate a new key and replace the existing one in `.env`.
- Switching from the bundled Garage to local storage with `scripts/setup.sh --reconfigure` keeps everything `migrate-storage -target=local` needs to read the stored files. Before, the address, region and credentials were lost if `.env` relied on the defaults or on `GARAGE_*`, and the migration stopped because it had no source. After a complete migration, empty `S3_ENDPOINT` and `GARAGE_ENDPOINT` in `.env`: as long as an address is set, the API reports that it is not ready when Garage no longer runs.
- `scripts/setup.sh` asks again if it does not accept an answer and says what it expects. Before, a typing error often counted as the default, for example `q` at the storage question as local storage, or ended setup. If the answers end before the configuration is saved, for example in a script, setup says so and changes nothing. Scripts that answer the questions have to use the numbers shown and `y` or `n`.
- Pressing Enter in `scripts/setup.sh --reconfigure` keeps the configured registration mode, database storage type and SMTP settings, and suggests S3 storage also for older installations that only set `STORAGE_BACKEND=s3`. Before, it reset registration to invite-only, for example. A value you set for `GDPR_ARTIFACT_BACKEND` stays, except `s3` after a switch to local storage. For external S3 without `S3_FORCE_PATH_STYLE`, setup suggests `false`, which the API uses. The summary shows SMTP settings that did not change instead of “not configured”.
- Sensors keep their entry and their own name when the weekly cleanup of unused devices runs while an activity is being imported or reprocessed. Merging two devices takes over the later last use, and an import at the same moment no longer loses the device.
- A new S3 key, SMTP password or administrator password entered in `scripts/setup.sh` takes effect if the old one was in a file. Setup now also removes the reference to the file, such as `S3_SECRET_KEY_FILE`, which the API prefers to the value in `.env`. Pressing Enter keeps the file. After a switch from the bundled Garage to external S3, setup asks for the keys of the provider and no longer suggests the ones of Garage.
- The next steps `scripts/setup.sh` shows after a switch between local storage and the bundled Garage start Garage before the migration if it does not run yet. Before, the migration to local storage could not read the stored files after Garage had been stopped. After that migration, a further step stops Garage, which is no longer needed.
- `scripts/setup.sh --quiet --reconfigure` keeps the configured deployment mode, profile, storage, registration mode and database values, and only fills in missing ones. Before, it reset them to the defaults, for example S3 to local storage. To change them, run it without `--quiet`.
- `scripts/setup.sh --reconfigure` keeps the database settings (`POSTGRES_*`) in `.env`. Before, it replaced your own values with its defaults, even if you only pressed Enter. The values that depend on the disk change only if you choose another disk type. New values are chosen to fit into `POSTGRES_MEM_LIMIT`. Before, setup could add shared buffers larger than the container is allowed to use.
- `scripts/setup.sh --reconfigure` no longer switches from external S3 to the bundled Garage directly. Before, it kept the address, region and credentials of the provider for Garage and listed no migration of the stored files. Setup now explains the way through local storage and asks again. Settings of a provider that are left in `.env` next to local storage are not used for Garage; it gets its own address, credentials and bucket names.
- After a switch from the bundled Garage to external S3 or a change of the S3 address or a bucket, the summary of `scripts/setup.sh` says that the files stored so far stay at the old location. Before, nothing pointed this out.
- `scripts/setup.sh` offers the initialization of the bundled Garage again if it generated a new access key, and lists it in the next steps if you skip it. Before, it relied on an earlier initialization, which does not know the new key. If you stop setup at this question, it still shows the summary with the generated secrets, because the configuration is already saved. The summary no longer shows an existing Garage secret as generated.
- If you skip the administrator account in `scripts/setup.sh --reconfigure` although `BOOTSTRAP_ADMIN_*` is set in `.env`, the summary says that these settings stay. Before, it said that the first user in the browser becomes administrator.
- Skadia no longer overwrites a routing segment, or sets it aside, that `scripts/brouter-download-segments.sh` or `scripts/brouter-build-segments.sh` puts in place while Skadia works on the segment of the same tile. If another program changes a segment while Skadia downloads or builds it, Skadia keeps that segment instead of its own result. Segments of cells that need none are still removed. The programs coordinate through hidden `.<tile>.rd5.lock` files in the segments directory. Where the file system refuses file locks, they work without them as before; some network file systems lock only on one host, so programs on different hosts are not coordinated there. `scripts/brouter-build-segments.sh` still replaces segments without checking them.
- Health imports keep the better value when several files cover the same day. Values you confirmed always stay. Otherwise the platform export wins over device files, except for the resting heart rate of the day on which the export was made. Both win over entries you did not confirm. A newer export replaces an older one, and gaps are filled. Values stored before this update stay until a better one arrives; import the full export again to renew them.
- Garmin health exports keep the daily resting heart rate apart from its seven-day average, use the last training load of a day and take the drinking amount from the daily total. Weight and blood pressure times take clock changes into account. Health data from device files are also found in an export that was unpacked without its outer folder.
- A night from a device file keeps its sleep stages when the file contains two stages for the same time. Before, all stages of that night were missing.
- Weight, oxygen saturation and training readiness from device files count for the day in the time zone the file contains, or else in your time zone. Before, readiness could be on the day before or after. Import the files again to correct stored values; readiness that an earlier import put on a wrong day stays next to the correct one.
- Readiness and training load in Garmin health exports count for the day as written, also when the calendar date contains a time offset. Before, they could move to the neighboring day; values that an earlier import put there stay next to the correct ones.
- Oxygen saturation from device files no longer contains zeros for missing readings, and a series without a recorded interval keeps all its readings. Values stored before this update stay as they are.
- Sleep from device files counts for the day of waking, like in the platform export, so both complete the same night. If several sleeps end on one day, the longest one of the export counts, or without an export the longest one of the device files.
- The weight analysis includes the weighings of the last day. Weight and blood pressure charts show each reading on the day it was taken in your time zone. `GET /api/v1/health/weight` and `GET /api/v1/health/blood-pressure` contain the new field `calendar_date`.
- `POST /api/v1/import/health-data` no longer stores readings with a time in the future or before 1900. It answers `200` and lists their values in `not_stored`. A resting heart rate with an unreadable date gets `400` instead of `500`.
- The stress, SpO₂ and glucose charts show each value on its day in your time zone, or in the one its device file or activity contains. The glucose chart includes the activities of the last day and shows days instead of timestamps. `GET /api/v1/health/stress`, `GET /api/v1/health/spo2` and `GET /api/v1/analytics/activity-glucose` contain the new field `calendar_date`; the last one returns `started_at` in RFC 3339 format.
- Date ranges such as "last 30 days", "this month" and "last year" on the dashboard and the analysis pages start from the current day in the time zone of your account, not from that of the browser.
- The selection of a custom date range opens within the screen on phones, tablets and small laptops. Before, a part of it was cut off on the left, on phones most of it.
- A weight without a BMI of its own, for example after a correction, shows the one that follows from the height in your profile, or without a height from the imported BMI in proportion to the weights.
- Insights show unusual values of resting heart rate, HRV, sleep score and SpO₂ with their usual range, newest first, and correlations between sleep, HRV and training load. Before, both lists always stayed empty.
- The training load projection, trend changes and the chat assistant use the load over all sports instead of mixing it with the values of single sports.
- The training load projection takes today as the current day. Before, it read the stored curve up to 90 days ahead, where it assumes no training: your current fitness was far too low and the trend almost always fell. Correlations no longer include the load of the next 7 days, and trend changes are looked for only up to today. Choose “Refresh insights” under Analytics → Insights once to replace the stored projection and correlations; trend changes are not calculated again by this. Readiness no longer counts coming days as training history. A few days without a workload ratio, for example after a week of rest, can now lower its confidence.
- The chat assistant takes the training load of today as the current one, not the end of the curve in 90 days. It reports the same acute-to-chronic workload ratio as the analysis, the last 7 days against the 28 days before, and none if there was too little training in the 28 days or none in the last 7.
- The weekly summary in the calendar shows fitness, fatigue and form of today for the current week instead of a forecast for its Sunday without further training.
- The HRV analysis also shows seven-day averages that only device files contain and draws the baseline range at the right height, and the tabs of the analysis pages can be scrolled on narrow screens instead of running under the filter button.
- The name and description of a segment can be saved in the edit dialog without creating a new version, and a description can be removed. The dialog also keeps the surface of standard and lap segments, saves other changes and closes before it asks to publish, and can publish a shared segment.
- Restoring an earlier state of a segment keeps its current visibility.
- The number of public entries in a collection is always current, also after a segment, a course from a route or a collection in it changes its visibility or is deleted.
- A new version of a course published from a route is matched by the type and sports of that route instead of those of the version before it.
- `POST /api/v1/segments` returns the stored `bidirectional` and `course_kind` of the new segment.
- The second part of a split activity is recognised as a GPS activity and appears in the heatmap, unless it is virtual or excluded. Parts split earlier do not change.
- When you choose the sport of a group of recordings or mark it as virtual, also while merging them, the heatmap, records and library files of its recordings follow.
- Publishing a route as a course answers with `400` instead of a server error if no course accepts its sport.
- Processing a manually entered activity again keeps a description you changed or removed. Descriptions removed before this update cannot be told apart from missing ones, so they come back once.
- Building routing tiles stops with an error when the surroundings data of an area is damaged. Before, the tiles lost the weights for forest, water, noise and traffic without a message. The existing tiles stay in use.
- Equal best efforts keep their rank: the earlier one ranks first in personal records and in activity details. Before, their order could change from one request to the next.
- The bulk rename for all accounts releases its lock when the client disconnects while the rename starts. Before, later bulk renames could report a rename in progress until the database connection that held the lock was closed.
- Merging duplicate equipment keeps the duplicate's receipts and documents, chain rotations, setups, component installation history, swap events, segment efforts and automation state, and takes over its purchase price, purchase date and provider link when the kept item has none. An activity that uses both items keeps one entry and counts once. Merges that would need a decision, such as two different purchases or two active components in the same slot, are rejected instead of discarding data.
- Automation rules and running imports that referred to a merged duplicate now refer to the kept item. A merge is rejected and names the rules to edit first when a rule would change its meaning, for example because it names both items or excludes the duplicate. Equipment usage rules with confirmed notification or webhook delivery have to be confirmed again after the merge; the merge lists them.
- Equipment with components that have a purchase date or a mounting time loads again on the equipment detail pages and when a setup is captured, instead of failing.
- When you look at your parts on an earlier day and add an entry to one of them, the form starts with that day instead of today.
- The maintenance filters of the parts list also find parts that were mounted earlier but no longer are.
- When you record maintenance, the choice of tasks no longer offers chain rotations.
- An assembly such as a wheel shows all its parts on the selected day, also in storage. While the parts load or if that fails, the page says so and lets you try again instead of showing an empty assembly.
- You can record a new reading from the wear warning of a part in the parts list.
- Opening a PDF receipt or document in the gear documents no longer reloads the preview over and over. If a preview cannot be loaded, it now says so and the document can still be deleted.
- Replacing a component through `POST /api/v1/gear/{id}/components/swap` mounts the new component in the named position.
- Repeating a request with an `Idempotency-Key` no longer creates a second item when the earlier request cannot be checked; the request is rejected instead.
- Merging or splitting activities keeps shoes, helmets and open gear suggestions.
- Equipment lists, details and chain rotations show the new distances right after activities are merged or a merge is undone.
- Renaming your library files no longer gets stuck when the request is interrupted right after it starts. Before, the rename could stay marked as running, and every later rename of the account reported a rename in progress.
- The stream clean-up for administrators can start its next batch as soon as the previous one is reported as finished. Before, the next batch could fail with a message that another run was still active.
- Merging activities no longer fails completely when only the title, tags, rejected lifts or a derived value cannot be copied. The merged activity is saved and a warning names what is missing. Tags that cannot be copied are left out completely, so the displayed tags always match the tag filters.
- Undoing a merge now happens completely or not at all. If it fails, the merged activity, its source recordings and all files stay as they were, and undoing can be repeated.
- The hint for a narrowly missed record shows the difference in the right unit for longest distance, longest duration, most elevation gain and biggest climb. Before, it appeared in watts.
- Starting a recalculation, a backfill or an import in the background no longer goes wrong when the connection drops at that moment. Before, the app could report an error although the job had been created, and that job then stayed marked as running.
- A rename of your library files that could not run is now shown as failed instead of completed, and it no longer stays marked as running when its final status could not be saved at the first attempt.
- The search for duplicate recordings, the enrichment of map data, the maintenance after an elevation data import, the enrichment backfill, the recalculation of your best efforts and most recalculations that were resumed after a restart now try again when saving their final status fails. Before, such a job could stay marked as running, be shown as interrupted or run a second time.
- Selecting tracks on the map lists a group of recordings once, with its primary recording. Before, a trip recorded by two devices appeared as two activities. `POST /api/v1/activities/track-previews` answers the same way, and the new field `track_ids` names the requested activities an entry stands for.
- A sport picked from the list of the dialog for a sport type conflict no longer keeps electric assist or indoor from the sport it replaces. A virtual activity stays virtual unless you switch that off in the dialog.
- The import queue names GPX and TCX files as the source of a sport instead of “Unknown source”.
- The preview of a track on the map leaves out the distance and the duration if the activity has none, instead of showing them empty.
- Import errors in the import queue no longer offer to try again. The button did nothing, because the original file is not stored there. The entry now says to import the file again.
- The preview of a document of a gear item fits the width of a phone.
- If the PDF viewer cannot be loaded, the preview of a document says so and that you can still download the document.
- The preview of a document can be used with the keyboard: the focus moves into it, stays there and returns when it closes.
- A sport type conflict in the import queue whose activity no longer exists can be discarded.
- Photos you uploaded without a capture time or without exactly one matching activity can be assigned in the import queue. Before, this ended with an error.
- After you answer a sport type conflict, the activity, the activity lists and the import queue show the result at once.
- The time window of the search for fusion candidates stays between 1 and 120 minutes. `PUT /api/v1/settings/import` stores 30 minutes instead of a value outside of this range, and a value outside of it that was stored before counts as 30 minutes.
- Notifications about fusion candidates count only those that are left for you to decide. Before, they also counted recordings that were grouped automatically, and the page of the candidates could be empty.
- A group of recordings no longer disappears from the activity list when a merged activity in it is merged again with a recording outside the group. Before, an original hidden behind the merged activity could become the primary recording. Existing groups keep their primary recording until their members change.
- The training load is updated after every change of a group of recordings: when recordings are grouped, one joins, another becomes the primary recording or the group is dissolved. Before, the curve kept the old values until the next import.
- A recording that is imported after the other recordings of a trip were merged joins the group of the merged activity if both cover the whole route. Before, it was not compared if it was the only recording without a merge. The merged activity stays the primary recording and does not change.
- A dismissed recording is no longer grouped automatically with the result of a merge when it was dismissed for one of the merged recordings. The page of the fusion candidates offers the two for you to decide. After undoing the merge, the candidate stays dismissed; before, it appeared again.
- Open decisions keep their order after you answer, undo or refresh. Decisions with the same overlap are sorted by trip date, newest first.
- The page of the recording groups and the page of a group no longer scroll sideways on a phone when titles are long or a group has several sports.
- "Refresh list" on the page of the recording groups also reloads the open decisions and their number, and it is there without any group too. Before, it reloaded only the groups.
- API instances that start at the same time apply pending migrations one after the other. Before, two of them could run the same migration. Instances of an earlier version do not take part.
- A migration that the database server aborts to resolve a deadlock now runs again. Before, the upgrade stopped right away and left the database marked as dirty. If the deadlock keeps returning, the upgrade stops as before.
- The documents of an item load again if one of them was saved with an amount that is not a number, which the API accepted in earlier versions. The amount is removed, the document stays. Restoring an older data export does the same and says so.
- Impossible values that earlier versions stored, such as an infinite distance from a faulty file or a service date without a calendar day, no longer keep the totals of an item from being updated. The value counts as unknown, the activity or part still counts, and a service is dated to the day it was entered.
- A multisport activity can no longer become part of another multisport activity. The dialog asks you to dissolve it first. Before, its parts had two activities above them, and exclusions and totals did not reach them.
- After you dissolve or delete a multisport activity, its parts stay out of the statistics and the heatmap if you had excluded the whole activity there. Before, this choice was lost. When you combine activities that are all excluded, the new multisport activity is excluded as well.
- If you leave a multisport activity out of the heatmap, its parts no longer appear there either. A merged recording appears once instead of together with the recordings it was made from. The heatmap updates itself after the upgrade.
- If you exclude an activity from statistics and include it again, its best efforts are back at once. Before, they were calculated again, and a new best effort could be missing until then. The parts of an excluded multisport activity no longer appear among the best efforts either. Best efforts missing from earlier are calculated in the background after the upgrade.
- Activities excluded from statistics and the parts of an excluded multisport activity no longer hold personal records in the analysis and no longer affect the power curve or the records the assistant names. The power curve also no longer takes in the other recordings of a merged or grouped activity. A new detection of the maximum heart rate leaves the same activities out, but keeps a higher value detected before. If the personal records cannot be read, the API answers with an error instead of leaving some out.
- Activities excluded from statistics and the parts of an excluded multisport activity no longer count as visits in the summit collection, and the map no longer marks their summits as visited. The list of visits of a summit, the suggested map areas and the places the assistant names follow. A merged recording counts one visit instead of one more for each recording it was made from.
- The map layer with visited stops shows the restaurants, cafés, alpine huts and similar places where you stopped for at least 15 minutes. Before, it was always empty. Stops of activities excluded from statistics are left out. The assistant uses the same list and now also finds ice cream shops and food courts.
- Activities excluded from statistics and the parts of an excluded multisport activity no longer count on segments: they have no rank and no personal record, are not among your times, and are left out of the number of efforts and riders. The next time moves up. Excluding the primary recording of a group leaves out its other recordings as well, and a merged recording counts once instead of together with the recordings it was made from. The page of the activity still shows its times. The counts of all segments are calculated again in the background after the upgrade. Stop all old API instances before the update, otherwise the counts may still include excluded activities.
- If several devices recorded the same activity, only one of them counts on a segment: the primary recording, or, if it has no time there, the one that started first. All its laps count, and so do both runs of a duathlon. Before, two times appeared on the leaderboard as soon as the devices differed by a second, and the better one was your record. A filter for sport, gear or e-bikes no longer brings the other device back. If the primary recording is missing laps, choose the more complete one on the page of the recording group. Counts are calculated again in the background after the update, also for times that others no longer see. Stop all old API instances before the update, otherwise counts may keep the old rules until the next change.
- If you change who can see an activity, the ranks and the number of efforts of its segments follow. Before, they stayed as they were until the segment was calculated again for another reason.
- A rule with the rank on a segment as its condition compares only with times that count. The times of the activity itself always take part, those of the other recordings of its group never do. A rule that excludes your best time therefore finds the same rank for this activity when it runs again. It then also finds the next best time, which has moved up.
- The assistant counts a time on a segment once if several devices recorded the ride, also finds times only the second device has, and no longer names times that a newer calculation has replaced.
- A multisport activity is virtual only if all of its parts are. Before, one virtual part was enough. Existing activities are corrected with the update.
- Activities excluded from statistics are now also left out of the yearly overview, active days and streaks, running form, the comparison of heart rate variability with training load, the number of activities of a workout, activity clusters, the weekly totals of the dashboard and the calendar and the sums of the assistant. If you exclude a multisport activity, its parts do not count there either. The calendar and the dashboard still show excluded activities, and the assistant still finds them and can change them.
- Statistics count a multisport activity once. Before, the whole activity and each of its parts counted, which made the totals, the yearly overview, the year comparison, the Eddington number, the distributions, the zones and the training volume too high. Distance, elevation, calories and training load are now the sum of the parts that count. The time is that of the whole activity including the changes between the disciplines, or the sum of the parts if some are left out. Each sport contains only its own parts, and a duathlon with two runs counts once for running. Gear entered for the whole activity counts for the parts without gear of their own.
- Filters of the analysis treat a multisport activity as one activity. Sport, gear, heart rate, power, pace, intensity and the settings electric, indoor and virtual select the parts that match. Date, time of day, country, tags, commute and race select the whole activity, the last five as soon as any of its parts matches. Limits for distance and elevation apply to what is left: from 50 km on you find a triathlon of 52 km, but not together with the sport cycling if the bike part is 40 km long. The sport multisport selects all parts.
- The commute filter of the analysis also finds activities that are marked as a commute but lack the tag for it.
- Filters of the analysis for tags, commute, race, country and time of day also read the other devices of a recording group. A tag at the second device finds the activity, and excluding the tag leaves it out. The values stay those of the primary recording. The assistant does the same in its statistics, also for words in the title, and its list of activities finds an activity by a tag of its parts or of another device.
- Tags count an activity once, also if several devices recorded it or if it has several parts, and leave out activities excluded from statistics. The tag can be at any of the recordings. The numbers on the tag page, on the map and in the assistant can therefore become smaller.
- The list of activities of a tag shows each activity once. Removing the tag there removes it from all recordings and parts of the activity. In `GET /api/v1/tags/{id}/activities`, the new field `tagged_activity_ids` names the recordings and parts with the tag.
- The summit collection and the visited summits on the map count an activity once, also if several devices recorded it or if it has several parts. The date and the year of a visit are those of the whole activity. A summit whose name differs between recordings is one entry instead of several, with its name in the map data, and the filter for the elevation no longer drops single visits. If you choose a year on the map in full screen, the list of visits shows only those of that year. In the API, `GET /api/v1/summits/{osm_id}/activities` and `/summits/by-name/activities` have the new parameters `category` and `year`.
- The map layer with visited stops counts a place once per activity, also if several devices recorded the stop or you came back on the same trip.
- A workout counts an activity once, also if several devices recorded it, and finds it by the workout of any of its parts or devices. The list of its activities leads to the whole activity.
- The assistant counts summits, food stops and other places once per activity, also if several devices recorded them, and names the title and the date of the whole activity. A place whose name differs between recordings is one place. Groups by year, sport or place now respect the filter for the country.
- The activity list finds a multisport activity by its parts: the filter for running shows a triathlon with a run. Sport, gear and the filters electric, indoor and virtual must fit the same part, and a part without gear of its own has that of the whole activity. Gear entered only for the whole no longer finds it if every part has its own. The filters for tags also read the other recordings of the activity, such as a second device; excluding a tag leaves such an activity out. The filters for date, commute, country, device and the search still look at the listed activity.
- The activity list shows a recording group whose primary recording is the source of a merged activity in the same group. Before, the whole group was missing.
- `GET /api/v1/activities` answers `400` instead of `500` if `gear_id`, `include_tags`, `exclude_tags`, `include_gear`, `exclude_gear`, `include_devices` or `exclude_devices` contains something that is no id.
- On phones, the tables of the tag page fit the screen, without the column for the category. Before, their buttons were beyond the edge.
- Lists, tags and statistics show an activity entered by hand at once. Before, open pages could miss it for up to five minutes.
- The buttons to remove a tag from an activity and those in the lists of the tag page are visible on touch devices and when you reach them with the keyboard. Before, they appeared only under the mouse pointer.
- Active days, streaks and the Eddington number count each part of a multisport activity on the day on which this part began. A tour over three days that you combined into one activity is three active days, and the Eddington number no longer takes its whole distance as that of the first day. Weekly, monthly and yearly statistics, the year comparison and the date filter still take the whole activity in the period in which it began.
- The current streak of days and weeks goes by the date in the time zone of your account, no longer by that of the server. Before, depending on the time zone, it could show 0 for some hours of the day or go on for some hours too long. A week streak also ends when a year has 53 weeks and you were not active in the last one.
- The streak chart shows your longest streaks. Before, it chose only from the last 20 and could leave out your record.
- The streak chart shows the right first and last day in time zones west of UTC too. Before, both were one day too early there.
- A multisport activity without a time zone of its own uses that of its first part. Before, one that began shortly after midnight could count for the day before. If older multisport activities lack a time zone, times or the distance, these are taken over from their parts in the background after the upgrade.
- The training load curve and the comparison of heart rate variability with training load no longer add a load of the whole multisport activity to that of its parts. The load of each part counts for the day on which this part began. The curve is calculated again in the background after the upgrade.
- The parts of a multisport activity hold the personal records, not the whole activity. The longest distance, for example, is now that of a single ride or run instead of that of a triathlon. The same applies to best efforts, the power curve and the detection of the maximum heart rate. The changes between the disciplines hold no records.
- If unused sports are hidden, the sport filters no longer offer the changes between the disciplines of a multisport activity. In `GET /api/v1/activities/sport-type-stats`, a multisport activity counts once for each of its sports and once as multisport, and all of them belong to the period in which it began.
- Of a multisport activity, the activity clusters contain only the disciplines, not the whole activity and not the changes between them.
- The page of a device lists a multisport activity once instead of the whole and each part the device recorded, and the number of activities matches this list. Activities that began at the same time are no longer missing when you load more.
- The suggested map areas now take multisport activities into account, at the start of the first part that counts there. If this start lies in a privacy zone, the activity stays out.
- The assistant counts a multisport activity once in sums, trends and comparisons, like the statistics, and its filters select the same activities as those of the analysis. Among the records it names the parts instead of the whole activity. The changes between the disciplines are neither among the records nor in the averages of heart rate, speed and power. A search still lists the whole activity and its parts.
- If only a part of a multisport activity is excluded from the statistics, the weekly totals of the dashboard and the calendar leave out this part as well. The activity itself still shows its own values, and the weekly totals still include lifts. In `GET /api/v1/activities`, `counted_totals` contains the sum of the parts that count.
- The lifetime statistics, the Eddington number and the active days no longer fail if an activity has a time zone that the database does not know.
- In `GET /api/v1/analytics/training-volume`, `total` is the value of the activities of the period instead of the sum of `by_sport`. For times it can be higher, because `by_sport` no longer contains the changes between the disciplines of a multisport activity, and for the number of activities lower, because an activity counts in each of its sports. The tooltip of the training volume shows this total.
- The year comparison with a rolling period loads considerably faster if you have many activities.
- The comparison of heart rate variability with training load loads much faster if you have many activities.
- The sport selection of the enlarged year comparison offers only the sports of the shown years again if unused sports are hidden. Loading them failed before, and it showed all sports.
- The calendar shows all activities of the selected weeks or year. Before, only the 20 most recent ones of the range appeared and counted in the weekly totals. The training load of the weeks and the year heatmap, which were always 0, now show the load of the training load curve.
- Statistics follow when you change which activities count. After you exclude an activity from statistics or include it again, delete it, merge recordings or choose another primary recording for a group, the training load follows, and gear usage, segment ranks and the heatmap where they depend on it. The same applies to rules, imports and a new time zone. Before, the training load kept days of deleted and excluded activities until the next import, and segment ranks kept a gap after a deletion. Open pages show the new values without reloading.
- The recalculation of activities after an update or a change waits for deleted accounts until they are restored. Before, deleted accounts with many activities could slow it down considerably for everyone else.
- If your activities cannot be read for a moment, the training load curve stays as it is, and a recalculation after a change or an import is tried again. Before, it was skipped without another attempt.
- The training load of an activity is no longer calculated with default thresholds when your training zones, health data or profile cannot be read for a moment. The calculation is repeated automatically, and until then the load that was already there keeps counting. After an import or a reprocess, whose values are new, the activity counts again once the calculation succeeds. When the server is shut down during a recalculation of all activities, the remaining ones follow after the start.
- After you change your training zones, open pages show the recalculated training load without reloading, and the readiness follows it. Before, the readiness could still use the previous load.
- When your stored settings for the heatmap and for GPS jumps cannot be loaded, the settings page says so and lets you try again. Before, it showed default values, and saving one change replaced the other settings with them.
- The summit layer of the map no longer shows old colors for up to a day after an activity was excluded from statistics, deleted or grouped.
- The import of map data for a region gives its database lock back even when the statement that releases it fails. Before, a later import of the same region could report a running import until the database connection that held the lock was closed. The same applies to the update of system tags and rules at the start and to the one-off reimport of developer fields.
- The update of system tags and rules at the start stops with an error when it cannot read the list of accounts to the end. Before, it could end early and report that it was done.
- With several Skadia databases on one database server: after an interrupted import of map data for a region, an import of the same region in another of these databases no longer makes the index maintenance and the refresh of country boundaries skip their work.
- The preview and the comparison of automation rules work again for rules that name a segment, also when the assistant tries out such a rule. Before, they ended with an error.
- What an account marked for deletion shared is no longer shown to others: its drawn segments, published routes, places, regions and collections, its reports, comments and ratings, and what it shared by link or with individual people. The assistant leaves it out too. Your own collections keep such entries but do not show them. Lifts imported from the map data stay visible to everyone. Administrators still see this content. Your own times on such segments are hidden for the time being but stay stored, and rules that name such a segment keep working. The numbers of reports, comments and ratings, the mean rating and the entries counted in a collection follow in the background. If the account is restored, everything returns. An API process of an earlier version discards these pending updates and the numbers stay wrong, so do not run old and new API processes at the same time during the update.
- The map, heatmap, places, surfaces, lifts and segment times of a trimmed or split activity show only the part that remains. Before, they could still contain the part that was cut off. Routes made from such an activity, its automatic title and its weather follow that part, too. Discarding a trim brings the rest back; lifts in it that you had confirmed ask for a review again. Activities you have already trimmed or split are corrected in the background after the update.
- Lifts you have confirmed stay confirmed when the lifts of an activity are detected again, for example after recalculating or trimming it. Before, they left the totals until you confirmed them again. Lifts that are new ask for a review. "Detect again" in the lift review still starts from scratch.
- A confirmed ride down in a lift or cable car no longer adds to the descent of an activity. The ascent and descent of every lift ride now come from the recording between the two ends of the lift and are smoothed like the totals of the activity. The direction in which the map draws the lift no longer matters. Rides found before the upgrade are corrected in the background, without detecting the lifts again, so the rides and your decisions stay as they are.
- Confirming or rejecting a lift no longer fails now and then while the lifts of the same activity are being changed elsewhere.
- The second part of a split recording no longer counts twice when another recording of the same trip already counts. While activities are being merged or grouped, a split is refused: the editor says so, and `POST /api/v1/activities/{id}/split` answers `409` with the code `fusion_busy`.
- The point of a location or a segment checkpoint drawn as an area is now in the middle of its corners. Before, the first corner counted twice and pulled it to one side. Locations saved earlier get the right point when you save them again.
- When a map layer cannot be deleted or changed or the order of the layers cannot be saved, the settings say so in words and load the list again. Before, they showed the raw answer of the server. They also explain when Skadia cannot form a unique identifier from the name of a new layer.
- After an account import, the result lists what was left out or changed, for example a map layer whose address could not be checked. Before, only the number of skipped entries was shown.
- An account import keeps to the limit of own map layers. The first layers of the export are kept until the limit is reached, and the result names those left out.
- A trimmed or split activity that covers only a stop shows 0 m. Before, it kept the distance and speed of the whole recording, or had none after a split.
- Importing the recording of a trimmed or split activity again keeps the part, also with “Replace everything”. Before, the activity got the times and totals of the whole recording back. Calories, training load and other values of the whole recording are no longer added to the part. Values listed in the export of a service, such as heart rate, count if they cover the same time as the part.
- Another recording of a trimmed or split activity, such as one from the export of a second service, no longer replaces the stored one. Its description, IDs and missing details are still added. If the file would have replaced the recording, the import history names the reason, uploads and the results of Strava and Garmin imports show a notice, and `POST /api/v1/activities/upload` marks these activities with `edits_kept`. A file in the watched folder then stays there.
- Importing another file of a recording whose start you trimmed, for example its GPX export, finds the trimmed activity. Before, the import created the activity a second time. This also applies to the parts of a multisport recording.
- The moving time of a trimmed or split activity follows a corrected sport, also for the second part of a split.
- The editor starts with the stored trim of an activity even if its saved edits are missing. Before, it showed the whole recording, and applying another edit removed the trim.
- A known multisport file that stays in the watched folder is no longer stored again each time the folder is read.
- Passwords and API keys that an early version stored could in rare cases not be decrypted, although the key was right.
- A queued mail that cannot be decrypted, for example after a change of the key, no longer holds up the other mails.
- Detected laps and intervals, ball speeds and the cards of possible duplicates follow the units and the language of your account. Before, they always used km, km/h and a decimal point. The seconds of a pace are rounded.
- Numbers, dates and file sizes follow the language of the app, including the axes and tooltips of charts. Before, many values had a decimal point in every language or followed the language of the browser. Large values on the axes of the training statistics have one decimal: 1,500 and 1,800 hours were both shown as 2k.
- Entry and exit times of dives, the times of lifts, the time of the heart rate variability on the page of an activity and the heart rate chart of the activity editor use the time zone of the activity. Before, they used the one of the browser.
- The day of a document and of a service entry of equipment is no longer shown a day early in time zones west of UTC. A service entry with a time shows its day in the time zone of your account.
- The timeline and the history of the workshop show the position of a part only from the time it was recorded, and leave out a total if the usage of a section is unknown.
- The timeline of the workshop starts its last day at midnight in the time zone of your account and keeps the hourly scale for two days when the clocks go back.
- Removing a push device with a malformed ID answers “not found” like an unknown ID. Before, it was a server error.
- Changing a map or a marker that no longer exists returns `404 Not Found`. Before, it was a server error.
- Selecting a summit on the summit map recentres the map and keeps the zoom level, also when this opens the full screen.

### Security

- Positions in your private zones stay with Skadia’s own map data when place names are looked up. If you have switched on an external service for place detection, it gets the first or last recorded point outside your zones for an activity that starts or ends in one. It gets nothing for an activity completely inside zones or for a place set by hand in a zone. Such activities and places have no place name if the own map data has none. Stored place names stay until the activity is recalculated.
- Ending all sessions of an account applies from the next request on, in every API instance. This covers new and reset passwords, a changed email address, activated, locked and deleted accounts, changed administrator rights and “Revoke sessions”. Existing sign-ins stay valid during the upgrade. Update all API instances for the change to apply everywhere. Until then, an account whose sessions end may have to sign in more than once.
- Revoking all API keys of an account covers every key and leaves its sessions alone. Only active accounts get new keys.
- The database role for the chat assistant's own queries can now call only the functions these queries need. This requires a database login with superuser rights, as in the supplied Compose setup. Without them, the assistant's own queries are switched off and the startup log explains why. All other chat tools still work. After updating a database extension, restart the API to use these queries again. When restoring on another server, create the new role `skadia_functions_<database>` with its comment before loading the dump.
- The check of the chat assistant's own database queries now reads text, comments and names the way PostgreSQL does. It refuses queries it cannot read reliably.
- The audit log uses account IDs for administrator actions that create or delete accounts. The upgrade also minimizes account details in existing entries.
- Account deletion now removes files waiting in the account’s watched folder and clears its export and import files from the configured storage. If cleanup fails, the next scheduled run retries.
- Before upgrading, check local export and import paths for symbolic links and shared S3 buckets for overlapping account paths. Either condition can prevent startup. Mount the watched folder on each worker, keep local transfer paths separate from the library and allow object listing in both S3 transfer stores.
- Restricted database roles read protected time series through column grants.
- The answers to changes of places, areas and collections now follow the same rules as reading them for the signed-in account.
- The progress of a segment recalculation shows numbers only when it covers just your own activities. For all others, the job list shows only that they are running or have ended, in steps of ten seconds. Publishing a segment no longer returns `total_activities`.
- Similar routes now use the shared ownership rules for the signed-in account.
- Markers are created on a map of the signed-in account, and the number of markers on a map matches its marker list. An unknown map returns `404 Not Found`.
- Merging gear now uses the shared ownership rules for the signed-in account. Unknown items return `404 Not Found`.
- File imports opened from a link now show the source and ask for confirmation before downloading. If you registered desktop links, run `./scripts/skadia-url-handler.sh install https://skadia.example.com` again with your own instance address and Python 3 installed, or run `./scripts/skadia-url-handler.sh uninstall` to remove the registration.
- Importing an activity file from a web address checks more reserved address ranges before connecting. Standard NAT64 addresses follow the embedded IPv4 address; local-use NAT64 is refused because its translation prefix is unknown. Documentation and benchmark ranges keep their existing treatment. A redirect to a refused address is answered with `400` instead of `502`.
- Your own geocoding service is checked before every connection, including after a redirect. Internal and local-network addresses are refused; documentation and benchmark ranges keep their existing treatment. Standard NAT64 addresses follow the embedded IPv4 address; local-use NAT64 is refused because its translation prefix is unknown. Requests to your own service no longer use an HTTP proxy from the environment. Nothing changes while the address field is empty and the public default service is used.
- Place names from your own geocoding service are only reused for accounts that use the same service. The upgrade empties the stored place names once; Skadia asks for them again when it needs them.
- When a request to a geocoding service fails, the server log no longer repeats the full address with its parameters.
- The server log also no longer repeats the full address when a request for weather or a route fails.
- Failed requests are also logged without their address when they belong to the Komoot import, to the check of new passwords or to opening a stored file in an object store.
- The server log no longer contains the position of the map tiles somebody loads. Before, it showed next to the IP address which area was on the map. If a stored offline map is damaged or cannot be read, the log names the file but not the tile.
- Uploaded exports now use the shared ownership rules for the signed-in account.
- GPX and TCX imports reject distances above 1,000,000 km per recording. TCX imports also reject negative lap and trackpoint distances. Long recordings keep the same 5 m elevation smoothing resolution with a fixed amount of memory for the distance grid.
- The second part of a split activity now takes over the hidden map, the visibility of individual values and the exclusions from heatmap and statistics from the original. Parts split earlier keep their settings, so check them if you had limited the original.
- An activity you excluded from the heatmap stays excluded when its recording is imported again, a multisport activity is recalculated, you choose the sport for several recordings of the same activity or for a merged recording, or you switch “virtual” on and off while editing. If you mark a virtual activity as not virtual, it returns to the heatmap. If a new import turns a virtual activity into a real one, it stays excluded until you lift the exclusion yourself.
- Privacy zones now also apply to the stored track of the second part of a split activity, of a merged recording and of an activity restored from the library. For existing activities, changing the shape or active state of a zone updates what others see of the tracks. A recording at one position is hidden when that point is inside the zone.
- A merged recording gets the strictest settings of its sources, including the parts of a multisport activity: the narrowest visibility, a hidden map, hidden individual values and the exclusions from heatmap and statistics. Before, it took them from only one source. A virtual source keeps the result out of the heatmap unless you choose a sport for it. Recordings merged earlier keep their settings.
- The `.meta` files in the library now contain the hidden map and the visibility of individual values. A restore applies them and builds the heatmap from the restored settings. Files written earlier get the two settings with the next change to the details of the activity; until then a restore cannot bring them back. Restoring onto an existing activity keeps its hidden map, hidden values, exclusions and a narrower visibility. The summary of a restore counts incompletely restored activities (`PARTIAL`) separately.
- Accounts marked for deletion no longer appear in segment leaderboards and in the rides recorded on a segment, not even for administrators. Ranks and records of the other riders follow at once, counts in the background; if the account is restored, its rides return. Installations with several API processes should stop the old ones before the update, or the stored counts may keep including these accounts.
- Daily averages of Garmin sensor values are removed from the database when an account is deleted. Before, days older than 30 days stayed in a derived table that only database administrators could read. The upgrade deletes them.
- Skadia no longer stores the access tokens it receives when you sign in with Strava or Google, and the update removes the ones stored before. Signing in this way no longer needs `OAUTH_ENCRYPTION_KEY`: a provider that has a client ID and a client secret is offered after the update even if it was off because that key was missing. Keep the original keys with your backups. `GET /api/v1/admin/settings` no longer returns `oauth_encryption_configured`.
- The update removes stored API keys of AI model roles that no longer exist. No page showed them.
- Database access for a signed-in account follows two row rules per table: one that allows its rows and one that limits access to them. If the update finds a row rule for this access that Skadia did not install, it stops without changes and says what to do.
- Registering, listing and removing push devices now use account-bound database permissions. Each registration belongs to exactly one account.
- If the primary recording of an activity is private, others no longer see segment times of its other recordings: not on leaderboards, not in ranks and counts and not among the rides recorded on a segment. You still see them yourself.
- Deleting an account now finishes only when all of its library files are removed. An interrupted deletion resumes in the next run, and the task reports what is still pending. Update all API and worker processes together and keep the original storage reachable until deletion finishes. After permanent storage loss, `SKADIA_ALLOW_STORAGE_MISMATCH=true` lets the deletion continue; if it stays enabled, files of deleted accounts can remain on other storage with only a warning in the log.
- Library folder names are compared regardless of case and Unicode form and cannot use folders reserved for other data. Existing names stay valid.
- Deleting an activity now also deletes earlier versions of its original file.
- A governance binding made by someone who manages a place, region or collection without owning it gives the roles of its scope at most the rights the owner gave that manager, without the right to manage roles, and only while the owner's grant lasts. A role the owner grants later needs a new binding.
- A role given in a governance scope by someone other than its owner holds at most the permissions the owner gave that account there, without the right to manage roles, and counts only while that account's own role does; such an account changes only the roles it gave to others.
- Whoever manages a governance scope narrows or ends its bindings; widening the permissions scope or the validity period of a binding is left to its author and to the owner of the object, and extending the period of the scope to its owner.
- A governance scope with a validity period gives rights only within that period, like the roles and bindings in it. Its owner manages the scope at any time until it is archived, everyone else only within the period. The upgrade derives the stored governance rights anew by these rules; roles, bindings and scopes stay as they are. Stop all API processes before the update and start only the new version afterwards.
- Komoot credentials you chose not to save are now also removed when signing in for the import fails or the import is cancelled. Before, they stayed stored in encrypted form. Opening the Komoot import page removes any that are left from before.

---

## 2026-12-20

### Fixed

- Images on custom map markers are visible after reopening the editor. They can be added, replaced, and removed from the editor (#484).

---

## 2026-12-19

### Fixed

- Changing primary gear preserves compatible usage values for the same item. If assignments disagree, the change stops and activity details show the conflict. Imports and automation rules respect manual gear choices.
- Adding gear to an activity no longer replaces its primary gear. A second bike, for example, is added alongside the existing one as additional gear. Setting an activity's gear through the assistant or `PATCH /api/v1/activities/{id}` no longer counts the activity twice for gear that was already on it.
- The gear picker on an activity now lists gear for the activity's sport first, such as all cycling shoes for a ride, then gear without a sport, then all other gear. Gear without its own sports counts as made for the default sports of its gear type. Any item can still be chosen. Gear API responses include these derived sports in a new read-only `effective_sport_predicates` field.
- Gear roles on an activity, such as "Worn" or "Additional", now appear in the interface language instead of always in German.
- `POST /api/v1/activities/{id}/gear-assignments` now answers an unknown `role_key` with 400 Bad Request instead of 500.

### Added

- Bikes, skis and other gear that is usually an activity's main gear can be set as the activity's primary gear with one click once they are on it, whatever role they hold there. The previous primary gear stays on the activity, as additional gear or in its usual role, such as worn for shoes.
- Removing the primary gear from an activity makes the remaining main gear, such as a second bike or pair of skis, its primary gear when exactly one such item is left and it is listed as additional gear. With two or more, or when the remaining item is retired, the choice stays with you.

---

## 2026-12-18

### Fixed

- Import progress stays attached to the current job when status replies are delayed. Finished Komoot imports no longer overwrite the settings for the next import.

### Security

- Chat segment lookup now uses the shared visibility rules for the signed-in account.
- Account deletion and restoration now preserve a consistent state when cleanup is interrupted.
- Data export downloads keep their session state consistent across simultaneous requests.

### Changed

- The application URL in the administration settings now also decides, without a restart, whether sign-in cookies are sent over HTTPS only and whether the HSTS header is sent.
- When `APP_URL` is empty, `FRONTEND_URL` now also sets the application URL in the administration settings and locks it there, as `APP_URL` does.
- Saving an https application URL from a page outside a secure browser context now asks for confirmation first, because session renewal and provider sign-in may stop working at the http address.

---

## 2026-12-17

### Added

- Brand logo, dynamic accent-colored favicon, PWA app icons, and a light/dark theme toggle on the sign-in and registration screens (#406).

### Changed

- Reorganized the top navigation bar with dedicated menus for Activities, Analysis, Gear, and Workshop, added header shortcuts for the assistant and settings, added Settings and Administration tiles to the Workshop overview, and moved the Settings page to a unified sidebar with renamed Geodata sections (#407).
- Refreshed the project README with the new branding, concise feature overview, and updated local geodata setup notes (#408).

---

## 2026-12-16

### Added

- Automation rules now support localized activity text templates, filtered bulk runs with preview, revision tracking, and chat review before applying rule changes (#385, #386, #388, #389).

### Changed

- Automation rule evaluation semantics were tightened so equipment negation matches activities without primary equipment unless "is set" is added, explicit tag removal can remove manual tags, and manual runs or recalculations update data without triggering notifications, webhooks, or scheduled tasks (#387).

### Fixed

- Isolated GPS edit sidecar ownership for merged activities so reverting or updating a fusion keeps edit data separated cleanly (#401).

---

## 2026-12-15

### Changed

- Frontend translations now load only the selected UI language alongside English instead of bundling every locale upfront.

### Fixed

- Gear category pages now show maintenance alerts only for equipment in the selected category.
- Activity charts now align pace comparisons to the sport distance (including 500 m for rowing and 100 m for swimming), keep pinned climb highlights synced across time/distance switches, and keep pace and gear ticks inside axis bounds.
- GDPR exports now preserve owner data consistently across formats and coordinate archive publication and cleanup with job completion.
- Corrected localized activity and interface strings across all five languages.

---

## 2026-12-14

### Security

- Changing or resetting a password, confirming a new email address, or deleting an account now revokes all active sessions in the same step and cancels pending email changes on password reset (#360).

---

## 2026-12-13

### Added

- Administrators can evaluate saved LLM model roles sequentially with optional reasoning effort, live progress, cancellation, and provider rate/request limits (#332).
- Automation rules can preview changes against the latest 500 activities before saving, highlight conditions needing attention, and match multiple sensors, daylight phases, and segment efforts (#335).
- Equipment usage rules can send notifications and webhooks after explicit confirmation; editing or restoring a rule requires re-confirmation (#335).

### Security

- Stored files are rendered inline in the browser only for PDFs, images, and videos; all other file types are served as downloads, and equipment documents restored from account exports are validated like new uploads.
- Tag, privacy zone, custom map, and marker colors are restricted to valid 3- or 6-digit hex values across the UI, API, chat assistant, and account imports.
- Pending requests stop if the signed-in account changes during session renewal, and concurrent role/evaluation edits are checked before saving (#332).

### Fixed

- Chat assistant now reports all matching maintenance intervals before truncating details and clearly flags failed or truncated checks, including in conversation history (#338).
- Weather enrichment distinguishes missing measurements from zero values so missing weather codes no longer appear as clear skies (#336).
- Fixed the source document link on the document review page and preserved quotes, apostrophes, semicolons, and non-ASCII characters in downloaded filenames.
- Chat and model evaluations now share confirmed parameter adjustments across server instances and pause on provider rate limits (#332).

### Upgrade notes

- Upgrade all API instances before starting model evaluations; the migration adds role revisions and shared backend state (#332).

---

## 2026-12-12

### Added

- Administrators now manage map, elevation, routing, and surroundings data per area under **Settings > Admin > Data**, with a region catalogue, custom drawn rectangles (including fullscreen drawing and drag-to-move), download/disk/duration previews, background apply with restart recovery, activity-based region suggestions, scheduled area changes, and orphan-data cleanup (#301).
- Administrators can build and publish managed offline vector maps per area with configurable zoom detail (10–15, default 13) and automated weekly refreshes (#302).
- Administrators get a new **Tasks** admin tab to monitor, run, reschedule, or cancel background schedules (including automatic geodata refreshes, maintenance windows, disk reserves, and multi-instance job coordination) (#301).
- Users can schedule reprocessing of their own activities (one-time, recurring, rule-triggered via `Start task`, or after map updates), cancel their own running jobs, view available server geodata areas, and request new areas under **Settings > Map & Geodata** (#301).
- Place search now offers optional online results on request per user (disable instance-wide with `SKADIA_GEOSEARCH_ONLINE_URL=off`).
- Routing segments can now be built locally on the server from imported map data instead of downloaded, and routing landmarks are computed automatically at the end of area runs (#301).
- Recording device assignments can be reprocessed independently from original activity files without altering sensors.

### Changed

- Split the admin **Maps & Tiles** tab into **Data** (areas, offline map, services, storage) and **Map layers** (layer sources and visibility) (#301, #302).
- The API now serves managed and manual offline basemaps directly from `OFFLINE_MAP_DIR` or `S3_BUCKET_OFFLINE_MAP` (`OFFLINE_MAP_STORE=auto|local|s3`), taking precedence over a manual `basemap.pmtiles` once an area offline map is published (#302).
- Custom map layers now require HTTPS addresses when created, changed, or imported; existing HTTP layers remain editable and are flagged in the layer list.
- Chat answers render images only from Skadia itself; external images appear as links.
- Updated bundled Compose services to `nats:2.15-alpine`, Traefik 3.8.2 (moving `traefik/traefik.yml` to Compose command options), and Go 1.27.5.
- Updated `Content-Security-Policy` headers across the API and standalone frontend image to allow HTTPS map tiles and `blob:` media previews while blocking plugins (`object-src 'none'`).

### Removed

- Removed `scripts/import-osm.sh`, legacy manual landmark/segment-build expert actions, `RECONCILE_INITIAL_DELAY_SECONDS`, and `pg_cron` idempotency cleanup jobs in favor of area management and built-in schedules (#301).

### Security

- Isolated restricted database logins (`skadia_tiles`, `skadia_readonly`) and grants per database and required separate passwords from the database owner password.
- Rendered names in map popups and chart tooltips as plain text rather than formatted markup (#313).
- Stopped hot folder imports for deactivated and deleted accounts, and enforced admin-only hot folder controls consistently on startup scans.

### Fixed

- Shipped the PDF viewer and its assets with Skadia so gear document previews, non-embedded fonts, AES-256 PDFs, JPEG 2000/JBIG2 scans, and in-preview printing work without external requests.
- Fixed video playback in the photo gallery and activity photos under the Content-Security-Policy.
- Shared a single file-watch instance across hot folders so setups with more than ~128 accounts keep running reliably.
- Improved session renewal under multi-tab reloads, transient outages, and clock skew; resumed unfinished imports on re-upload; kept multisport legs intact during fusion/undo; and preserved high-frequency samples outside edited GPS intervals.
- Fixed FIT device disambiguation when exporters reuse serial numbers, preserved legacy custom recorder names on backup restore, and localized searchable region names and download estimates.
- Passed `ACME_EMAIL` properly to Traefik's certificate resolver in the `proxy` profile, cleaned up stale jobs after server restarts, and returned `503` when routing profiles are not yet loaded.

### Upgrade notes

- Create `data/offline-map` (or `OFFLINE_MAP_HOST_PATH`) before starting the API container (or start via `./scripts/compose.sh up -d` / re-run `scripts/setup.sh`). On bundled Garage storage, run `scripts/init-garage.sh` once to create the `skadia-offline-map` bucket; on external S3, set `OFFLINE_MAP_STORE=s3` and `S3_BUCKET_OFFLINE_MAP` if needed (#302).
- Run `scripts/setup.sh` to configure dedicated passwords for `skadia_tiles` and `skadia_readonly` and rotate the database owner password if it was previously shared with tile or read-only services.
- Existing geodata is adopted into areas on the first start of an instance running scheduled jobs with all geodata volumes mounted (`api geodata-adopt --dry-run` previews the result). Stop all old API instances before starting the new version on multi-instance setups (#301).
- Check `ACME_EMAIL` in `.env` when using the `proxy` profile (placeholder values are now rejected), and remove any local `traefik/traefik.yml` edits before pulling.
- Update any automation scripts calling `POST /api/v1/dem/import` to `POST /api/v1/admin/dem/import`, and remove `RECONCILE_INITIAL_DELAY_SECONDS`.

### Breaking (API)

- Replaced legacy `/api/v1/admin/osm-*`, `/dem/download`, `/routing/rebuild-*`, `/routing/download-brouter-segments`, and `/build-coverage` endpoints with area and task-schedule routes under `/api/v1/admin/geodata/*` and `/api/v1/admin/task-*` (#301, #302).
- Moved `/api/v1/activities/recompute-all` and `/recompute-status` to user-scoped routes (legacy admin paths remain as temporary aliases), and added `status: "no_data"` responses on routing endpoints when routing data is missing (#301).

---

## 2026-12-10

### Added

- Automatic plausibility checks for activity distance, elevation gain, and moving time against recorded streams and paired devices, with automatic correction of clearly impossible values, confirmation/undo, a source-picker dialog ("Correct values..."), per-device rules ("Strict" / "Trust"), bulk review filters, and batch checks in the Workshop (#282).
- Split activities using DEM elevation can now reapply the elevation model to the second part, and bulk original-file ZIP exports include a `missing.txt` summary for skipped files (#282).
- Added `LEASE_JOB_CONCURRENCY` (default `2`) to configure concurrent resumable background jobs per API instance (#282).

### Changed

- Laps, splits, climbs, intervals, best efforts, segment efforts, running form, training load, and GPX/TCX/FIT exports now follow the chosen effective metric sources while the track editor keeps raw stored values (#282).
- Value checks and recomputations run as resumable multi-instance jobs, and manual import follow-up is now labelled "Unresolved imports" (#282).

### Fixed

- Preserved recording device, flags, and sensors on the second half of split activities, rejected NaN/Inf totals in GPX/TCX imports, and triggered value re-checks on sport, flag, group, lift, or device changes (#282).

---

## 2026-12-09

### Added

- Chat assistant now reports when an answer reaches its step limit (configurable per chat profile), remembers recent results for follow-up commands, exposes tool-selection details, and prefills provider context windows in AI settings (#252, #254, #255, #256, #259).

### Security

- Scoped the "activities without a location" filter strictly to the signed-in user's own visible activities (#277).

### Changed

- Chat assistant now loads tools dynamically based on context window and topic instead of keyword matching, supports multi-step tool chains, localizes progress/error/confirmation text across all five languages, and structures requests for provider prompt caching (#251, #254, #255, #256, #257).

### Fixed

- Improved chat error messages for rate limits, overloaded providers, and rejected API keys, and prevented tool execution on the final answer step (#251).
- Fixed fusion-queue detection for long dual-device recordings (>30 km), restricted automatic grouping to overlapping recordings, and selected the primary recording by covered duration while preserving manual user choices (#299).

---

## 2026-12-07

### Added

- Multisport activity maps now display summits and passes across all disciplines with toggle and hover-fade controls (#234).
- AI settings now include provider presets, a native Messages API provider type, model listing for all provider types, and `LLM_ALLOWED_ENDPOINTS` for explicitly allowed local/LAN model hosts (#237).
- Rule previews now indicate when matching was capped to the latest 500 activities (#244).

### Security

- Confined the chat assistant's SQL query tool to a dedicated least-privilege database role and read-only per-user transactions, blocking cross-user access and session-context changes (#237).
- Hardened admin LLM endpoint validation against internal and IPv6 transition ranges (#237).

### Changed

- Restricted automation-rule webhooks to public HTTPS endpoints (with explicit admin opt-in via `WEBHOOK_ALLOWED_ENDPOINTS`), ran them asynchronously on imports only, and locked system-rule actions while keeping conditions and priorities editable (#244).
- Unified summit and pass markers across all maps, added clustering on the summit collection map, and avoided duplicate summit labels on base maps that already draw them (#230, #232).
- Accelerated activity country lookups with an automatic boundary index, increased TimescaleDB background workers to 32, disabled TimescaleDB telemetry in the bundled database, and added `api ensure-osm-indexes` (#206, #233, #236, #241).

### Removed

- Removed the bundled LiteLLM container from the `llm` profile; Skadia connects directly to each configured provider (#237).

### Fixed

- Enforced per-user ownership in automation rules, preserved manual gear/title edits, fixed empty numeric/location rule conditions, and preserved manual tags when system rules stop matching (#244).
- Fixed privacy-zone masking so mid-route and multi-pass tracks keep all outside segments on the heatmap and self-intersecting zones are repaired automatically (#204).
- Improved place search ranking, deduplicated segmented streets, sped up short queries, and handled automatic offline-map fallback when an external basemap becomes unreachable mid-session (#226, #227, #242, #247).
- Prevented activity/account deletions from unpacking unrelated compressed tracks, preserved stored metrics when reprocessing manual/CSV activities, and made GDPR data import resilient to missing references (#215, #219, #221).
- Prevented the bundled database from resetting connections when auxiliary container processes stop, and automatically rebuilt missing OSM indexes (#233, #243).

### Upgrade notes

- Delete any leftover `data/litellm` directory and rotate API keys it may have stored; run `./scripts/compose.sh up -d --remove-orphans` to remove the old container (#237).
- The first `./scripts/compose.sh up -d` recreates the PostgreSQL container for the updated worker/telemetry settings; a one-time migration re-applies active privacy zones to heatmaps (restart all API instances together) (#204, #236, #241, #243).
- Webhook rules targeting local addresses require `WEBHOOK_ALLOWED_ENDPOINTS` (#244).

---

## 2026-12-06

### Added

- End-to-end self-hosted offline vector basemaps (`basemap.pmtiles`) with local fonts/icons, automatic light/dark theming, localized map labels, and automatic session fallback when external map styles are unreachable.
- Language selector on public auth pages (login, registration, password reset) with new accounts inheriting the chosen language (#168).
- Localized system emails across all five languages with per-language admin customization (#180).
- Detailed multi-file upload progress with per-file status and live drop-to-queue (#159).
- Combined summits, passes, and saddles view in the summit collection with a pass/saddle filter, plus an admin country backfill endpoint (`POST /api/v1/admin/backfill-activity-countries`) (#127, #161, #167).

### Security

- Isolated the Martin tile server on an internal network behind the authenticated API tile proxy using a dedicated `skadia_tiles` database role (#165).

### Changed

- Updated the tile server to `martin:2.0.0-legacycpu` with hot-reload and strict per-user isolation, updated `scripts/download-pmtiles.sh` with `--dry-run` and disk checks, and defaulted new installations without a saved preference to English (#168).
- Debounced post-import fusion-candidate checks (15 s) and notified only when new candidates are found (#117).
- Counted saddles separately from summits in statistics and badges, and matched summit country filters by ISO code (#161, #167).

### Fixed

- Fixed FIT session duration and moving-time calculation across GPX/FIT/TCX, scaled developer data fields, multi-manufacturer device serial collisions, and DEM elevation corrections (#176, #184, #199, #207).
- Fixed recording-group gear/heatmap refreshes, fusion-candidate overlap checks, sport-conflict resolution, and Active Jobs popover ordering (#117, #123, #124, #164, #179).
- Fixed metadata sidecar handling on GDPR import and startup checks, tile authentication on comparison/lift maps, OSM summit identity collisions, and live language switching for surface/road/sport labels (#166, #188).

### Upgrade notes

- Re-run `scripts/setup.sh` (or set `TILES_DB_PASSWORD`) to give the tile server its own database password; `./scripts/compose.sh up -d` recreates the PostgreSQL, API, and tile containers (#165).
- Stop all old API instances before running the summit/email/device migrations, and optionally run `POST /api/v1/admin/backfill-activity-countries` once (#127, #166, #180, #199).

---

## 2026-12-05

### Added

- Flexible server access modes in `scripts/setup.sh` (Let's Encrypt HTTPS, LAN plain HTTP, or external reverse proxy), interactive external S3 configuration, and automatic Garage initialization (#137, #139).

### Changed

- Pinned versioned service images in `docker-compose.yml` by digest, gated `docker-compose.override.yml` behind `SKADIA_ALLOW_COMPOSE_OVERRIDE=true`, and streamlined interactive setup defaults and admin email validation (#135, #136, #138, #139).
- Split Quick Start instructions for Linux, Windows WSL2, and Windows Git Bash (#135).

### Fixed

- Restored the map summit layer, tile-server status reporting, and per-user summit tile cache invalidation (#163).
- Prevented ML model loading, photo embedding, and clustering from blocking other ML requests, fixed running-form card race conditions, and rendered country/language flags as graphics on Windows Chromium (#122, #156).
- Hardened `scripts/setup.sh`, `scripts/compose.sh`, and `scripts/init-garage.sh` for interrupted runs, non-interactive shells, and Git Bash path handling (#135, #137, #139).

### Upgrade notes

- Installations without users now refuse to start if `BOOTSTRAP_ADMIN_*` is invalid (for example missing a valid email address or password under 10 characters) (#138).

---

## 2026-12-04

### Fixed

- Dashboard maintenance alerts now show overdue amounts cleanly instead of oversized percentages, and short service thresholds no longer display as zero hours (#133).

---

## 2026-12-03

### Added

- Windows 11 / Docker Desktop setup support (WSL2 and Git Bash), RAM-aware PostgreSQL memory defaults, and automatic host-port collision detection in `scripts/setup.sh` (#113, #114).

### Fixed

- Delayed Martin startup until the API is healthy, fixed OSM staging merges and fresh-database schema parity, and improved OSM/routing background job reporting (#113, #125, #126).
- Fixed blank OpenStreetMap tiles under CSP and `Referrer-Policy`, replaced the broken Carto Dark layer with OpenFreeMap Dark, and removed false "Profile defaults could not be loaded" toasts when BadRouter is unavailable (#118, #119, #120).

---

## 2026-12-02

### Added

- Scoped personal API keys (`ska_...`) in Account Settings with presets, fine-grained domain scopes, admin inspection/revocation, and `Idempotency-Key` support on activity and health write endpoints.

### Security

- Enforced default-deny API key scopes, session-only auth on `/api/v1/auth/*` and `/metrics`, SHA-256 key storage, rate limiting, and strict `TRUSTED_PROXY_CIDRS` validation for forwarded proxy headers.

### Fixed

- Improved upload file pickers for mobile browsers, fixed PostgreSQL row locking in last-admin guards, fixed Docker Compose v5 `.env` / SELinux mount handling, and cleaned up first-admin bootstrap onboarding (#111, #112).

---

## 2026-12-01

### Added

- Interactive Track Inspector on the map (Tracks mode) with full-track highlighting, draggable preview cards, and paginated selection for overlapping tracks.

### Security

- Replaced `disintegration/imaging` with standard-library image decoding and EXIF handling, upgraded `klauspost/compress` (`GO-2026-6865`), pinned Dockerfile base images by digest, and enabled `main` branch protection.

### Changed

- Upgraded the frontend toolchain to Node.js 26, Vite 8, TypeScript 7, and current UI/i18n libraries; upgraded Go and Python ML dependencies; and added automated Python ML tests to CI.

### Fixed

- Fixed local-time date-range parsing in calendar pickers to prevent off-by-one day shifts in UTC-negative timezones.

---

## 2026-11-21

### Added

- Expanded the FIT device catalog and `SUPPORTED_DEVICES.md` with 2026 wearables, bike computers, sensors, and smart trainers, and marked virtual-platform clients as virtual on import.

### Security

- Hardened the tile proxy, enforced kernel-level path confinement (`os.Root`) across storage and import paths, hardened outbound HTTP clients against redirect SSRF, enforced same-origin API paths in the frontend client, and sanitized ML health error responses.

### Changed

- Upgraded the backend to Go 1.27 and `jwx/v4`, upgraded the map stack to MapLibre GL v6, switched container runtime users to deterministic non-root IDs (`10001:10001`), and hardened CI workflows.

### Fixed

- Fixed `skadia_readonly` password sync typing, clamped negative `mph` values in OSM `maxspeed` parsing, bounded PDF text extraction contexts, and fixed FIT development-device serial collisions.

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

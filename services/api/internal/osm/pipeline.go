package osm

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Pipeline orchestrates OSM data import.
type Pipeline struct {
	Pool    *pgxpool.Pool
	DataDir string
	DBURL   string
}

// PipelineConfig holds per-run import settings.
type PipelineConfig struct {
	Categories   []string
	BuildBRouter bool
}

// ProgressReporter abstracts job tracking from pipeline logic.
type ProgressReporter interface {
	SetPhase(phase string)
	SetProgress(current int64)
	SetTotal(total int64)
	Fail(errMsg string)
	Complete()
}

type structuredProgressReporter interface {
	SetMessageCode(code string, params map[string]any)
}

func reportPipelineFailure(reporter ProgressReporter, code string, params map[string]any, legacyMessage string) {
	if structured, ok := reporter.(structuredProgressReporter); ok {
		structured.SetMessageCode(code, params)
	}
	reporter.Fail(legacyMessage)
}

// osm2pgsql 2.x Fortschritts-Pattern: "Processing: Node(12345k 1500.0/s) Way(0k 0.00/s) Relation(0 0.00/s)"
var osmProgressNodeRe = regexp.MustCompile(`Node\((\d+)k`)
var osmProgressWayRe = regexp.MustCompile(`Way\((\d+)k`)
var osmProgressRelRe = regexp.MustCompile(`Relation\((\d+)\s`)

const maxParallelDBOps = 4

// categoryToPOI mappt Import-Kategorie → osm_pois.category Werte
var categoryToPOI = map[string][]string{
	"summits":        {"summit"},
	"passes":         {"pass"},
	"settlements":    {"settlement"},
	"gastronomy":     {"gastronomy"},
	"accommodation":  {"accommodation", "shelter"},
	"infrastructure": {"water_supply", "infrastructure", "parking", "barrier"},
	"transport":      {"transport", "aerodrome"},
	"viewpoints":     {"viewpoint"},
	"shops":          {"shop"},
	"sport":          {"sport", "shooting_range"},
	"camping":        {"camping"},
	"information":    {"information"},
	"landmarks":      {"landmark"},
	"religion":       {"religious"},
	"wind_turbines":  {"wind_turbine"},
}

var categoryToTable = map[string][]string{
	// "ways" intentionally omitted — uses targeted DELETE to preserve ferry/via_ferrata rows
	"waterways":  {"osm_waterways", "osm_waters"},
	"forests":    {"osm_forests"},
	"glaciers":   {"osm_glaciers"},
	"wetlands":   {"osm_wetlands"},
	"boundaries": {"osm_boundaries"},
	"pistes":     {"osm_pistes", "osm_piste_areas"},
	"lifts":      {"osm_lifts"},
	"routes":     {"osm_routes"},
	"landuse":    {"osm_landuse"},
	"railways":   {"osm_railways"},
	// "ferries" intentionally omitted — uses targeted DELETE, not TRUNCATE
}

// osmWaysRestoreStmts: Migrations-Spalten und Constraints auf osm_ways die nach
// osm2pgsql --create verloren gehen. Gated auf categories ∈ {ways, ferries, climbing}.
// DELETE + UNIQUE INDEX sind KEINE ADD COLUMN Statements — deshalb separat behandelt,
// damit sie NICHT gegen leere oder nicht-existierende Tabellen feuern.
//
// Concurrency note (DELETE vor CREATE UNIQUE INDEX):
// Dieser Block läuft seriell im selben Goroutine-Kontext NACH `osm2pgsql` exit
// (siehe Pipeline.Run, Phase „Schema-Restore"). Während der Schema-Restore-Phase
// existiert kein weiterer Writer auf osm_ways: osm2pgsql ist der einzige Importer
// und hat bereits terminiert, Enrichment/Coverage/Tile-Builds starten erst NACH
// Run() returns (siehe handler/osm_import.go). Parallele OSM-Imports werden über
// background_jobs verhindert. Daher sind DELETE (Dedup) und CREATE UNIQUE INDEX
// race-frei — kein concurrent-writer kann zwischen beiden ein duplicates osm_id
// einfügen. Kein TRANSACTION-Wrap nötig.
var osmWaysRestoreStmts = []string{
	// Routing-Spalten (ursprünglich aus 000129 osm_trails, umbenannt in 000151)
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS length_m DOUBLE PRECISION",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS avg_slope DOUBLE PRECISION",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS is_lift BOOLEAN DEFAULT FALSE",
	// Enrichment-Spalten (000157)
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS forest_pct SMALLINT",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS noise_score SMALLINT",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS traffic_class SMALLINT",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS protected_area SMALLINT",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS landuse_class SMALLINT",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS is_cycleroute BOOLEAN DEFAULT false",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS is_hikeroute BOOLEAN DEFAULT false",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS cycleroute_network TEXT",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS hikeroute_network TEXT",
	// Coverage-Spalten (000183)
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS urbanization SMALLINT",
	"ALTER TABLE osm_ways ADD COLUMN IF NOT EXISTS river_proximity SMALLINT",
	// W6: Dedup + unique osm_id constraint (000195) — lost after --create.
	// Dedup first: Lua can produce same osm_id with highway+ferry for one way.
	`DELETE FROM osm_ways a USING osm_ways b WHERE a.osm_id = b.osm_id AND a.way_id < b.way_id`,
	"CREATE UNIQUE INDEX IF NOT EXISTS idx_osm_ways_osm_id ON osm_ways (osm_id)",
}

// tableRestoreStmts: Pro osm_*-Tabelle die Liste der ADD COLUMN IF NOT EXISTS
// Statements, die nach osm2pgsql --create erneut ausgeführt werden müssen.
// Nur Spalten auflisten, die NICHT im Lua-Schema (skadia-osm.lua) definiert sind.
// Gated via categoryToRestoreTables unten — Statements laufen nur für Tabellen,
// deren Kategorie in config.Categories enthalten ist.
var tableRestoreStmts = map[string][]string{
	// osm_boundaries — source_region from 000164 (multi-region); country_code
	// is part of the Lua schema.
	"osm_boundaries": {
		"ALTER TABLE osm_boundaries ADD COLUMN IF NOT EXISTS source_region TEXT",
	},
	// Alle anderen Tabellen: nur source_region aus 000164.
	"osm_pois":        {"ALTER TABLE osm_pois ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_forests":     {"ALTER TABLE osm_forests ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_landuse":     {"ALTER TABLE osm_landuse ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_railways":    {"ALTER TABLE osm_railways ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_waterways":   {"ALTER TABLE osm_waterways ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_waters":      {"ALTER TABLE osm_waters ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_glaciers":    {"ALTER TABLE osm_glaciers ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_wetlands":    {"ALTER TABLE osm_wetlands ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_pistes":      {"ALTER TABLE osm_pistes ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_piste_areas": {"ALTER TABLE osm_piste_areas ADD COLUMN IF NOT EXISTS source_region TEXT"},
	"osm_lifts":       {"ALTER TABLE osm_lifts ADD COLUMN IF NOT EXISTS source_region TEXT"},
	// osm_routes: Multi-Region-Tracking läuft über die Junction-Table osm_route_regions
	// (Mig 000164). osm_routes hat daher KEINE source_region-Spalte — deshalb absichtlich
	// kein Eintrag hier. ACHTUNG: Sollte künftig eine Migration source_region (oder eine
	// andere nicht-Lua-Spalte) auf osm_routes hinzufügen, MUSS hier ein Eintrag ergänzt
	// UND "routes" aus restoreExemptCategories entfernt werden, sonst verschwinden die
	// Spalten beim nächsten osm2pgsql --create.
	// osm_route_way_members: role/source aus 000158 sind bereits im aktuellen Lua-Schema.
	// osm_ways: siehe osmWaysRestoreStmts (Spezialfall mit DELETE + UNIQUE INDEX).
}

// categoryToRestoreTables mappt Import-Kategorie → osm_*-Tabellen für Schema-Restore.
// Spiegelt categoryToTable + categoryToPOI (POI-Kategorien → osm_pois).
// osm_ways-Kategorien (ways/ferries/climbing) sind NICHT enthalten — osm_ways wird
// separat über osmWaysRestoreStmts behandelt.
var categoryToRestoreTables = map[string][]string{
	// POI-tragende Kategorien → osm_pois
	"summits":        {"osm_pois"},
	"passes":         {"osm_pois"},
	"settlements":    {"osm_pois"},
	"gastronomy":     {"osm_pois"},
	"accommodation":  {"osm_pois"},
	"infrastructure": {"osm_pois"},
	"transport":      {"osm_pois"},
	"viewpoints":     {"osm_pois"},
	"shops":          {"osm_pois"},
	"sport":          {"osm_pois"},
	"camping":        {"osm_pois"},
	"information":    {"osm_pois"},
	"landmarks":      {"osm_pois"},
	"religion":       {"osm_pois"},
	"wind_turbines":  {"osm_pois"},
	// Eigenständige Tabellen (spiegelt categoryToTable)
	"waterways":  {"osm_waterways", "osm_waters"},
	"forests":    {"osm_forests"},
	"glaciers":   {"osm_glaciers"},
	"wetlands":   {"osm_wetlands"},
	"boundaries": {"osm_boundaries"},
	"pistes":     {"osm_pistes", "osm_piste_areas"},
	"lifts":      {"osm_lifts"},
	"landuse":    {"osm_landuse"},
	"railways":   {"osm_railways"},
	// "routes" intentionally omitted — Multi-Region via Junction-Table, keine Restore-Spalten.
}

// restoreExemptCategories sind Kategorien, die absichtlich kein Mapping in
// categoryToRestoreTables haben: ways/ferries/climbing werden über
// osmWaysRestoreStmts behandelt (Spezialfall mit DELETE + UNIQUE INDEX),
// routes hat keine Restore-Spalten (Multi-Region via osm_route_regions
// Junction-Table, Mig 000164). Eine Kategorie, die weder hier noch in
// categoryToRestoreTables auftaucht, löst in Pipeline.Run eine Warnung aus.
var restoreExemptCategories = map[string]bool{
	"ways":     true,
	"ferries":  true,
	"climbing": true,
	"routes":   true,
}

// Env-Vars für Lua-Script (eine Kategorie kann mehrere Lua-Flags setzen)
var categoryEnvVars = map[string][]string{
	"summits":        {"SKADIA_IMPORT_PEAKS"},
	"passes":         {"SKADIA_IMPORT_PASSES"},
	"lifts":          {"SKADIA_IMPORT_LIFTS"},
	"settlements":    {"SKADIA_IMPORT_SETTLEMENTS"},
	"gastronomy":     {"SKADIA_IMPORT_GASTRONOMY"},
	"accommodation":  {"SKADIA_IMPORT_ACCOMMODATION"},
	"infrastructure": {"SKADIA_IMPORT_INFRASTRUCTURE"},
	"transport":      {"SKADIA_IMPORT_TRANSPORT"},
	"viewpoints":     {"SKADIA_IMPORT_VIEWPOINTS"},
	"shops":          {"SKADIA_IMPORT_SHOPS"},
	"sport":          {"SKADIA_IMPORT_SPORT"},
	"camping":        {"SKADIA_IMPORT_CAMPING"},
	"information":    {"SKADIA_IMPORT_INFORMATION"},
	"landmarks":      {"SKADIA_IMPORT_LANDMARKS"},
	"religion":       {"SKADIA_IMPORT_RELIGION"},
	"ways":           {"SKADIA_IMPORT_WAYS"},
	"waterways":      {"SKADIA_IMPORT_WATERWAYS"},
	"forests":        {"SKADIA_IMPORT_FORESTS"},
	"glaciers":       {"SKADIA_IMPORT_GLACIERS"},
	"wetlands":       {"SKADIA_IMPORT_WETLANDS"},
	"boundaries":     {"SKADIA_IMPORT_BOUNDARIES"},
	"pistes":         {"SKADIA_IMPORT_PISTES"},
	"ferries":        {"SKADIA_IMPORT_FERRIES"},
	"climbing":       {"SKADIA_IMPORT_CLIMBING"},
	"routes":         {"SKADIA_IMPORT_ROUTES"},
	"landuse":        {"SKADIA_IMPORT_LANDUSE"},
	"railways":       {"SKADIA_IMPORT_RAILWAYS"},
	"wind_turbines":  {"SKADIA_IMPORT_WIND_TURBINES"},
}

// Deprecated: Use RunPerRegion() instead. Run imports all regions at once without per-region tracking.
// Run executes the full OSM import pipeline. It reports progress via reporter and never returns an error —
// failures are reported via reporter.Fail().
func (p *Pipeline) Run(ctx context.Context, regions []Region, config PipelineConfig, reporter ProgressReporter) bool {
	categories := config.Categories

	if err := os.MkdirAll(p.DataDir, 0755); err != nil {
		slog.Error("osm import: failed to create data dir", "error", err)
		reportPipelineFailure(reporter, "osm.import.data_dir_create_failed", map[string]any{
			"error": err.Error(),
		}, "Datenverzeichnis konnte nicht erstellt werden: "+err.Error())
		return false
	}

	// Lua-Script in Temp-Datei schreiben
	luaTmp, err := os.CreateTemp("", "skadia-osm-*.lua")
	if err != nil {
		slog.Error("osm import: failed to write lua tmp", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"error": err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	defer os.Remove(luaTmp.Name())
	if _, err := luaTmp.Write(LuaScript); err != nil {
		slog.Error("osm import: failed to write lua content", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"error": err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	luaTmp.Close()

	// === Phase 1: Alle PBFs herunterladen ===
	reporter.SetPhase("download")
	reporter.SetProgress(0)

	var pbfPaths []string
	var downloadedOffset int64
	const maxPBFAge = 7 * 24 * time.Hour

	for _, reg := range regions {
		pbfPath := filepath.Join(p.DataDir, reg.ID+"-latest.osm.pbf")

		// Download-Skip: PBF wiederverwenden wenn jünger als maxPBFAge
		skipDownload := false
		if info, statErr := os.Stat(pbfPath); statErr == nil {
			age := time.Since(info.ModTime())
			if age < maxPBFAge {
				slog.Info("osm import: reusing existing PBF",
					"region", reg.ID, "age", age.Round(time.Hour), "size", info.Size())
				skipDownload = true
				downloadedOffset += info.Size()
			}
		}

		if !skipDownload {
			// Disk-Space-Check: mindestens 8x PBF-Größe frei
			var stat syscall.Statfs_t
			if sysErr := syscall.Statfs(p.DataDir, &stat); sysErr == nil {
				freeBytes := stat.Bavail * uint64(stat.Bsize)
				requiredBytes := uint64(reg.SizeMB) * 1024 * 1024 * 8
				if freeBytes < requiredBytes {
					slog.Error("osm import: insufficient disk space",
						"free_mb", freeBytes/1024/1024,
						"required_mb", requiredBytes/1024/1024,
						"region", reg.ID)
					freeMB := freeBytes / 1024 / 1024
					requiredMB := requiredBytes / 1024 / 1024
					reportPipelineFailure(reporter, "osm.import.insufficient_disk_space", map[string]any{
						"free_mb":     freeMB,
						"required_mb": requiredMB,
						"region_id":   reg.ID,
					}, fmt.Sprintf("Zu wenig Speicherplatz: %d MB frei, ~%d MB benötigt", freeMB, requiredMB))
					return false
				}
			}

			slog.Info("osm import: downloading", "region", reg.ID, "url", reg.URL)
			regionOffset := downloadedOffset
			if err := downloadWithProgress(ctx, reg.URL, pbfPath, func(downloaded, total int64) {
				if total > 0 {
					reporter.SetProgress(regionOffset + downloaded)
				}
			}); err != nil {
				slog.Error("osm import: download failed", "region", reg.ID, "error", err)
				reportPipelineFailure(reporter, "osm.import.download_failed", map[string]any{
					"region_id": reg.ID,
					"label":     reg.Label,
					"error":     err.Error(),
				}, fmt.Sprintf("Download fehlgeschlagen (%s): %s", reg.Label, err.Error()))
				return false
			}
			if info, err := os.Stat(pbfPath); err == nil {
				downloadedOffset += info.Size()
			}
		}

		pbfPaths = append(pbfPaths, pbfPath)
	}

	// === Phase 1.5: osmium Preprocessing (filter + merge) ===
	// Reduziert PBF-Größe um ~40-55% durch Entfernung irrelevanter Tags (Buildings, Adressen, etc.)
	mergedPBF, osmErr := OsmiumPreprocess(ctx, p.DataDir, pbfPaths, reporter)
	if osmErr != nil {
		slog.Error("osm import: osmium preprocessing failed", "error", osmErr)
		reportPipelineFailure(reporter, "osm.import.osmium_preprocess_failed", map[string]any{
			"error": osmErr.Error(),
		}, "osmium Preprocessing fehlgeschlagen: "+osmErr.Error())
		return false
	}
	if mergedPBF != "" {
		pbfPaths = []string{mergedPBF}
		defer CleanupMergedPBF(p.DataDir)
	}

	// === Phase 2: Daten löschen + EIN osm2pgsql-Aufruf mit allen PBFs ===
	reporter.SetPhase("import")
	reporter.SetProgress(0)

	// Alle Regionen als 'importing' markieren (Crash-Recovery: nächster Start erkennt unvollständige Imports)
	for _, reg := range regions {
		p.Pool.Exec(ctx, `
			INSERT INTO osm_import_regions (region_id, label, continent, categories, status)
			VALUES ($1, $2, $3, $4, 'importing')
			ON CONFLICT (region_id) DO UPDATE SET status = 'importing', imported_at = now()`,
			reg.ID, reg.Label, reg.Continent, categories)
	}

	// Gewählte Kategorien EINMAL leeren (vor dem einzigen osm2pgsql-Lauf)
	if err := p.clearOSMData(ctx, categories); err != nil {
		slog.Error("osm import: clearOSMData failed", "error", err)
		reportPipelineFailure(reporter, "osm.import.clear_data_failed", map[string]any{
			"error": err.Error(),
		}, "Datenlöschung fehlgeschlagen: "+err.Error())
		return false
	}

	// Env-Vars für Lua-Script zusammenstellen
	envVars := os.Environ()
	for _, cat := range categories {
		if envVarList, ok := categoryEnvVars[cat]; ok {
			for _, envVar := range envVarList {
				envVars = append(envVars, envVar+"=1")
			}
		}
	}

	// PostgreSQL import tuning passed to osm2pgsql via PGOPTIONS (session-scoped
	// for osm2pgsql's own libpq connections without pinning a pgx pool connection).
	if shouldInjectPGOptions(p.DBURL) {
		maintWorkMemMB, maxParallelMaintWorkers := resolveOSMImportPGTuning(ctx, p.Pool)
		pgOptions := buildOSM2PGSQLPGOptions(getEnvVar(envVars, "PGOPTIONS"), maintWorkMemMB, maxParallelMaintWorkers)
		envVars = setEnvVar(envVars, "PGOPTIONS", pgOptions)
		slog.Info("osm import: PGOPTIONS configured for osm2pgsql",
			"maintenance_work_mem_mb", maintWorkMemMB,
			"max_parallel_maintenance_workers", maxParallelMaintWorkers)
	}

	// Dynamischer Cache: Verfügbaren RAM ermitteln und osm2pgsql --cache setzen.
	// --flat-nodes (100 GB Sparse-Datei) wird nur als Fallback verwendet wenn RAM nicht reicht.
	// Vorher: --flat-nodes + --cache 0 → WORST CASE für Performance (jeder Node-Lookup = Disk I/O).
	var totalPBFBytes int64
	for _, p := range pbfPaths {
		if info, err := os.Stat(p); err == nil {
			totalPBFBytes += info.Size()
		}
	}
	cacheMB := computeCacheMB(totalPBFBytes)

	args := []string{
		"--database", p.DBURL,
		"--output=flex",
		"--style", luaTmp.Name(),
		"--slim", "--drop",
	}

	flatNodesPath := filepath.Join(p.DataDir, "flat-nodes.bin")
	if cacheMB > 0 {
		args = append(args, "--cache", strconv.Itoa(cacheMB))
		slog.Info("osm import: using RAM cache", "cache_mb", cacheMB, "pbf_total_mb", totalPBFBytes/(1024*1024))
	} else {
		// Fallback: --flat-nodes wenn zu wenig RAM (< 512 MB frei)
		os.Remove(flatNodesPath) // Stale flat-nodes entfernen
		args = append(args, "--flat-nodes", flatNodesPath, "--cache", "0")
		slog.Warn("osm import: insufficient RAM, falling back to --flat-nodes",
			"pbf_total_mb", totalPBFBytes/(1024*1024))
	}

	args = append(args, pbfPaths...)

	cmd := exec.CommandContext(ctx, "osm2pgsql", args...)
	cmd.Env = envVars

	// stderr für Logging + Fortschritt
	stderr, _ := cmd.StderrPipe()
	importStart := time.Now()
	if err := cmd.Start(); err != nil {
		slog.Error("osm import: osm2pgsql start failed", "error", err)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_start_failed", map[string]any{
			"error": err.Error(),
		}, "osm2pgsql konnte nicht gestartet werden: "+err.Error())
		return false
	}

	// Letzte stderr-Zeilen für Fehlerbericht sammeln
	var lastLines []string
	var lastLinesMu sync.Mutex

	go func() {
		scanner := bufio.NewScanner(stderr)
		scanner.Buffer(make([]byte, 0, 1024*1024), 1024*1024) // 1 MB Buffer
		for scanner.Scan() {
			line := scanner.Text()
			slog.Info("osm2pgsql", "line", line)

			lastLinesMu.Lock()
			lastLines = append(lastLines, line)
			if len(lastLines) > 5 {
				lastLines = lastLines[len(lastLines)-5:]
			}
			lastLinesMu.Unlock()

			// Node-Fortschritt (erste Phase)
			if m := osmProgressNodeRe.FindStringSubmatch(line); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					reporter.SetProgress(int64(n) * 1000)
				}
			}
			// Way-Fortschritt (zweite Phase)
			if m := osmProgressWayRe.FindStringSubmatch(line); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					reporter.SetProgress(int64(n) * 1000)
				}
			}
		}
		if err := scanner.Err(); err != nil {
			slog.Warn("osm2pgsql: scanner error, draining stderr to prevent deadlock", "error", err)
		}
		// Drain remaining stderr to prevent pipe deadlock — if the scanner
		// fails (token too long), osm2pgsql blocks on write(stderr) unless
		// someone keeps reading. This was the root cause of imports silently
		// hanging for hours without error or completion.
		io.Copy(io.Discard, stderr)
	}()

	if err := cmd.Wait(); err != nil {
		lastLinesMu.Lock()
		errDetail := strings.Join(lastLines, "\n")
		lastLinesMu.Unlock()
		slog.Error("osm import: osm2pgsql failed", "error", err, "last_output", errDetail)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_failed", map[string]any{
			"error":       err.Error(),
			"last_output": errDetail,
		}, fmt.Sprintf("osm2pgsql fehlgeschlagen: %s\n%s", err.Error(), errDetail))
		return false
	}
	slog.Info("osm import: osm2pgsql completed", "regions", len(regions))

	durationS := int(time.Since(importStart).Seconds())

	// Alle Regionen in osm_import_regions eintragen
	for _, reg := range regions {
		pbfPath := filepath.Join(p.DataDir, reg.ID+"-latest.osm.pbf")
		pbfInfo, _ := os.Stat(pbfPath)
		var pbfSize int64
		if pbfInfo != nil {
			pbfSize = pbfInfo.Size()
		}
		_, regErr := p.Pool.Exec(ctx, `
			INSERT INTO osm_import_regions (region_id, label, continent, pbf_size_bytes, categories, import_duration_s, status)
			VALUES ($1, $2, $3, $4, $5, $6, 'imported')
			ON CONFLICT (region_id) DO UPDATE SET
				imported_at = now(), pbf_size_bytes = $4,
				categories = $5,
				import_duration_s = $6, status = 'imported'`,
			reg.ID, reg.Label, reg.Continent, pbfSize, categories, durationS)
		if regErr != nil {
			slog.Warn("osm import: failed to track region", "region", reg.ID, "error", regErr)
		}

		// PBF für BRouter-Build aufbewahren wenn angefordert
		if !config.BuildBRouter {
			os.Remove(pbfPath)
		}
	}

	// flat-nodes Datei aufräumen (nur vorhanden wenn Fallback-Modus aktiv war)
	os.Remove(flatNodesPath)

	// === Schema restore: osm2pgsql --create drops all migration-managed columns ===
	// osm2pgsql rebuilds public.osm_* from the Lua schema only. Every column added
	// by a migration (source_region, routing, enrichment, coverage) is missing
	// afterwards. ADD COLUMN IF NOT EXISTS is idempotent, so this is safe.
	// Gated: only tables whose category is selected in `categories`.

	// osm_ways: Spezialfall mit zusätzlicher Dedup + UNIQUE INDEX.
	// osm_ways entstand als Umbenennung von osm_trails (000151).
	if slices.Contains(categories, "ways") || slices.Contains(categories, "ferries") || slices.Contains(categories, "climbing") {
		for _, stmt := range osmWaysRestoreStmts {
			if _, err := p.Pool.Exec(ctx, stmt); err != nil {
				slog.Warn("osm import: schema restore failed", "table", "osm_ways", "error", err)
			}
		}
	}

	// Alle anderen osm_*-Tabellen: Migration-Spalten aus `tableRestoreStmts` wiederherstellen.
	// Doppelte Tabellen-Restores vermeiden (z.B. viele POI-Kategorien → osm_pois).
	restoredTables := make(map[string]bool, len(tableRestoreStmts))
	for _, cat := range categories {
		tables := categoryToRestoreTables[cat]
		if tables == nil && !restoreExemptCategories[cat] {
			// Unbekannte oder neue Kategorie ohne Restore-Mapping. Silent-skip wäre
			// gefährlich: Migrations-Spalten (source_region etc.) gingen nach dem
			// nächsten osm2pgsql --create verloren. Loud warning damit ein zukünftiger
			// Kategorie-Add nicht vergisst das Mapping zu pflegen.
			slog.Warn("osm import: no schema-restore mapping for category", "category", cat)
			continue
		}
		for _, table := range tables {
			if restoredTables[table] {
				continue
			}
			restoredTables[table] = true
			for _, stmt := range tableRestoreStmts[table] {
				if _, err := p.Pool.Exec(ctx, stmt); err != nil {
					slog.Warn("osm import: schema restore failed", "table", table, "error", err)
				}
			}
		}
	}

	// === LZ4-Kompression auf geom + tags Spalten (nach --create gehen Migration-Settings verloren) ===
	lz4Tables := []struct{ table, col string }{
		{"osm_pois", "geom"},
		{"osm_pois", "tags"},
		{"osm_ways", "geom"},
		{"osm_ways", "tags"},
		{"osm_lifts", "geom"},
		// osm_lifts hat keine tags-Spalte
		{"osm_waterways", "geom"},
		// osm_waterways hat keine tags-Spalte
		{"osm_waters", "geom"},
		{"osm_pistes", "geom"},
		{"osm_pistes", "tags"},
		{"osm_forests", "geom"},
		{"osm_glaciers", "geom"},
		{"osm_wetlands", "geom"},
		{"osm_routes", "geom"},
		{"osm_routes", "tags"},
		{"osm_boundaries", "geom"},
		// osm_boundaries hat keine tags-Spalte
		{"osm_landuse", "geom"},
		{"osm_railways", "geom"},
		{"osm_piste_areas", "geom"},
		{"osm_piste_areas", "tags"},
	}
	for _, t := range lz4Tables {
		if _, err := p.Pool.Exec(ctx, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET COMPRESSION lz4", t.table, t.col)); err != nil {
			slog.Warn("osm import: lz4 compression failed", "table", t.table, "column", t.col, "error", err)
		}
	}

	// === Phase 3: Indizieren (parallel mit Semaphore) ===
	// Max 4 gleichzeitige GIST-Builds — begrenzt Peak-RAM,
	// trotzdem ~2x schneller als sequentiell.
	reporter.SetPhase("index")

	indexGroups := buildParallelIndexGroups(categories)
	var completed int64
	for _, group := range indexGroups {
		sem := make(chan struct{}, maxParallelDBOps)
		var wg sync.WaitGroup
		for _, stmt := range group {
			// Context-Check vor Semaphore-Send verhindert Blockade nach Cancel
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				break
			}
			if ctx.Err() != nil {
				break
			}
			wg.Go(func() {
				defer func() { <-sem }()
				if _, err := p.Pool.Exec(ctx, stmt); err != nil {
					slog.Warn("osm import: index step failed", "stmt", stmt, "error", err)
				}
			})
		}
		wg.Wait()
		completed += int64(len(group))
		reporter.SetProgress(completed)
	}

	// === Phase 4: Optimieren (nur betroffene Tabellen, parallel) ===
	reporter.SetPhase("optimize")

	catSet := make(map[string]bool, len(categories))
	for _, c := range categories {
		catSet[c] = true
	}

	// Quantize + Berechnungen — nur für tatsächlich importierte Kategorien
	type optQuery struct {
		cats  []string // mindestens eine muss aktiv sein
		query string
	}
	allOpts := []optQuery{
		{[]string{"summits", "passes", "settlements", "gastronomy", "accommodation",
			"infrastructure", "transport", "viewpoints", "shops", "sport",
			"camping", "information", "landmarks", "religion"},
			"UPDATE osm_pois SET geom = ST_MakeValid(ST_QuantizeCoordinates(ST_MakeValid(geom), 6))"},
		{[]string{"ways", "ferries", "climbing"}, "UPDATE osm_ways SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"lifts"}, "UPDATE osm_lifts SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"waterways"}, "UPDATE osm_waterways SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"waterways"}, "UPDATE osm_waters SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"pistes"}, "UPDATE osm_pistes SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"pistes"}, "UPDATE osm_piste_areas SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"landuse"}, "UPDATE osm_landuse SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"railways"}, "UPDATE osm_railways SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"forests"}, "UPDATE osm_forests SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"glaciers"}, "UPDATE osm_glaciers SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"wetlands"}, "UPDATE osm_wetlands SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"routes"}, "UPDATE osm_routes SET geom = ST_QuantizeCoordinates(geom, 6)"},
		{[]string{"ways", "ferries", "climbing"}, "UPDATE osm_ways SET length_m = ST_Length(geom::geography) WHERE length_m IS NULL OR length_m = 0"},
		{[]string{"routes"}, "UPDATE osm_routes SET distance = ST_Length(geom::geography) / 1000.0 WHERE distance IS NULL"},
	}

	// Parallele UPDATEs (verschiedene Tabellen = kein Lock-Konflikt)
	var optimizeStmts []string
	for _, opt := range allOpts {
		for _, c := range opt.cats {
			if catSet[c] {
				optimizeStmts = append(optimizeStmts, opt.query)
				break
			}
		}
	}

	{
		sem := make(chan struct{}, maxParallelDBOps)
		var wg sync.WaitGroup
		for _, q := range optimizeStmts {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				break
			}
			if ctx.Err() != nil {
				break
			}
			wg.Go(func() {
				defer func() { <-sem }()
				if _, err := p.Pool.Exec(ctx, q); err != nil {
					preview := q
					if len(preview) > 60 {
						preview = preview[:60]
					}
					slog.Warn("osm import: optimize step failed", "query", preview, "error", err)
				}
			})
		}
		wg.Wait()
	}

	// VACUUM ANALYZE sequentiell (kann nicht parallel auf gleicher Tabelle laufen),
	// nur für betroffene Tabellen
	vacuumTables := buildVacuumTables(categories)
	for _, tbl := range vacuumTables {
		if _, err := p.Pool.Exec(ctx, "VACUUM ANALYZE "+tbl); err != nil {
			slog.Warn("osm import: vacuum failed", "table", tbl, "error", err)
		}
	}

	// Phase 5 (Trail-Topologie) removed: pgr_createTopology removed in pgRouting 4.0.1.
	// BadRouter's CSR graph builder computes topology from osm_ways directly.

	// === Import abgeschlossen — Enrichment wird vom Handler als separater Job gestartet ===
	reporter.Complete()
	slog.Info("osm import: completed (enrichment starts separately)")
	return true
}

// RunEnrichmentAndSplitting führt Spatial Enrichment + Intersection Splitting aus.
// Kann als separater Background-Job nach dem Import laufen.
func (p *Pipeline) RunEnrichmentAndSplitting(ctx context.Context,
	regionFilter string, reporter ProgressReporter) {
	reporter.SetPhase("enrichment")
	reporter.SetProgress(0)
	slog.Info("osm enrichment: starting spatial enrichment")

	// Coverage Layer: subdivided polygon tables no longer needed — Go in-memory rasterization
	// replaces SQL-based polygon joins (forest, landuse, water, protected, urbanization, river, noise).

	if err := RunSpatialEnrichment(ctx, p.Pool, regionFilter, func(current, total int64) {
		if current == 0 && total > 0 {
			reporter.SetTotal(total)
		}
		reporter.SetProgress(current)
	}); err != nil {
		slog.Error("osm enrichment: spatial enrichment failed", "error", err)
		reportPipelineFailure(reporter, "osm.enrichment.spatial_failed", map[string]any{
			"error": err.Error(),
		}, "Spatial Enrichment fehlgeschlagen: "+err.Error())
		return
	}

	// SplitAtIntersections removed: osm_ways_noded is no longer consumed.
	// The Go-side topology builder (routing/graph/topology.go: BuildTopology)
	// reads osm_ways directly and creates per-vertex-pair edges with
	// coordinate-hashing for intersection detection. pgr_createTopology
	// was already non-fatal (removed in pgRouting 4.0+).

	reporter.Complete()
	slog.Info("osm enrichment: completed")
}

// RunTopologyOnly was removed: pgr_createTopology was removed in pgRouting 4.0.1,
// and BadRouter's CSR graph builder (routing/graph/topology.go) computes topology
// directly from osm_ways coordinates. No SQL-based topology needed.

// clearOSMData löscht die Daten der gewählten Kategorien:
// osm_pois wird per DELETE mit category-Filter geleert, andere Tabellen per TRUNCATE.
func (p *Pipeline) clearOSMData(ctx context.Context, categories []string) error {
	var poiCategories []string
	var tablesToTruncate []string

	for _, cat := range categories {
		if pois, ok := categoryToPOI[cat]; ok {
			poiCategories = append(poiCategories, pois...)
		}
		if tables, ok := categoryToTable[cat]; ok {
			tablesToTruncate = append(tablesToTruncate, tables...)
		}
	}

	if len(poiCategories) > 0 {
		_, err := p.Pool.Exec(ctx,
			"DELETE FROM osm_pois WHERE category = ANY($1)", poiCategories)
		if err != nil {
			return err
		}
	}
	// Saddles are passes (category 'pass', subtype 'saddle') but are imported
	// with the summits as well (skadia-osm.lua): a summit import must replace
	// them too, otherwise the previous saddles stay next to the new ones.
	if slices.Contains(categories, "summits") && !slices.Contains(categories, "passes") {
		if _, err := p.Pool.Exec(ctx,
			"DELETE FROM osm_pois WHERE category = 'pass' AND subtype = 'saddle'"); err != nil {
			return err
		}
	}
	for _, table := range tablesToTruncate {
		_, err := p.Pool.Exec(ctx, "TRUNCATE "+table+" CASCADE")
		if err != nil {
			return err
		}
	}
	// osm_ways: Wenn alle Sub-Kategorien gewählt → TRUNCATE (schneller als 3 DELETEs)
	hasWays, hasFerries, hasClimbing := false, false, false
	for _, cat := range categories {
		switch cat {
		case "ways":
			hasWays = true
		case "ferries":
			hasFerries = true
		case "climbing":
			hasClimbing = true
		}
	}
	if hasWays && hasFerries && hasClimbing {
		if _, err := p.Pool.Exec(ctx, "TRUNCATE osm_ways CASCADE"); err != nil {
			return err
		}
	} else {
		// Gezieltes DELETE schützt ferry/via_ferrata-Rows die als separate Kategorie verwaltet werden
		for _, cat := range categories {
			var sql string
			switch cat {
			case "ways":
				sql = "DELETE FROM osm_ways WHERE highway NOT IN ('ferry', 'via_ferrata')"
			case "ferries":
				sql = "DELETE FROM osm_ways WHERE highway = 'ferry'"
			case "climbing":
				sql = "DELETE FROM osm_ways WHERE highway = 'via_ferrata'"
			}
			if sql != "" {
				if _, err := p.Pool.Exec(ctx, sql); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// downloadWithProgress lädt eine Datei herunter und ruft progress(downloaded, total) auf.
func downloadWithProgress(ctx context.Context, url, destPath string, progress func(downloaded, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}

	total := resp.ContentLength
	f, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer f.Close()

	var downloaded int64
	var lastProgressAt time.Time
	buf := make([]byte, 256*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			downloaded += int64(n)
			if time.Since(lastProgressAt) >= 2*time.Second {
				progress(downloaded, total)
				lastProgressAt = time.Now()
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	progress(downloaded, total) // Final update
	return nil
}

// buildParallelIndexGroups gibt Gruppen von Statements zurück, die parallel ausgeführt werden können.
// Gruppe 1: CREATE INDEX (auf verschiedenen Tabellen → parallelisierbar)
// Gruppe 2: ANALYZE (nach allen Indexes)
func buildParallelIndexGroups(categories []string) [][]string {
	catSet := make(map[string]bool)
	for _, c := range categories {
		catSet[c] = true
	}

	type indexDef struct {
		cat   string
		name  string
		table string
		extra string
	}

	allIndexes := []indexDef{
		{"lifts", "osm_lifts_geog_idx", "osm_lifts", "USING gist ((geom::geography))"},
		// osm_ways_geog_idx removed — 6.6 GB unused index (Migration 000194).
		// No query uses ST_DWithin/ST_Distance on osm_ways with geography cast.
		{"waterways", "osm_waterways_geog_idx", "osm_waterways", "USING gist ((geom::geography))"},
		{"waterways", "osm_waters_geog_idx", "osm_waters", "USING gist ((geom::geography))"},
		{"forests", "osm_forests_geog_idx", "osm_forests", "USING gist (geom)"},
		{"wetlands", "osm_wetlands_geog_idx", "osm_wetlands", "USING gist ((geom::geography))"},
		{"glaciers", "osm_glaciers_geog_idx", "osm_glaciers", "USING gist ((geom::geography))"},
		{"boundaries", "osm_boundaries_geog_idx", "osm_boundaries", "USING gist ((geom::geography))"},
		{"pistes", "osm_pistes_geog_idx", "osm_pistes", "USING gist ((geom::geography))"},
		{"routes", "osm_routes_geog_idx", "osm_routes", "USING gist ((geom::geography))"},
		{"landuse", "idx_osm_landuse_geom", "osm_landuse", "USING GIST (geom)"},
		{"landuse", "idx_osm_landuse_type", "osm_landuse", "(landuse)"},
		{"railways", "idx_osm_railways_geom", "osm_railways", "USING GIST (geom)"},
		{"pistes", "idx_osm_piste_areas_geom", "osm_piste_areas", "USING GIST (geom)"},
	}

	var indexStmts []string
	analyzeTables := make(map[string]bool)

	// osm_pois: ANALYZE wenn mindestens eine POI-Kategorie importiert wurde
	poiCats := []string{
		"summits", "passes", "settlements", "gastronomy", "accommodation",
		"infrastructure", "transport", "viewpoints", "shops", "sport",
		"camping", "information", "landmarks", "religion",
	}
	for _, pc := range poiCats {
		if catSet[pc] {
			analyzeTables["osm_pois"] = true
			// osm_pois: Partial GIST indexes + category B-Tree + trigram (lost in --create mode)
			poisIndexes := []string{
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_geom ON osm_pois USING GIST(geom)",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_summit ON osm_pois USING GIST(geom) WHERE category = 'summit'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_pass ON osm_pois USING GIST(geom) WHERE category = 'pass'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_settlement ON osm_pois USING GIST(geom) WHERE category = 'settlement'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_gastronomy ON osm_pois USING GIST(geom) WHERE category = 'gastronomy'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_accommodation ON osm_pois USING GIST(geom) WHERE category = 'accommodation'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_shelter ON osm_pois USING GIST(geom) WHERE category = 'shelter'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_water_supply ON osm_pois USING GIST(geom) WHERE category = 'water_supply'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_transport ON osm_pois USING GIST(geom) WHERE category = 'transport'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_parking ON osm_pois USING GIST(geom) WHERE category = 'parking'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_viewpoint ON osm_pois USING GIST(geom) WHERE category = 'viewpoint'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_shop ON osm_pois USING GIST(geom) WHERE category = 'shop'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_barrier ON osm_pois USING GIST(geom) WHERE category = 'barrier'",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_category ON osm_pois(category)",
				// (osm_type, osm_id) joins: summit tiles below zoom 10, summit collection.
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_osm_id ON osm_pois(osm_id)",
				"CREATE INDEX IF NOT EXISTS idx_osm_pois_name_trgm ON osm_pois USING GIN(name gin_trgm_ops) WHERE name IS NOT NULL",
			}
			indexStmts = append(indexStmts, poisIndexes...)
			break
		}
	}

	for _, idx := range allIndexes {
		if !catSet[idx.cat] {
			continue
		}
		indexStmts = append(indexStmts, fmt.Sprintf(
			"CREATE INDEX IF NOT EXISTS %s ON %s %s",
			idx.name, idx.table, idx.extra,
		))
		analyzeTables[idx.table] = true
	}

	var analyzeStmts []string
	for table := range analyzeTables {
		analyzeStmts = append(analyzeStmts, "ANALYZE "+table)
	}

	var groups [][]string
	if len(indexStmts) > 0 {
		groups = append(groups, indexStmts)
	}
	grantTables := buildVacuumTables(categories)
	if len(grantTables) > 0 {
		grantStmts := make([]string, 0, len(grantTables))
		for _, table := range grantTables {
			grantStmts = append(grantStmts, osmTableGrantStmts(table)...)
		}
		slices.Sort(grantStmts)
		groups = append(groups, grantStmts)
	}
	if len(analyzeStmts) > 0 {
		groups = append(groups, analyzeStmts)
	}
	return groups
}

// buildVacuumTables gibt die Tabellennamen zurück, die nach dem Import ein VACUUM ANALYZE brauchen.
func buildVacuumTables(categories []string) []string {
	catSet := make(map[string]bool, len(categories))
	for _, c := range categories {
		catSet[c] = true
	}

	// Kategorie → betroffene Tabelle(n)
	catToTables := map[string][]string{
		"summits": {"osm_pois"}, "passes": {"osm_pois"}, "settlements": {"osm_pois"},
		"gastronomy": {"osm_pois"}, "accommodation": {"osm_pois"}, "infrastructure": {"osm_pois"},
		"transport": {"osm_pois"}, "viewpoints": {"osm_pois"}, "shops": {"osm_pois"},
		"sport": {"osm_pois"}, "camping": {"osm_pois"}, "information": {"osm_pois"},
		"landmarks": {"osm_pois"}, "religion": {"osm_pois"},
		"ways":       {"osm_ways"},
		"ferries":    {"osm_ways"},
		"climbing":   {"osm_ways"},
		"lifts":      {"osm_lifts"},
		"waterways":  {"osm_waterways", "osm_waters"},
		"forests":    {"osm_forests"},
		"glaciers":   {"osm_glaciers"},
		"wetlands":   {"osm_wetlands"},
		"boundaries": {"osm_boundaries"},
		"pistes":     {"osm_pistes", "osm_piste_areas"},
		"routes":     {"osm_routes"},
		"landuse":    {"osm_landuse"},
		"railways":   {"osm_railways"},
	}

	seen := make(map[string]bool)
	var tables []string
	for _, cat := range categories {
		if !catSet[cat] {
			continue
		}
		for _, tbl := range catToTables[cat] {
			if !seen[tbl] {
				seen[tbl] = true
				tables = append(tables, tbl)
			}
		}
	}
	return tables
}

// computeCacheMB calculates the optimal osm2pgsql --cache value in MB.
// Reads available RAM from /proc/meminfo (Linux). Returns 0 if RAM is insufficient
// (caller should fall back to --flat-nodes).
// Scales dynamically: uses 40% of available RAM, capped at 2x PBF size.
func computeCacheMB(totalPBFBytes int64) int {
	availMB := availableRAMMB()
	pbfMB := max(totalPBFBytes/(1024*1024), 1)

	// Mindestens 1 GB RAM frei → Cache verwenden
	if availMB < 1024 {
		slog.Warn("osm import: insufficient RAM for cache, using --flat-nodes",
			"available_mb", availMB)
		return 0
	}

	// 40% of available RAM
	cacheMB := availMB * 40 / 100
	// Cap at 2x PBF size (more is wasteful) — but only if maxCache > 256
	if maxCache := pbfMB * 2; cacheMB > maxCache && maxCache > 256 {
		cacheMB = maxCache
	}
	// Floor: mindestens 256 MB
	if cacheMB < 256 {
		cacheMB = 256
	}

	slog.Info("osm import: cache calculation",
		"available_ram_mb", availMB, "pbf_total_mb", pbfMB, "cache_mb", cacheMB)
	return int(cacheMB)
}

// availableRAMMB reads MemAvailable from /proc/meminfo.
// Returns a conservative fallback (2048 MB) if detection fails.
func availableRAMMB() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 2048
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					return kb / 1024
				}
			}
		}
	}
	return 2048
}

// sanitizeStagingSchema validates a staging schema name contains only safe characters.
// [I5] SQL injection defense — only alphanumeric + underscore allowed.
var validSchemaRe = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

// querier abstracts pgxpool.Pool and pgx.Tx so that ClearRegionData / ImportRegionFromStaging
// can run either standalone or inside a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type pgTuningInput struct {
	AvailRAMMB          int64
	HasSharedBuffers    bool
	PGSharedBuffersMB   int64
	HasMaintWorkMem     bool
	PGMaintWorkMemMB    int64
	HasMaxParallelMaint bool
	PGMaxParallelMaint  int
}

// shouldInjectPGOptions returns false when PGOPTIONS injection is explicitly
// disabled (e.g. PgBouncer / RDS Proxy deployments that reject startup options)
// or when dbURL already supplies an explicit options query parameter.
func shouldInjectPGOptions(dbURL string) bool {
	if os.Getenv("SKADIA_OSM_DISABLE_PGOPTIONS") == "1" {
		return false
	}
	if u, err := url.Parse(dbURL); err == nil {
		if u.Query().Has("options") {
			return false
		}
	}
	return true
}

// resolveOSMImportPGTuning determines safe per-session PostgreSQL tuning values
// for osm2pgsql's libpq connections (passed via PGOPTIONS). When the live server's
// shared_buffers / maintenance_work_mem settings can be inspected, maintenance_work_mem
// is bounded so concurrent osm2pgsql index-build sessions stay within PostgreSQL's
// container memory limit.
func resolveOSMImportPGTuning(ctx context.Context, pool *pgxpool.Pool) (maintWorkMemMB int64, maxParallelMaintWorkers int) {
	in := pgTuningInput{AvailRAMMB: availableRAMMB()}
	if pool == nil {
		return computeOSMImportPGTuning(in)
	}

	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	rows, err := pool.Query(queryCtx, `
		SELECT name, setting, COALESCE(unit, '')
		FROM pg_settings
		WHERE name IN ('shared_buffers', 'maintenance_work_mem', 'max_parallel_maintenance_workers')
	`)
	if err != nil {
		slog.Warn("osm import: failed to inspect pg_settings for tuning (using fallback)", "error", err)
		return computeOSMImportPGTuning(in)
	}
	defer rows.Close()

	for rows.Next() {
		var name, setting, unit string
		if scanErr := rows.Scan(&name, &setting, &unit); scanErr != nil {
			continue
		}
		val, parseErr := strconv.ParseInt(setting, 10, 64)
		if parseErr != nil {
			continue
		}
		switch name {
		case "shared_buffers":
			if mb, ok := pgSettingToMB(val, unit); ok {
				in.HasSharedBuffers = true
				in.PGSharedBuffersMB = mb
			}
		case "maintenance_work_mem":
			if mb, ok := pgSettingToMB(val, unit); ok {
				in.HasMaintWorkMem = true
				in.PGMaintWorkMemMB = mb
			}
		case "max_parallel_maintenance_workers":
			if workers, atoiErr := strconv.Atoi(setting); atoiErr == nil && workers >= 0 && workers <= 1024 {
				in.HasMaxParallelMaint = true
				in.PGMaxParallelMaint = workers
			}
		}
	}
	if err := rows.Err(); err != nil {
		slog.Warn("osm import: pg_settings iteration error (using fallback)", "error", err)
		return computeOSMImportPGTuning(pgTuningInput{AvailRAMMB: in.AvailRAMMB})
	}
	return computeOSMImportPGTuning(in)
}

func pgSettingToMB(val int64, unit string) (int64, bool) {
	switch unit {
	case "B":
		return val / (1024 * 1024), true
	case "kB":
		return val / 1024, true
	case "8kB":
		return (val * 8) / 1024, true
	case "16kB":
		return (val * 16) / 1024, true
	case "32kB":
		return (val * 32) / 1024, true
	case "MB":
		return val, true
	case "GB":
		return val * 1024, true
	case "TB":
		return val * 1024 * 1024, true
	default:
		return 0, false
	}
}

func computeOSMImportPGTuning(in pgTuningInput) (maintWorkMemMB int64, maxParallelMaintWorkers int) {
	if in.HasSharedBuffers {
		// osm2pgsql opens up to ~4 concurrent connections during Stage 2 index
		// builds. Bound per-session maintenance_work_mem to shared_buffers/6
		// (capped at 1024MB) so 4 concurrent sessions + shared_buffers stay
		// safely below Postgres's container mem_limit (e.g. 4GB shared_buffers +
		// 4*682MB = 6.7GB < 8GB), while never lowering below PostgreSQL's own
		// configured maintenance_work_mem.
		sharedMB := max(in.PGSharedBuffersMB, 1)
		pgCap := max(sharedMB/6, 64)
		target := min(min(in.AvailRAMMB*10/100, 1024), pgCap)
		floor := int64(64)
		if in.HasMaintWorkMem {
			floor = max(in.PGMaintWorkMemMB, 64)
		}
		maintWorkMemMB = max(target, floor)

		// Preserve explicit 0 (operator disabled parallel maintenance workers).
		if in.HasMaxParallelMaint && in.PGMaxParallelMaint == 0 {
			return maintWorkMemMB, 0
		}
		if sharedMB < 1024 {
			if in.HasMaxParallelMaint {
				maxParallelMaintWorkers = min(in.PGMaxParallelMaint, 2)
			} else {
				maxParallelMaintWorkers = 2
			}
		} else {
			maxParallelMaintWorkers = max(in.PGMaxParallelMaint, 4)
		}
		return maintWorkMemMB, maxParallelMaintWorkers
	}

	// Conservative fallback when pg_settings cannot be read.
	maintWorkMemMB = max(min(in.AvailRAMMB*10/100, 512), 128)
	return maintWorkMemMB, 2
}

// buildOSM2PGSQLPGOptions prepends Skadia's computed defaults before any
// operator-supplied PGOPTIONS so operator flags win (PostgreSQL parses -c
// options left-to-right) and a trailing backslash in existing cannot escape
// the separator before Skadia's flags.
func buildOSM2PGSQLPGOptions(existing string, maintWorkMemMB int64, maxParallelMaintWorkers int) string {
	tuning := fmt.Sprintf("-c maintenance_work_mem=%dMB -c max_parallel_maintenance_workers=%d",
		maintWorkMemMB, maxParallelMaintWorkers)
	existing = strings.TrimSpace(existing)
	if existing == "" {
		return tuning
	}
	return tuning + " " + existing
}

func getEnvVar(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return strings.TrimPrefix(env[i], prefix)
		}
	}
	return ""
}

func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

// ClearRegionData removes all OSM data associated with a specific region.
// Junction tables (osm_way_regions, osm_route_regions) track ownership — orphaned
// ways/routes (no remaining region) are cleaned up afterward.
func (p *Pipeline) ClearRegionData(ctx context.Context, regionID string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin clear region transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := clearRegionData(ctx, tx, regionID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit clear region transaction: %w", err)
	}
	return nil
}

func clearRegionData(ctx context.Context, q querier, regionID string) error {
	slog.Info("osm import: clearing region data", "region", regionID)

	// Step 1: Collect osm_ids that will be orphaned (region-exclusive ways/routes).
	// Do this BEFORE deleting junction entries, so we know which IDs to target.
	// A way is region-exclusive if it belongs ONLY to this region (no other region owns it).
	// Using TEMP tables to avoid scanning the entire osm_ways/osm_routes tables later.
	if _, err := q.Exec(ctx, `DROP TABLE IF EXISTS pg_temp._clear_way_ids`); err != nil {
		return fmt.Errorf("drop temp _clear_way_ids: %w", err)
	}
	if _, err := q.Exec(ctx, `CREATE TEMP TABLE _clear_way_ids ON COMMIT DROP AS
		SELECT wr.osm_id FROM osm_way_regions wr
		WHERE wr.region_id = $1
		  AND NOT EXISTS (
			SELECT 1 FROM osm_way_regions wr2
			WHERE wr2.osm_id = wr.osm_id AND wr2.region_id != $1
		  )`, regionID); err != nil {
		return fmt.Errorf("clear osm_way_regions: %w", err)
	}
	if _, err := q.Exec(ctx, `DROP TABLE IF EXISTS pg_temp._clear_route_ids`); err != nil {
		return fmt.Errorf("drop temp _clear_route_ids: %w", err)
	}
	if _, err := q.Exec(ctx, `CREATE TEMP TABLE _clear_route_ids ON COMMIT DROP AS
		SELECT rr.osm_id FROM osm_route_regions rr
		WHERE rr.region_id = $1
		  AND NOT EXISTS (
			SELECT 1 FROM osm_route_regions rr2
			WHERE rr2.osm_id = rr.osm_id AND rr2.region_id != $1
		  )`, regionID); err != nil {
		return fmt.Errorf("clear osm_route_regions: %w", err)
	}

	// Step 2: Delete route_way_members for orphaned routes AND orphaned ways.
	// Must happen BEFORE deleting the routes/ways themselves, using the collected IDs.
	// Two targeted deletes using pre-collected temp tables — no full table scan.
	if _, err := q.Exec(ctx, `DELETE FROM osm_route_way_members m
		WHERE m.route_osm_id IN (SELECT osm_id FROM _clear_route_ids)`); err != nil {
		return fmt.Errorf("clear osm_route_way_members: %w", err)
	}
	if _, err := q.Exec(ctx, `DELETE FROM osm_route_way_members m
		WHERE m.way_osm_id IN (SELECT osm_id FROM _clear_way_ids)`); err != nil {
		return fmt.Errorf("clear osm_route_way_members: %w", err)
	}

	// Step 3: Junction-Tables: Region-Ownership entfernen
	for _, jt := range []string{"osm_way_regions", "osm_route_regions"} {
		if _, err := q.Exec(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE region_id = $1", jt), regionID); err != nil {
			return fmt.Errorf("clear %s: %w", jt, err)
		}
	}

	// Step 4: Delete orphaned ways/routes using the pre-collected IDs (not full table scan).
	if _, err := q.Exec(ctx, `DELETE FROM osm_ways w WHERE w.osm_id IN (SELECT osm_id FROM _clear_way_ids)`); err != nil {
		return fmt.Errorf("clear osm_ways: %w", err)
	}
	if _, err := q.Exec(ctx, `DELETE FROM osm_routes r WHERE r.osm_id IN (SELECT osm_id FROM _clear_route_ids)`); err != nil {
		return fmt.Errorf("clear osm_routes: %w", err)
	}

	// Step 5: Alle Tabellen mit source_region
	for _, table := range []string{
		"osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
	} {
		if _, err := q.Exec(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE source_region = $1", table), regionID); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}

	// Temp tables are dropped on commit (ON COMMIT DROP).
	slog.Info("osm import: region data cleared", "region", regionID)
	return nil
}

// ImportRegionFromStaging copies data from the staging schema into public tables.
// [C1] Column names are read dynamically from information_schema.columns (intersection
// of staging and public schema columns). Hardcoded column lists are forbidden.
// osm_ways/osm_routes: INSERT + junction table registration.
// All others: INSERT with source_region.
func (p *Pipeline) ImportRegionFromStaging(ctx context.Context, stagingSchema, regionID string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin staging import transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := importRegionFromStaging(ctx, tx, stagingSchema, regionID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit staging import transaction: %w", err)
	}
	return nil
}

func importRegionFromStaging(ctx context.Context, q querier, stagingSchema, regionID string) error {
	slog.Info("osm import: importing from staging", "region", regionID, "schema", stagingSchema)

	// [I5] Validate staging schema name
	if !validSchemaRe.MatchString(stagingSchema) {
		return fmt.Errorf("invalid staging schema name: %q", stagingSchema)
	}

	// getStagingColumns returns the intersection of columns in both staging and public schemas.
	// Sequence-backed (nextval) and identity columns on public (e.g. public.osm_pois.id,
	// public.osm_ways.way_id) are always excluded so PostgreSQL generates fresh PK/sequence values
	// instead of copying non-unique osm2pgsql staging IDs (e.g. osm_pois type='any' node/way IDs).
	// excludeCols provides explicit defense-in-depth exclusions (e.g. way_id on osm_ways).
	getStagingColumns := func(table string, excludeCols ...string) ([]string, error) {
		rows, err := q.Query(ctx, `
			SELECT s.column_name
			FROM information_schema.columns s
			JOIN information_schema.columns p
			  ON p.table_schema = 'public' AND p.table_name = s.table_name AND p.column_name = s.column_name
			WHERE s.table_schema = $1 AND s.table_name = $2
			  AND ($3::text[] IS NULL OR s.column_name != ALL($3))
			  AND COALESCE(p.column_default, '') NOT LIKE 'nextval(%'
			  AND p.is_identity = 'NO'
			ORDER BY s.ordinal_position`, stagingSchema, table, excludeCols)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var cols []string
		for rows.Next() {
			var col string
			if err := rows.Scan(&col); err != nil {
				return nil, err
			}
			cols = append(cols, col)
		}
		return cols, rows.Err()
	}

	// === osm_ways: dynamic columns, ON CONFLICT to enforce unique osm_id ===
	// Migration 000195 added a UNIQUE constraint on osm_id. Border ways from
	// multi-region imports are resolved by keeping the latest import (DO UPDATE).
	// DISTINCT ON (osm_id) ... ORDER BY osm_id, ctid DESC collapses any
	// intra-staging Lua duplicates (e.g. highway+ferry on the same osm_id)
	// before ON CONFLICT DO UPDATE so PostgreSQL never raises SQLSTATE 21000.
	wayCols, err := getStagingColumns("osm_ways", "way_id")
	if err != nil {
		return fmt.Errorf("get way columns: %w", err)
	}
	if len(wayCols) > 0 {
		colList := strings.Join(wayCols, ", ")

		// Build ON CONFLICT update set: all columns except osm_id (conflict key).
		var updateParts []string
		for _, col := range wayCols {
			if col != "osm_id" {
				updateParts = append(updateParts, col+" = EXCLUDED."+col)
			}
		}
		updateParts = append(updateParts, "length_m = EXCLUDED.length_m")
		onConflict := strings.Join(updateParts, ", ")

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_ways (%s, length_m)
			SELECT DISTINCT ON (osm_id) %s, ST_Length(geom::geography)
			FROM %s.osm_ways
			ORDER BY osm_id, ctid DESC
			ON CONFLICT (osm_id) DO UPDATE SET %s
		`, colList, colList, stagingSchema, onConflict))
		if err != nil {
			return fmt.Errorf("import osm_ways: %w", err)
		}

		// Junction-Table: Region-Ownership registrieren
		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_way_regions (osm_id, region_id)
			SELECT DISTINCT osm_id, $1 FROM %s.osm_ways
			ON CONFLICT DO NOTHING
		`, stagingSchema), regionID)
		if err != nil {
			return fmt.Errorf("import osm_way_regions: %w", err)
		}
	}

	// === osm_routes: dynamic columns, NO ON CONFLICT ===
	routeCols, err := getStagingColumns("osm_routes")
	if err != nil {
		return fmt.Errorf("get route columns: %w", err)
	}
	if len(routeCols) > 0 {
		routeColList := strings.Join(routeCols, ", ")

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_routes (%s) SELECT %s FROM %s.osm_routes
		`, routeColList, routeColList, stagingSchema))
		if err != nil {
			return fmt.Errorf("import osm_routes: %w", err)
		}

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_route_regions (osm_id, region_id)
			SELECT DISTINCT osm_id, $1 FROM %s.osm_routes
			ON CONFLICT DO NOTHING
		`, stagingSchema), regionID)
		if err != nil {
			return fmt.Errorf("import osm_route_regions: %w", err)
		}
	}

	// [C2] osm_route_way_members: clean stale memberships for this region's routes,
	// then re-insert current memberships from staging.
	// Routes were just cleared and re-inserted above, so staging contains the authoritative set.
	routeMemberCols, err := getStagingColumns("osm_route_way_members")
	if err != nil {
		return fmt.Errorf("get osm_route_way_members columns: %w", err)
	}
	if len(routeMemberCols) > 0 {
		var deleteSQL string
		if len(routeCols) > 0 {
			deleteSQL = fmt.Sprintf(`
				DELETE FROM osm_route_way_members m
				WHERE m.route_osm_id IN (
					SELECT osm_id FROM %s.osm_routes
					UNION
					SELECT route_osm_id FROM %s.osm_route_way_members
				)`, stagingSchema, stagingSchema)
		} else {
			deleteSQL = fmt.Sprintf(`
				DELETE FROM osm_route_way_members m
				WHERE m.route_osm_id IN (
					SELECT DISTINCT route_osm_id FROM %s.osm_route_way_members
				)`, stagingSchema)
		}
		if _, err := q.Exec(ctx, deleteSQL); err != nil {
			return fmt.Errorf("clear osm_route_way_members: %w", err)
		}

		// Plain INSERT with DISTINCT — the C2-DELETE above already removed all
		// memberships for routes in this staging set, so no cross-region dedup needed.
		// DISTINCT guards against staging-internal duplicates (osm2pgsql can produce
		// duplicate relation members for forward+backward traversal of the same way).
		// DO NOT use ON CONFLICT — there is no unique constraint (by design: border
		// regions with different data dates produce legitimate duplicate tuples that
		// are resolved by "newest import wins" via the C2-DELETE-then-INSERT pattern).
		// DO NOT use WHERE NOT EXISTS — causes sequential scans on 50M+ row table (9h hang).
		rmColList := strings.Join(routeMemberCols, ", ")
		if _, err := q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_route_way_members (%s)
			SELECT DISTINCT %s FROM %s.osm_route_way_members
		`, rmColList, rmColList, stagingSchema)); err != nil {
			return fmt.Errorf("import osm_route_way_members: %w", err)
		}
	}

	// === All other tables: dynamic columns + source_region ===
	otherTables := []string{
		"osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
	}
	for _, table := range otherTables {
		cols, err := getStagingColumns(table)
		if err != nil {
			return fmt.Errorf("get %s columns: %w", table, err)
		}
		if len(cols) == 0 {
			continue
		}
		cl := strings.Join(cols, ", ")
		if _, err := q.Exec(ctx, fmt.Sprintf(
			"INSERT INTO public.%s (%s, source_region) SELECT %s, $1 FROM %s.%s",
			table, cl, cl, stagingSchema, table), regionID); err != nil {
			return fmt.Errorf("import %s: %w", table, err)
		}
	}

	slog.Info("osm import: staging import complete", "region", regionID)
	return nil
}

// RunPerRegion imports a single region via staging schema. This is the preferred
// import method — it supports per-region add/remove/update without affecting other regions.
//
// Concurrency: An advisory lock prevents concurrent imports of the SAME region.
// Parallel imports of DIFFERENT regions are allowed but may experience row-level
// lock waits on border ways (shared osm_ids). For sequential behavior, callers
// should serialize region imports (which runOSMImport already does).
//
// Flow:
//  1. Download PBF (with cache)
//  2. osmium tags-filter
//  3. Mark region as 'importing'
//  4. Clear old region data
//  5. Create staging schema + osm2pgsql --create --schema=staging
//  6. Import staging -> public
//  7. Drop staging schema
//  8. ANALYZE affected tables
//  9. Update osm_import_regions with replication info
func (p *Pipeline) RunPerRegion(ctx context.Context, reg Region, config PipelineConfig,
	reporter ProgressReporter) bool {

	regionID := reg.ID

	// Acquire advisory lock to prevent concurrent imports of the same region.
	// Uses FNV-1a hash of regionID for a stable int64 lock key.
	// IMPORTANT: The lock connection must be pinned (Acquire) because advisory locks
	// are session-level — if we used Pool.QueryRow, pgx would return the connection
	// to the pool immediately and the lock would be held on an arbitrary connection.
	lockKey := regionImportLockKey(regionID)

	lockConn, err := p.Pool.Acquire(ctx)
	if err != nil {
		reportPipelineFailure(reporter, "osm.import.lock_connection_unavailable", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lock-Connection nicht verfügbar: "+err.Error())
		return false
	}
	defer lockConn.Release()

	var acquired bool
	if err := lockConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&acquired); err != nil {
		slog.Error("osm import: advisory lock query failed", "region", regionID, "error", err)
		reportPipelineFailure(reporter, "osm.import.advisory_lock_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Advisory Lock fehlgeschlagen: "+err.Error())
		return false
	}
	if !acquired {
		slog.Warn("osm import: region already being imported", "region", regionID)
		reportPipelineFailure(reporter, "osm.import.region_already_running", map[string]any{
			"region_id": regionID,
		}, "Region wird bereits importiert")
		return false
	}
	defer lockConn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", lockKey)

	if err := os.MkdirAll(p.DataDir, 0755); err != nil {
		slog.Error("osm import: failed to create data dir", "error", err)
		reportPipelineFailure(reporter, "osm.import.data_dir_create_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Datenverzeichnis konnte nicht erstellt werden: "+err.Error())
		return false
	}

	// Lua-Script in Temp-Datei schreiben
	luaTmp, err := os.CreateTemp("", "skadia-osm-*.lua")
	if err != nil {
		slog.Error("osm import: failed to write lua tmp", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	defer os.Remove(luaTmp.Name())
	if _, err := luaTmp.Write(LuaScript); err != nil {
		slog.Error("osm import: failed to write lua content", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	luaTmp.Close()

	// === Phase 1: Download PBF ===
	reporter.SetPhase("download")
	reporter.SetProgress(0)

	pbfPath := filepath.Join(p.DataDir, reg.ID+"-latest.osm.pbf")
	const maxPBFAge = 7 * 24 * time.Hour

	skipDownload := false
	if info, statErr := os.Stat(pbfPath); statErr == nil {
		age := time.Since(info.ModTime())
		if age < maxPBFAge {
			slog.Info("osm import: reusing existing PBF",
				"region", reg.ID, "age", age.Round(time.Hour), "size", info.Size())
			skipDownload = true
		}
	}

	if !skipDownload {
		// Disk-Space-Check: mindestens 8x PBF-Größe frei
		var stat syscall.Statfs_t
		if sysErr := syscall.Statfs(p.DataDir, &stat); sysErr == nil {
			freeBytes := stat.Bavail * uint64(stat.Bsize)
			requiredBytes := uint64(reg.SizeMB) * 1024 * 1024 * 8
			if freeBytes < requiredBytes {
				slog.Error("osm import: insufficient disk space",
					"free_mb", freeBytes/1024/1024,
					"required_mb", requiredBytes/1024/1024,
					"region", reg.ID)
				freeMB := freeBytes / 1024 / 1024
				requiredMB := requiredBytes / 1024 / 1024
				reportPipelineFailure(reporter, "osm.import.insufficient_disk_space", map[string]any{
					"free_mb":     freeMB,
					"required_mb": requiredMB,
					"region_id":   reg.ID,
				}, fmt.Sprintf("Zu wenig Speicherplatz: %d MB frei, ~%d MB benötigt", freeMB, requiredMB))
				return false
			}
		}

		slog.Info("osm import: downloading", "region", reg.ID, "url", reg.URL)
		if err := downloadWithProgress(ctx, reg.URL, pbfPath, func(downloaded, total int64) {
			if total > 0 {
				reporter.SetProgress(downloaded)
			}
		}); err != nil {
			slog.Error("osm import: download failed", "region", reg.ID, "error", err)
			reportPipelineFailure(reporter, "osm.import.download_failed", map[string]any{
				"region_id": reg.ID,
				"label":     reg.Label,
				"error":     err.Error(),
			}, fmt.Sprintf("Download fehlgeschlagen (%s): %s", reg.Label, err.Error()))
			return false
		}
	}

	// === Phase 1.5: osmium tags-filter ===
	filteredPBF, osmErr := OsmiumPreprocess(ctx, p.DataDir, []string{pbfPath}, reporter)
	if osmErr != nil {
		slog.Error("osm import: osmium preprocessing failed", "error", osmErr)
		reportPipelineFailure(reporter, "osm.import.osmium_preprocess_failed", map[string]any{
			"region_id": regionID,
			"error":     osmErr.Error(),
		}, "osmium Preprocessing fehlgeschlagen: "+osmErr.Error())
		return false
	}
	importPBF := pbfPath
	if filteredPBF != "" {
		importPBF = filteredPBF
		defer CleanupMergedPBF(p.DataDir)
	}

	// Mark region as 'importing' (crash recovery: next start detects incomplete imports)
	_, _ = p.Pool.Exec(ctx, `
		INSERT INTO osm_import_regions (region_id, label, continent, categories, status)
		VALUES ($1, $2, $3, $4, 'importing')
		ON CONFLICT (region_id) DO UPDATE SET status = 'importing', imported_at = now()`,
		reg.ID, reg.Label, reg.Continent, config.Categories)

	// === Phase 2: Create staging schema + osm2pgsql import ===
	// NOTE: ClearRegionData is deferred to Phase 4 (atomic clear+merge in a single transaction)
	// to prevent data loss if the process crashes between clear and merge.
	// [C3] Unique schema name per region prevents race conditions
	stagingSchema := "staging_" + strings.ReplaceAll(regionID, "-", "_")
	// [I5] Validate schema name
	if !validSchemaRe.MatchString(stagingSchema) {
		reportPipelineFailure(reporter, "osm.import.invalid_staging_schema", map[string]any{
			"region_id":      regionID,
			"staging_schema": stagingSchema,
		}, fmt.Sprintf("Ungültiger Staging-Schema-Name: %q", stagingSchema))
		return false
	}

	reporter.SetPhase("import")
	reporter.SetProgress(0)

	if _, err := p.Pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+stagingSchema); err != nil {
		reportPipelineFailure(reporter, "osm.import.staging_schema_create_failed", map[string]any{
			"region_id":      regionID,
			"staging_schema": stagingSchema,
			"error":          err.Error(),
		}, "Staging-Schema konnte nicht erstellt werden: "+err.Error())
		return false
	}
	defer func() {
		_, _ = p.Pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+stagingSchema+" CASCADE")
	}()

	// Env-Vars für Lua-Script
	envVars := os.Environ()
	for _, cat := range config.Categories {
		if envVarList, ok := categoryEnvVars[cat]; ok {
			for _, envVar := range envVarList {
				envVars = append(envVars, envVar+"=1")
			}
		}
	}

	// PostgreSQL import tuning passed to osm2pgsql via PGOPTIONS (applies to
	// osm2pgsql's own libpq sessions without pinning an unused pgx pool connection).
	if shouldInjectPGOptions(p.DBURL) {
		maintWorkMemMB, maxParallelMaintWorkers := resolveOSMImportPGTuning(ctx, p.Pool)
		pgOptions := buildOSM2PGSQLPGOptions(getEnvVar(envVars, "PGOPTIONS"), maintWorkMemMB, maxParallelMaintWorkers)
		envVars = setEnvVar(envVars, "PGOPTIONS", pgOptions)
		slog.Info("osm import: PGOPTIONS configured for osm2pgsql",
			"region", regionID,
			"maintenance_work_mem_mb", maintWorkMemMB,
			"max_parallel_maintenance_workers", maxParallelMaintWorkers)
	}

	// Dynamic cache
	var pbfBytes int64
	if info, err := os.Stat(importPBF); err == nil {
		pbfBytes = info.Size()
	}
	cacheMB := computeCacheMB(pbfBytes)

	args := []string{
		"--database", p.DBURL,
		"--output=flex",
		"--style", luaTmp.Name(),
		"--schema=" + stagingSchema,
		"--middle-schema=" + stagingSchema,
		"--slim", "--drop",
	}

	flatNodesPath := filepath.Join(p.DataDir, "flat-nodes.bin")
	if cacheMB > 0 {
		args = append(args, "--cache", strconv.Itoa(cacheMB))
	} else {
		os.Remove(flatNodesPath)
		args = append(args, "--flat-nodes", flatNodesPath, "--cache", "0")
	}

	args = append(args, importPBF)

	cmd := exec.CommandContext(ctx, "osm2pgsql", args...)
	cmd.Env = envVars

	stderr, _ := cmd.StderrPipe()
	importStart := time.Now()
	if err := cmd.Start(); err != nil {
		slog.Error("osm import: osm2pgsql start failed", "error", err)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_start_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "osm2pgsql konnte nicht gestartet werden: "+err.Error())
		return false
	}

	var lastLines []string
	var lastLinesMu sync.Mutex

	go func() {
		scanner := bufio.NewScanner(stderr)
		scanner.Buffer(make([]byte, 0, 1024*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			slog.Info("osm2pgsql", "line", line)

			lastLinesMu.Lock()
			lastLines = append(lastLines, line)
			if len(lastLines) > 5 {
				lastLines = lastLines[len(lastLines)-5:]
			}
			lastLinesMu.Unlock()

			if m := osmProgressNodeRe.FindStringSubmatch(line); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					reporter.SetProgress(int64(n) * 1000)
				}
			}
			if m := osmProgressWayRe.FindStringSubmatch(line); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					reporter.SetProgress(int64(n) * 1000)
				}
			}
		}
		if err := scanner.Err(); err != nil {
			slog.Warn("osm2pgsql: scanner error, draining stderr", "error", err)
		}
		io.Copy(io.Discard, stderr)
	}()

	if err := cmd.Wait(); err != nil {
		lastLinesMu.Lock()
		errDetail := strings.Join(lastLines, "\n")
		lastLinesMu.Unlock()
		slog.Error("osm import: osm2pgsql failed", "error", err, "last_output", errDetail)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_failed", map[string]any{
			"region_id":      regionID,
			"error":          err.Error(),
			"last_output":    errDetail,
			"staging_schema": stagingSchema,
		}, fmt.Sprintf("osm2pgsql fehlgeschlagen: %s\n%s", err.Error(), errDetail))
		return false
	}
	slog.Info("osm import: osm2pgsql completed", "region", regionID,
		"duration", time.Since(importStart).Round(time.Second))

	// flat-nodes aufräumen
	os.Remove(flatNodesPath)

	// [I1] Schema-Restore auf Staging ENTFÄLLT:
	// Enrichment-Spalten existieren bereits in public.osm_ways (Migration).
	// ImportRegionFromStaging kopiert nur Lua-definierte Spalten.

	// === Phase 3: Atomic Clear + Merge — with auto-repair on corruption ===
	reporter.SetPhase("merge")
	reporter.SetProgress(0)

	// attemptMerge runs clearRegionData + importRegionFromStaging in one TX.
	attemptMerge := func() error {
		tx, err := p.Pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin transaction: %w", err)
		}
		defer tx.Rollback(context.Background())

		if err := clearRegionData(ctx, tx, regionID); err != nil {
			return err
		}
		if err := importRegionFromStaging(ctx, tx, stagingSchema, regionID); err != nil {
			return err
		}

		// Update osm_import_regions INSIDE the transaction
		durationS := int(time.Since(importStart).Seconds())
		pbfInfo, _ := os.Stat(pbfPath)
		var pbfSize int64
		if pbfInfo != nil {
			pbfSize = pbfInfo.Size()
		}
		replURL, replSeq, _ := extractReplicationInfo(pbfPath)
		dataDate, _ := ExtractReplicationTimestamp(pbfPath)

		var replURLArg *string
		if replURL != "" {
			replURLArg = &replURL
		}
		var replSeqArg *int
		if replSeq != 0 {
			replSeqArg = &replSeq
		}

		if _, err := tx.Exec(ctx, `
			UPDATE osm_import_regions SET
				status = 'imported', imported_at = now(),
				pbf_size_bytes = $2, pbf_path = $3,
				categories = $4, import_duration_s = $5,
				replication_url = COALESCE($6, replication_url),
				last_sequence_number = COALESCE($7, last_sequence_number),
				data_date = COALESCE($8, now())
			WHERE region_id = $1`,
			regionID, pbfSize, pbfPath, config.Categories, durationS,
			replURLArg, replSeqArg, dataDate); err != nil {
			return fmt.Errorf("status update: %w", err)
		}

		return tx.Commit(ctx)
	}

	const maxMergeAttempts = 2
	var mergeErr error
	for attempt := range maxMergeAttempts {
		mergeErr = attemptMerge()
		if mergeErr == nil {
			break
		}

		if !isCorruptionError(mergeErr) {
			break
		}

		if attempt == maxMergeAttempts-1 {
			break
		}

		table := extractCorruptedTable(mergeErr)
		if table == "" {
			slog.Error("osm import: corruption detected but cannot identify table",
				"region", regionID, "error", mergeErr)
			break
		}

		// Staging table corruption can't be repaired
		if strings.HasPrefix(table, "staging_") {
			slog.Error("osm import: staging table corrupted, cannot auto-repair",
				"table", table, "region", regionID)
			break
		}

		slog.Warn("osm import: corruption detected, attempting auto-repair",
			"table", table, "region", regionID, "attempt", attempt+1)
		before, after, repairErr := repairCorruptedTable(ctx, p.Pool, table)
		if repairErr != nil {
			slog.Error("osm import: auto-repair failed",
				"table", table, "error", repairErr)
			break
		}
		slog.Warn("osm import: table repaired, retrying merge",
			"table", table, "rows_before", before, "rows_after", after,
			"rows_lost", before-after, "region", regionID)
	}

	if mergeErr != nil {
		msg := "Merge fehlgeschlagen: " + mergeErr.Error()
		if isCorruptionError(mergeErr) {
			table := extractCorruptedTable(mergeErr)
			if table == "" {
				table = "(unbekannt)"
			}
			msg = fmt.Sprintf(
				"Datenbank-Korruption in Tabelle %s (Region: %s). "+
					"Auto-Repair fehlgeschlagen oder Retry gescheitert. "+
					"Manuelle Reparatur nötig. Detail: %s",
				table, regionID, mergeErr.Error())
		}
		slog.Error("osm import: merge failed", "region", regionID, "error", mergeErr)
		reportPipelineFailure(reporter, "osm.import.merge_failed", map[string]any{
			"region_id": regionID,
			"error":     mergeErr.Error(),
		}, msg)
		return false
	}

	durationS := int(time.Since(importStart).Seconds())

	// === Phase 5: ANALYZE affected tables ===
	// [I4] Without ANALYZE the query planner uses stale statistics -> bad query plans
	reporter.SetPhase("analyze")
	reporter.SetProgress(0)
	analyzeTables := []string{
		"osm_ways", "osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
		"osm_routes", "osm_way_regions", "osm_route_regions", "osm_route_way_members",
	}
	for i, table := range analyzeTables {
		if _, err := p.Pool.Exec(ctx, "ANALYZE "+table); err != nil {
			slog.Warn("osm import: analyze failed", "table", table, "error", err)
		}
		reporter.SetProgress(int64(i + 1))
	}

	// === Phase 5.5: Validate polygon geometries (einmalig, statt bei jedem Enrichment-Join) ===
	slog.Info("osm import: validating polygon geometries")
	for _, table := range []string{"osm_forests", "osm_boundaries", "osm_landuse", "osm_waters", "osm_wetlands", "osm_glaciers", "osm_piste_areas"} {
		_, err := p.Pool.Exec(ctx, fmt.Sprintf(
			"UPDATE %s SET geom = ST_MakeValid(geom) WHERE NOT ST_IsValid(geom) AND source_region = $1", table), regionID)
		if err != nil {
			slog.Warn("osm import: ST_MakeValid failed (non-fatal)", "table", table, "error", err)
		}
	}

	// The merge and the geometry validation rewrote osm_boundaries rows of
	// this region; index them (only rows without a current index row).
	p.refreshCountryBoundaryIndex(ctx, regionID)

	// NOTE: reporter.Complete() is NOT called here — the caller manages job completion
	// because multiple regions share one reporter in sequential mode.
	slog.Info("osm import: per-region import completed", "region", regionID,
		"duration_s", durationS)
	return true
}

// isCorruptionError returns true if the error indicates PostgreSQL data corruption
// (SQLSTATE class XX — Internal Error, e.g. XX001 "data_corrupted").
func isCorruptionError(err error) bool {
	if err == nil {
		return false
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return strings.HasPrefix(pgErr.Code, "XX")
	}
	return false
}

// extractCorruptedTable tries to identify the corrupted table from the error.
// First checks PgError.TableName, then falls back to error message parsing.
func extractCorruptedTable(err error) string {
	if err == nil {
		return ""
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.TableName != "" {
		return pgErr.TableName
	}
	// clearRegionData wraps errors as "clear <table>: <err>"
	// importRegionFromStaging wraps as "import <table>: <err>"
	msg := err.Error()
	for _, prefix := range []string{"clear ", "import "} {
		if strings.HasPrefix(msg, prefix) {
			rest := msg[len(prefix):]
			if idx := strings.Index(rest, ":"); idx > 0 {
				return rest[:idx]
			}
		}
	}
	return ""
}

// repairCorruptedTable attempts to salvage data from a corrupted table using
// zero_damaged_pages (skips corrupted pages). Returns row counts before/after
// for logging the extent of data loss. Requires superuser privileges.
//
// Strategy: CTAS with zero_damaged_pages → TRUNCATE original (in TX) → reinsert → ANALYZE.
// TRUNCATE preserves indexes/constraints. If TRUNCATE fails (table structure corrupted),
// falls back to DROP + RENAME (loses indexes, but preserves data).
func repairCorruptedTable(ctx context.Context, pool *pgxpool.Pool, table string) (before, after int, err error) {
	if !validSchemaRe.MatchString(table) {
		return 0, 0, fmt.Errorf("invalid table name: %q", table)
	}
	repairTable := table + "_repair"

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Release()

	// Best-effort row count before repair (might fail on corruption)
	_ = conn.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&before)

	// Enable zero_damaged_pages to skip corrupted pages during read
	if _, err := conn.Exec(ctx, "SET zero_damaged_pages = on"); err != nil {
		return 0, 0, fmt.Errorf("SET zero_damaged_pages failed (superuser required?): %w", err)
	}
	defer conn.Exec(context.Background(), "SET zero_damaged_pages = off")

	// Extract clean data into repair table
	conn.Exec(ctx, "DROP TABLE IF EXISTS "+repairTable)
	if _, err := conn.Exec(ctx, "CREATE TABLE "+repairTable+" AS SELECT * FROM "+table); err != nil {
		return 0, 0, fmt.Errorf("CTAS repair failed: %w", err)
	}

	// Row count after repair
	_ = conn.QueryRow(ctx, "SELECT count(*) FROM "+repairTable).Scan(&after)

	// Manual BEGIN/COMMIT instead of conn.Begin() because we need the same
	// pinned connection that has zero_damaged_pages=on set at session level.
	// pgx.Tx from conn.Begin() would use the same connection, but the manual
	// approach keeps the zero_damaged_pages SET and the TX on the same conn
	// without relying on pgx internals.

	// TRUNCATE + INSERT must be atomic so concurrent readers never see an empty table.
	if _, truncErr := conn.Exec(ctx, "BEGIN"); truncErr == nil {
		if _, truncErr := conn.Exec(ctx, "TRUNCATE "+table); truncErr != nil {
			conn.Exec(ctx, "ROLLBACK")
			// TRUNCATE failed — fall back to DROP + RENAME
			slog.Warn("repair: TRUNCATE failed, falling back to DROP+RENAME",
				"table", table, "error", truncErr)
			// The renamed copy carries none of the dropped table's grants
			// (for example skadia_readonly, or skadia_tiles on osm_pois);
			// read them first so they can be applied again.
			grants, grantErr := tableGrantStmts(ctx, conn, table)
			if grantErr != nil {
				slog.Warn("repair: reading table grants failed; restoring the default OSM grants",
					"table", table, "error", grantErr)
				grants = osmTableGrantStmts(table)
			}
			if _, err := conn.Exec(ctx, "DROP TABLE "+table); err != nil {
				return before, after, fmt.Errorf("DROP corrupted table failed: %w", err)
			}
			if _, err := conn.Exec(ctx, "ALTER TABLE "+repairTable+" RENAME TO "+table); err != nil {
				return before, after, fmt.Errorf("RENAME repair table failed: %w", err)
			}
			applyGrantStmts(ctx, conn, table, grants)
			slog.Warn("repair: indexes lost for table, consider REINDEX", "table", table)
		} else {
			if _, err := conn.Exec(ctx, "INSERT INTO "+table+" SELECT * FROM "+repairTable); err != nil {
				conn.Exec(ctx, "ROLLBACK")
				return before, after, fmt.Errorf("reinsert after repair failed: %w", err)
			}
			if _, err := conn.Exec(ctx, "COMMIT"); err != nil {
				return before, after, fmt.Errorf("repair commit failed: %w", err)
			}
			conn.Exec(ctx, "DROP TABLE "+repairTable)
		}
	}

	conn.Exec(ctx, "ANALYZE "+table)

	slog.Info("repair: table repaired",
		"table", table, "rows_before", before, "rows_after", after,
		"rows_lost", before-after)
	return before, after, nil
}

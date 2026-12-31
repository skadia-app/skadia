package database

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// streamConsumerClass says which values a consumer of activity_streams sees.
type streamConsumerClass string

const (
	// consumerRaw reads the stored rows: it feeds the plausibility check, writes
	// a new file value, or must not depend on decisions.
	consumerRaw streamConsumerClass = "raw"
	// consumerEffective reads per-point values replaced by the effective sources.
	consumerEffective streamConsumerClass = "effective"
	// consumerSelected dispatches on an explicit caller value mode: effective
	// by default, stored only when requested.
	consumerSelected streamConsumerClass = "selected"
	// consumerNA reads columns that carry no distance, speed or grade, or is
	// the loader definition itself.
	consumerNA streamConsumerClass = "n/a"
)

type streamConsumer struct {
	class  streamConsumerClass
	reason string
}

// streamLoaderNames are the loaders without derived values whose calls are
// inventoried.
var streamLoaderNames = map[string]bool{
	"GetStreams":                       true,
	"GetStreamPoints":                  true,
	"GetStreamPointsTx":                true,
	"GetStreamPointsLightweight":       true,
	"GetActivityStreams":               true,
	"GetActivityGPSStream":             true,
	"getEnrichmentStream":              true,
	"GetEnrichmentStream":              true,
	"loadValueCheckStream":             true,
	"getWindowStreamPointsLightweight": true,
}

// selectedStreamLoaderNames are account-bound loaders with an explicit mode.
var selectedStreamLoaderNames = map[string]bool{
	"GetOwnedActivityStreams": true,
}

// effectiveStreamLoaderNames are the effective loaders whose calls are
// inventoried. TestEveryActivityStreamsConsumerIsClassified requires every
// declared GetEffective…Stream… function to be listed.
var effectiveStreamLoaderNames = map[string]bool{
	"GetEffectiveStreams":                   true,
	"GetEffectiveStreamPoints":              true,
	"GetEffectiveStreamPointsFor":           true,
	"GetEffectiveStreamPointsLightweight":   true,
	"GetEffectiveStreamPointsLightweightOn": true,
	"GetEffectiveStreamPointsPMC":           true,
	"GetEffectiveGPSStream":                 true,
	"GetEffectiveCourseStream":              true,
}

// activityStreamsReadRe matches a SQL read of activity_streams or its
// measurement views: FROM, JOIN
// or USING it (schema-qualified or quoted too), a comma join, or a COPY of
// it (or of a query over it) TO a client.
var activityStreamsReadRe = regexp.MustCompile(`(?i)(\b(from|join|using)\s+|,\s*)(public\.)?"?(?:activity_streams|skadia_activity_measurement_(?:stream|fields))\b|\bcopy\s+\(?\s*(select\b[^;]*\bfrom\s+)?(public\.)?activity_streams\b[^;]*\bto\b`)

// streamConsumers is the inventory of every stream loader call and every SQL
// read of activity_streams outside internal/migrate. Keys are
// "<path relative to services/api>:<function>:<loader>", the loader being
// the called loader or streamConsumerSQL for a SQL text (collectStreamConsumers).
var streamConsumers = map[string]streamConsumer{
	"cmd/lift_detect_db_scan/main.go:loadStreamPoints:sql":                                            {consumerRaw, "lift detection dev tool; lift detection must not depend on decisions"},
	"internal/agent/tools/weather_match.go:lastTrackTime:sql":                                         {consumerNA, "time only"},
	"internal/agent/tools/weather_match.go:nearestTrackPoint:sql":                                     {consumerNA, "time, lat, lng, altitude only"},
	"internal/backfill/activity_enrichments.go:enrichOneCandidate:GetEnrichmentStream":                {consumerNA, "surface and track analysis read geometry only"},
	"internal/bestefforts/service.go:recalcAllLoadedActivities:GetEffectiveStreamPointsLightweight":   {consumerEffective, "best efforts are derived results; batch-loaded sources"},
	"internal/database/recording_coverage.go:storedStreamCoverage:sql":                                {consumerRaw, "compare stored measurement shares before replacing a recording"},
	"internal/database/recording_coverage.go:loadDeveloperCounts:sql":                                 {consumerRaw, "compare each recorded developer field"},
	"internal/database/activity_streams.go:deleteStreams:sql":                                         {consumerRaw, "writer, covered by the streams_rev guard"},
	"internal/database/activity_streams.go:getStreamPoints:sql":                                       {consumerRaw, "raw point loader behind GetStreamPoints and GetStreamPointsTx"},
	"internal/database/activity_streams.go:getStreamPointsLightweight:sql":                            {consumerRaw, "raw lightweight loader: every stored row"},
	"internal/database/activity_streams.go:getStreams:sql":                                            {consumerRaw, "raw API-response loader: every stored row"},
	"internal/database/activity_zone_distribution.go:getActivityZoneHeartRates:sql":                   {consumerNA, "heart rate only from the scoped stored stream"},
	"internal/database/activities_extended.go:GetActivityStreams:GetStreamPoints":                     {consumerRaw, "raw stream point alias for internal callers"},
	"internal/database/activities_extended.go:ForEachPowerStream:getWindowStreamPointsLightweight":    {consumerNA, "power curve: time and power of the activity window"},
	"internal/database/activities_extended.go:powerStreamSources:sql":                                 {consumerNA, "power only"},
	"internal/database/analytics_health.go:GetActivityGlucose:sql":                                    {consumerNA, "glucose only"},
	"internal/database/autotitle.go:GetAutoTitleActivityInput:sql":                                    {consumerNA, "altitude, lat, lng only"},
	"internal/database/dem.go:ApplyDEMElevation:GetStreamPointsTx":                                    {consumerRaw, "DEM correction rewrites the stored rows"},
	"internal/database/dem.go:DEMCoverage:sql":                                                        {consumerRaw, "coverage of the DEM rewrite's point set"},
	"internal/database/developer_field_reimport.go:ListDeveloperFieldReimportCandidates:sql":          {consumerNA, "developer fields only"},
	"internal/database/developer_fields.go:GetOwnedActivityDeveloperFields:sql":                       {consumerNA, "developer fields only"},
	"internal/database/dive_db.go:getDivePo2Stats:sql":                                                {consumerNA, "dive pO2 and depth only"},
	"internal/database/dive_db.go:GetOwnedActivityDiveInfo:sql":                                       {consumerNA, "account-bound dive pO2 and depth only"},
	"internal/database/edited_recording.go:storedRecordingTimes:sql":                                  {consumerNA, "row times only: when the recording began and ended"},
	"internal/database/edited_recording.go:trimmedRecordingsBeginningIn:sql":                          {consumerNA, "row times only: which recordings have points in a time window"},
	"internal/database/effective_details.go:effectiveDetailWindowSQL:sql":                             {consumerEffective, "device laps, splits and segment laps adjusted to the effective values on read"},
	"internal/database/effective_laps_probe.go:loadProbeWindowTimes:sql":                              {consumerNA, "calibration probe: row times only, to count the rows device laps leave out"},
	"internal/database/latest_tour.go:tourLine:GetEffectiveCourseStream":                              {consumerEffective, "distance and elevation of the latest tour as the activity page shows them"},
	"internal/database/effective_session.go:EffectiveSessionGradeStats:GetEffectiveStreamPointsPMC":   {consumerEffective, "session grade statistics from the effective per-point grade"},
	"internal/database/effective_streams.go:GetEffectiveStreamPoints:GetEffectiveStreamPointsFor":     {consumerEffective, "effective loader"},
	"internal/database/effective_streams.go:effectiveAllSQL:sql":                                      {consumerEffective, "unwindowed fallback of the effective loads when the activity window holds none of the rows (stored values, stale)"},
	"internal/database/effective_streams.go:effectiveWindowSQL:sql":                                   {consumerEffective, "window suffix of every effective stream load"},
	"internal/database/effective_streams.go:pmcFileSQL:sql":                                           {consumerEffective, "unwindowed fallback of the file-only training-load load (stored values, stale)"},
	"internal/database/effective_streams.go:pmcFileWindowSQL:sql":                                     {consumerEffective, "file-only training-load load: window rows"},
	"internal/database/effective_streams_probe.go:ProbeEffectiveStream:sql":                           {consumerEffective, "calibration probe: counts stored rows outside the window and runs the derived load for given sources"},
	"internal/database/enrichment_results_db.go:getStreamPointNearTime:sql":                           {consumerNA, "time, lat, lng only"},
	"internal/database/gdpr_purge_table_cleanup.go:deleteUserDataPhase1:sql":                          {consumerRaw, "writer, covered by the streams_rev guard (user deletion)"},
	"internal/database/photo_place.go:photoTrackPoint:sql":                                            {consumerNA, "time, lat, lng only"},
	"internal/database/segments.go:getActivityGPSStream:sql":                                          {consumerRaw, "raw geometry loader (lat, lng, speed); consumers that need effective speed use GetEffectiveGPSStream"},
	"internal/database/stream_dedup.go:CountActivityStreamDuplicates:sql":                             {consumerNA, "counts rows"},
	"internal/database/stream_rewrite.go:ReplaceStreamsTx:sql":                                        {consumerRaw, "stream rewrite primitive; stored rows"},
	"internal/database/stream_rewrite.go:RewriteStreams:GetStreamPointsTx":                            {consumerRaw, "stream rewrite primitive; stored rows"},
	"internal/database/stream_rewrite.go:HasStreamPointsTx:sql":                                       {consumerNA, "counts rows"},
	"internal/database/tracks_geofence.go:geofenceStreamSQL:sql":                                      {consumerRaw, "geofence presence and dwell use original GPS observations, speed and sensor distance"},
	"internal/database/track_window.go:rebuildTx:sql":                                                 {consumerNA, "track geometry of the shown part"},
	"internal/database/track_window.go:recordingPositionsTx:sql":                                      {consumerNA, "time, lat, lng only; aligns a track with the recording"},
	"internal/database/track_window.go:storeFromStreamsTx:sql":                                        {consumerNA, "track geometry of the shown part"},
	"internal/database/value_check_input.go:LoadValueCheckInputTx:loadValueCheckStream":               {consumerRaw, "input of the plausibility check; must not depend on decisions"},
	"internal/database/value_check_input.go:loadValueCheckSiblings:loadValueCheckStream":              {consumerRaw, "input of the plausibility check; must not depend on decisions"},
	"internal/database/value_check_input.go:loadValueCheckStream:sql":                                 {consumerRaw, "input of the plausibility check; must not depend on decisions"},
	"internal/enrichment/lift_enrich.go:readStage3WindowRow:sql":                                      {consumerRaw, "lift detection; must not depend on decisions"},
	"internal/enrichment/re_enrich.go:reEnrichActivity:getEnrichmentStream":                           {consumerEffective, "ascents, stops and intervals use the effective stream; surfaces read geometry only"},
	"internal/enrichment/stage1_geo.go:RunImportGeo:getEnrichmentStream":                              {consumerNA, "surface analysis reads geometry only"},
	"internal/enrichment/stage1_geo.go:runStage1TrackEnrichment:getEnrichmentStream":                  {consumerNA, "surface analysis reads geometry only"},
	"internal/enrichment/stream_enrich.go:GetEnrichmentStream:getEnrichmentStream":                    {consumerRaw, "exported raw loader for geometry-only callers; rows of the shown part"},
	"internal/enrichment/stream_enrich.go:RunStreamEnrichment:getEnrichmentStream":                    {consumerEffective, "stops, ascents and intervals use the effective stream; the lift module stays on the raw stream"},
	"internal/enrichment/stream_enrich.go:effectiveEnrichmentStream:GetEffectiveStreamPointsFor":      {consumerEffective, "effective stream for stops, ascents and intervals; the window rows of the stored stream when the effective values are the stored ones"},
	"internal/enrichment/stream_enrich.go:getEnrichmentStream:sql":                                    {consumerRaw, "raw enrichment loader: stored values of the shown part"},
	"internal/enrichment/weather_streams.go:midpointGPSForWeather:sql":                                {consumerNA, "lat, lng only"},
	"internal/enrichment/weather_streams.go:summitPointForWeather:sql":                                {consumerNA, "lat, lng, altitude only"},
	"internal/fusion/stitcher.go:loadGPSStream:sql":                                                   {consumerRaw, "builds the fused stream from the source recordings"},
	"internal/activitysync/reconciler.go:ReconcileBestEffortsAndRunningForm:GetEffectiveStreamPoints": {consumerEffective, "best efforts are derived results; running form reads no governed column"},
	"internal/handler/activity_export.go:ExportActivity:GetEffectiveStreamPoints":                     {consumerEffective, "generated exports serialise effective values"},
	"internal/handler/activities.go:encodeMultiSessionFIT:GetEffectiveStreamPoints":                   {consumerEffective, "generated exports serialise effective values"},
	"internal/database/reprocess_times.go:ReprocessStoredTimes:sql":                                   {consumerNA, "recovers a missing recording end from stored timestamps"},
	"internal/activityedit/trim.go:storeUntrimmedTx:GetStreamPointsTx":                                {consumerRaw, "power and heart rate of the restored window"},
	"internal/activityedit/trim.go:restoreWindowTx:GetStreamPointsTx":                                 {consumerRaw, "rebuild the wider range of an activity after discarding its trims"},
	"internal/activityedit/trim.go:RecordTrimTx:GetStreamPointsTx":                                    {consumerRaw, "computes new file values (origin edited)"},
	"internal/handler/activity_edit_ops.go:mergeStreamFieldsTx:sql":                                   {consumerRaw, "writer, covered by the streams_rev guard"},
	"internal/activityedit/split.go:prepareSplitTx:GetStreamPointsTx":                                 {consumerRaw, "computes new file values (origin edited)"},
	"internal/handler/admin_stream_dedup.go:applyStreamDedupActivity:GetStreamPointsTx":               {consumerRaw, "storage maintenance of the stored rows"},
	"internal/handler/admin_stream_dedup.go:dryRunStreamDedupActivity:GetStreamPoints":                {consumerRaw, "storage maintenance of the stored rows"},
	"internal/handler/backfill_dev_columns.go:backfillSuuntoColumnsForUser:sql":                       {consumerNA, "developer fields only"},
	"internal/handler/backfill_developer_apps.go:BackfillDeveloperApps:sql":                           {consumerNA, "developer fields only"},
	"internal/handler/editor.go:DetectGPSOutliersHandler:GetStreams":                                  {consumerRaw, "editor works on the stored rows"},
	"internal/handler/editor.go:DetectHRSpikesHandler:GetStreams":                                     {consumerRaw, "editor works on the stored rows"},
	"internal/handler/editor.go:applyEditDraft:GetStreamPoints":                                       {consumerRaw, "snaps the draft's trim times to the stored points; only the timestamps are read"},
	"internal/handler/editor.go:applySidecarEdits:GetStreamPointsTx":                                  {consumerRaw, "editor works on the stored rows"},
	"internal/handler/editor.go:recalcActivityMetricsFromStreams:GetStreamPoints":                     {consumerRaw, "editor recalculation computes new file values"},
	"internal/handler/export_zip.go:exportActivityBytes:GetEffectiveStreamPoints":                     {consumerEffective, "generated exports serialise effective values"},
	"internal/handler/fusion_streams.go:updateFusionWindowTx:sql":                                     {consumerRaw, "builds the fused stream and its file values"},
	"internal/handler/fusion_merge_totals.go:computeFusionTotals:sql":                                 {consumerRaw, "builds the fused stream and its file values"},
	"internal/handler/fusion_merge_totals.go:computeElevationFromStreams:sql":                         {consumerRaw, "fusion elevation from the stored rows"},
	"internal/handler/fusion_streams.go:copyTargetStreamsInto:sql":                                    {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_streams.go:fusionMergeGPSFromSource:sql":                                 {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_streams.go:fusionMergeStreamColumn:sql":                                  {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_streams.go:fusionMergeStreamPower:sql":                                   {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_streams.go:insertUnifiedTimelineInto:sql":                                {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_merge_finalize.go:setFusionTimezoneTx:sql":                               {consumerNA, "first position only"},
	"internal/handler/stream_recompute.go:recomputePointTotals:GetEffectiveStreamPoints":              {consumerEffective, "aerobic decoupling and power totals after a change or a merge"},
	"internal/handler/stream_recompute.go:recomputePointTotals:GetStreamPoints":                       {consumerRaw, "whole recording for the laps and to tell coasting from a missing power meter"},
	"internal/handler/fusion_merge_files.go:fitLevelMerge:GetStreamPoints":                            {consumerRaw, "serialize stored fusion measurements for replay"},
	"internal/handler/fusion_merge_totals.go:recomputeFusionAggregates:sql":                           {consumerRaw, "fusion aggregates are file values of the fused recording"},
	"internal/handler/fusion_merge_totals.go:mergedStreamPower:sql":                                   {consumerNA, "power only"},
	"internal/handler/lap_detection.go:DetectAndStoreLaps:GetEffectiveGPSStream":                      {consumerEffective, "laps are detected on the effective GPS speed"},
	"internal/handler/recompute_enrichment.go:enrichGeo:GetEnrichmentStream":                          {consumerNA, "surface analysis reads geometry only"},
	"internal/handler/recompute_enrichment.go:smoothSpeed:GetStreamPoints":                            {consumerRaw, "speed smoothing rewrites the stored speed"},
	"internal/handler/route_from_activity.go:RouteDraftFromActivity:GetEffectiveGPSStream":            {consumerEffective, "route geometry from the shown part of the recording"},
	"internal/handler/route_from_activity.go:RouteFromActivity:GetEffectiveGPSStream":                 {consumerEffective, "route geometry from the shown part of the recording"},
	"internal/handler/route_from_activity.go:RouteFromActivityWaypoints:GetEffectiveGPSStream":        {consumerEffective, "route geometry from the shown part of the recording"},
	"internal/handler/segment_matching.go:matchSegments:GetEffectiveGPSStream":                        {consumerEffective, "segment efforts use the effective GPS speed"},
	"internal/handler/segments_lap_preview.go:previewLapCourse:GetEffectiveGPSStream":                 {consumerEffective, "lap preview reads the same stream as segment matching"},
	"internal/handler/streams.go:GetStreams:GetOwnedActivityStreams":                                  {consumerSelected, "API streams default to effective; values=stored returns ordered raw source rows"},
	"internal/database/activity_measurement_reads.go:measurementLoad:sql":                             {consumerSelected, "authorized stream view for stored rows and effective windowed loads"},
	"internal/handler/value_transitions.go:restoreRecordedAltitude:GetStreamPointsTx":                 {consumerRaw, "switch-back reads the stored rows to restore their recorded altitude"},
	"internal/importer/duplicate_detector.go:checkTier1:GetActivityGPSStream":                         {consumerRaw, "compares recordings"},
	"internal/importer/duplicate_detector.go:MatchesActivityRecording:GetActivityGPSStream":           {consumerRaw, "proves an original recording independently of its edited display window"},
	"internal/importer/duplicate_detector.go:loadFusionRoute:GetActivityGPSStream":                    {consumerRaw, "compares recordings"},
	"internal/importer/postprocess_phases.go:deriveImportedSummary:GetEffectiveStreamPoints":          {consumerEffective, "best efforts on import"},
	"internal/pmc/service.go:loadTSSStreams:GetEffectiveStreamPointsPMC":                              {consumerEffective, "training load uses effective speed and grade"},

	"internal/database/effective_streams.go:GetEffectiveStreamPointsLightweight:GetEffectiveStreamPointsLightweightOn": {consumerEffective, "the same loader on the executor of the best efforts"},
	"internal/database/effective_streams.go:GetEffectiveStreamPointsLightweightOn:getWindowStreamPointsLightweight":    {consumerEffective, "effective loader for an activity whose values are the stored ones"},
	"internal/database/lift_moving_time.go:loadRidePoints:sql":                                                         {consumerRaw, "moving time of a part, measured like the stored one"},
	"internal/database/own_climbs.go:loadOwnClimbs:GetEffectiveStreamPointsLightweightOn":                              {consumerEffective, "climbs are detected in the effective stream; their stretches outside lifts too"},

	// Readers outside the API (collectPythonStreamConsumers), keyed by the
	// path relative to services.
	"ml/analytics/feature_store.py:compute_activity_features:sql": {consumerRaw, "statistical features of the recorded signal for the daily feature store; they describe the recording, not the corrected totals or window. Power is filled like in activityutil.FillPower"},
}

// testOnlyPackageDirs are packages (relative to services/api) whose files
// are not named _test.go but are imported only by tests: test database
// setup and fixtures. Their SQL creates and inspects test rows; it is
// neither a production reader nor a production writer of activity_streams,
// so the stream guards skip these directories.
// TestTestOnlyPackagesHaveNoProductionImporters keeps the skip sound.
var testOnlyPackageDirs = map[string]bool{
	"internal/database/testdb": true,
}

// isTestOnlyDir reports whether dir (below root) is a test-only package.
func isTestOnlyDir(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && testOnlyPackageDirs[filepath.ToSlash(rel)]
}

// TestTestOnlyPackagesHaveNoProductionImporters fails when a non-test file
// imports a package the stream guards skip as test-only.
func TestTestOnlyPackagesHaveNoProductionImporters(t *testing.T) {
	const module = "github.com/skadia-app/skadia/services/api/"
	root := "../.."
	var problems []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch {
			case d.Name() == "testdata" || d.Name() == "node_modules":
				return filepath.SkipDir
			case isTestOnlyDir(root, path):
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			ip, _ := strconv.Unquote(imp.Path.Value)
			if rel, ok := strings.CutPrefix(ip, module); ok && testOnlyPackageDirs[rel] {
				problems = append(problems, filepath.ToSlash(path)+" imports "+ip)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	for dir := range testOnlyPackageDirs {
		if _, err := os.Stat(filepath.Join(root, dir)); err != nil {
			problems = append(problems, dir+": test-only package not found")
		}
	}
	slices.Sort(problems)
	if len(problems) > 0 {
		t.Errorf("test-only packages used by production code (the stream guards would miss their SQL):\n  %s", strings.Join(problems, "\n  "))
	}
}

// streamConsumerSQL is the loader part of the key of a SQL read of
// activity_streams.
const streamConsumerSQL = "sql"

// isStreamLoaderName reports whether a call of name loads stream points.
func isStreamLoaderName(name string) bool {
	return streamLoaderNames[name] || effectiveStreamLoaderNames[name] || selectedStreamLoaderNames[name]
}

// collectStreamConsumers returns key -> every position for every loader
// call and SQL read of activity_streams under root. Keys are
// "<path>:<function>:<loader>": the loader is the called loader's name, or
// streamConsumerSQL for a SQL text (in a function, or a package-level const
// or var keyed by its name). Every hit is recorded, so a second load in a
// function shows up when its loader is new for the function. loaderDefs
// returns the functions declared under root that look like effective
// stream loaders (isEffectiveStreamLoaderDecl).
func collectStreamConsumers(t *testing.T, root string) (sites map[string][]string, loaderDefs map[string]string) {
	t.Helper()
	sites = map[string][]string{}
	loaderDefs = map[string]string{}
	add := func(key, pos string) {
		if !slices.Contains(sites[key], pos) {
			sites[key] = append(sites[key], pos)
		}
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "node_modules", "migrate":
				return filepath.SkipDir
			}
			if isTestOnlyDir(root, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		at := func(p token.Pos) string { return rel + ":" + strconv.Itoa(fset.Position(p).Line) }
		// Package-level SQL texts are keyed by their const or var name.
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if i >= len(vs.Names) {
						break
					}
					key := rel + ":" + vs.Names[i].Name + ":" + streamConsumerSQL
					ast.Inspect(v, func(n ast.Node) bool {
						if x, ok := n.(*ast.BasicLit); ok && x.Kind == token.STRING {
							if s, err := strconv.Unquote(x.Value); err == nil && activityStreamsReadRe.MatchString(s) {
								add(key, at(x.Pos()))
							}
						}
						return true
					})
				}
			}
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if isEffectiveStreamLoaderDecl(fd) {
				loaderDefs[fd.Name.Name] = at(fd.Pos())
			}
			fn := rel + ":" + fd.Name.Name + ":"
			ast.Inspect(fd, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					name := ""
					switch f := x.Fun.(type) {
					case *ast.Ident:
						name = f.Name
					case *ast.SelectorExpr:
						name = f.Sel.Name
					}
					if isStreamLoaderName(name) {
						add(fn+name, at(x.Pos()))
					}
				case *ast.BasicLit:
					if x.Kind != token.STRING {
						return true
					}
					s, err := strconv.Unquote(x.Value)
					if err == nil && activityStreamsReadRe.MatchString(s) {
						add(fn+streamConsumerSQL, at(x.Pos()))
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return sites, loaderDefs
}

// isEffectiveStreamLoaderDecl reports whether fd looks like an effective
// stream loader: a method or function named GetEffective…Stream… (the
// effective layer's loaders of stream points).
func isEffectiveStreamLoaderDecl(fd *ast.FuncDecl) bool {
	n := fd.Name.Name
	return strings.HasPrefix(n, "GetEffective") && strings.Contains(n, "Stream")
}

// TestEveryActivityStreamsConsumerIsClassified requires every loader call
// of stream points (and every SQL read of activity_streams) to be
// classified per function and loader as raw, effective or n/a with a
// reason. A new consumer, or a function that starts to use another loader,
// fails until it is classified; a renamed or removed one fails as stale.
// Every declared effective stream loader must be in
// effectiveStreamLoaderNames, so a new loader variant is inventoried too.
// pythonDefRe matches a Python function definition line; group 1 is its
// indentation, group 2 its name.
var pythonDefRe = regexp.MustCompile(`^([ \t]*)(?:async[ \t]+)?def[ \t]+([A-Za-z_][A-Za-z0-9_]*)`)

// pythonSQLRe marks a string literal that holds a query.
var pythonSQLRe = regexp.MustCompile(`(?i)\b(select|copy)\b`)

// pythonSource is a lexed Python file: its string literals (content spans)
// and, per line, whether the line starts a statement (not inside a string
// or an open bracket).
type pythonSource struct {
	text      string
	strs      [][2]int
	lineStart []int
	statement []bool
}

// lexPython splits text into comments, string literals and code, enough to
// find the string literals and the statement lines.
func lexPython(text string) pythonSource {
	src := pythonSource{text: text}
	depth := 0
	atStatement := true
	src.lineStart = append(src.lineStart, 0)
	src.statement = append(src.statement, true)
	newline := func(i int) {
		src.lineStart = append(src.lineStart, i+1)
		src.statement = append(src.statement, atStatement && depth == 0)
	}
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
			if i < len(text) {
				newline(i)
			}
		case '\'', '"':
			q := string(c)
			if strings.HasPrefix(text[i:], q+q+q) {
				q = q + q + q
			}
			start := i + len(q)
			j := start
			for j < len(text) && !strings.HasPrefix(text[j:], q) {
				if text[j] == '\\' {
					j++
				} else if text[j] == '\n' {
					if len(q) == 1 {
						break // unterminated single-line string
					}
					atStatement = false
					newline(j)
				}
				j++
			}
			src.strs = append(src.strs, [2]int{start, min(j, len(text))})
			atStatement = true
			i = j + len(q) - 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth = max(depth-1, 0)
		case '\n':
			newline(i)
		}
	}
	return src
}

// line returns the 0-based line of offset off.
func (p pythonSource) line(off int) int {
	n, _ := slices.BinarySearch(p.lineStart, off+1)
	return n - 1
}

// enclosingFuncs returns, per line, the innermost function whose body
// holds it ("<module>" outside any): a statement line at or left of a
// definition's indentation ends its body.
func (p pythonSource) enclosingFuncs() []string {
	type def struct {
		indent int
		name   string
	}
	var stack []def
	lines := strings.Split(p.text, "\n")
	out := make([]string, len(lines))
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if i < len(p.statement) && p.statement[i] && trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			indent := len(line) - len(trimmed)
			for len(stack) > 0 && indent <= stack[len(stack)-1].indent {
				stack = stack[:len(stack)-1]
			}
			if m := pythonDefRe.FindStringSubmatch(line); m != nil {
				stack = append(stack, def{len(m[1]), m[2]})
			}
		}
		out[i] = "<module>"
		if len(stack) > 0 {
			out[i] = stack[len(stack)-1].name
		}
	}
	return out
}

// pythonStreamReads returns the activity_streams reads of one Python file:
// string literals holding a query that reads activity_streams, keyed
// "<rel>:<enclosing function>:sql". Prose (comments, docstrings without a
// query) does not count.
func pythonStreamReads(rel, text string) map[string][]string {
	src := lexPython(text)
	funcs := src.enclosingFuncs()
	sites := map[string][]string{}
	for _, sp := range src.strs {
		body := text[sp[0]:sp[1]]
		if !pythonSQLRe.MatchString(body) {
			continue
		}
		for _, m := range activityStreamsReadRe.FindAllStringIndex(body, -1) {
			line := src.line(sp[0] + m[0])
			key := rel + ":" + funcs[line] + ":" + streamConsumerSQL
			sites[key] = append(sites[key], rel+":"+strconv.Itoa(line+1))
		}
	}
	return sites
}

// collectPythonStreamConsumers returns the reads of activity_streams in the
// Python services under servicesRoot (the ML service), keyed
// "<path relative to servicesRoot>:<enclosing function>:sql". Test files
// are skipped: they hold fixtures.
func collectPythonStreamConsumers(t *testing.T, servicesRoot string) map[string][]string {
	t.Helper()
	sites := map[string][]string{}
	err := filepath.WalkDir(filepath.Join(servicesRoot, "ml"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "tests" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".py") || strings.HasPrefix(d.Name(), "test_") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(servicesRoot, path)
		rel = filepath.ToSlash(rel)
		for k, v := range pythonStreamReads(rel, string(src)) {
			sites[k] = append(sites[k], v...)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk python sources: %v", err)
	}
	return sites
}

// TestPythonStreamReadScanner checks the Python scan on synthetic sources.
func TestPythonStreamReadScanner(t *testing.T) {
	src := `"""Module doc naming activity_streams in prose only."""
import x

QUERY = "SELECT time FROM activity_streams WHERE activity_id = $1"


# a comment: SELECT x FROM activity_streams
async def outer(
    pool,
) -> list:
    """Reads speeds from activity_streams."""
    rows = await pool.fetch(
        """
SELECT speed_ms
FROM activity_streams
        """,
    )

    def inner():
        return "SELECT 1 FROM public.activity_streams s"

    return pool.fetch("SELECT * FROM activities a JOIN activity_streams s ON s.activity_id = a.id")


def other():
    return 1
`
	got := pythonStreamReads("ml/synthetic.py", src)
	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"ml/synthetic.py:<module>:sql", "ml/synthetic.py:inner:sql", "ml/synthetic.py:outer:sql"}
	if !slices.Equal(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	if n := len(got["ml/synthetic.py:outer:sql"]); n != 2 {
		t.Fatalf("outer reads = %d, want 2 (%v)", n, got["ml/synthetic.py:outer:sql"])
	}
}

func TestEveryActivityStreamsConsumerIsClassified(t *testing.T) {
	sites, loaderDefs := collectStreamConsumers(t, "../..")
	if len(sites) == 0 {
		t.Fatal("scanner found no stream consumers; update the scanner")
	}
	py := collectPythonStreamConsumers(t, "../../..")
	if len(py) == 0 {
		t.Fatal("scanner found no Python stream consumers; update the scanner")
	}
	maps.Copy(sites, py)

	var problems []string
	for key, pos := range sites {
		if _, ok := streamConsumers[key]; !ok {
			problems = append(problems, key+" ("+strings.Join(pos, ", ")+"): unclassified stream consumer; add it to streamConsumers as raw, effective or n/a with a reason")
		}
	}
	for key, c := range streamConsumers {
		if _, ok := sites[key]; !ok {
			problems = append(problems, key+": classified consumer no longer exists")
		}
		switch c.class {
		case consumerRaw, consumerEffective, consumerSelected, consumerNA:
		default:
			problems = append(problems, key+": unknown class "+string(c.class))
		}
		if strings.TrimSpace(c.reason) == "" {
			problems = append(problems, key+": missing reason")
		}
	}
	for name, pos := range loaderDefs {
		if !effectiveStreamLoaderNames[name] {
			problems = append(problems, name+" ("+pos+"): effective stream loader missing from effectiveStreamLoaderNames")
		}
	}
	for name := range effectiveStreamLoaderNames {
		if _, ok := loaderDefs[name]; !ok {
			problems = append(problems, name+": listed effective stream loader no longer exists")
		}
	}
	slices.Sort(problems)
	if len(problems) > 0 {
		t.Errorf("stream consumers out of sync with the inventory:\n  %s", strings.Join(problems, "\n  "))
	}
}

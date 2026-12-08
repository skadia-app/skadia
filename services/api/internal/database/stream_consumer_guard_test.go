package database

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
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
	// consumerNA reads columns that carry no distance, speed or grade, or is
	// the loader definition itself.
	consumerNA streamConsumerClass = "n/a"
)

type streamConsumer struct {
	class  streamConsumerClass
	reason string
}

// streamLoaderNames are the loaders whose calls are inventoried. A call of
// GetEffectiveStream* is matched by prefix.
var streamLoaderNames = map[string]bool{
	"GetStreams":                 true,
	"GetStreamPoints":            true,
	"GetStreamPointsTx":          true,
	"GetStreamPointsLightweight": true,
	"GetActivityStreams":         true,
	"GetActivityGPSStream":       true,
	"getEnrichmentStream":        true,
	"GetEnrichmentStream":        true,
	"loadValueCheckStream":       true,
}

const effectiveLoaderPrefix = "GetEffectiveStream"

var activityStreamsReadRe = regexp.MustCompile(`(?i)\b(from|join)\s+activity_streams\b`)

// streamConsumers is the inventory of every stream loader call and every SQL
// read of activity_streams outside internal/migrate. Keys are
// "<path relative to services/api>:<function>".
var streamConsumers = map[string]streamConsumer{
	"cmd/lift_detect_db_scan/main.go:loadStreamPoints":                                   {consumerRaw, "lift detection dev tool; lift detection must not depend on decisions"},
	"internal/agent/tools/activity_context.go:buildWeatherActivityPointSQL":              {consumerNA, "time, lat, lng, altitude only"},
	"internal/agent/tools/activity_context.go:buildWeatherAtPointTimeSQL":                {consumerNA, "time, lat, lng, altitude only"},
	"internal/backfill/activity_enrichments.go:enrichOneCandidate":                       {consumerNA, "surface and track analysis read geometry only"},
	"internal/bestefforts/service.go:recalcAllLoadedActivities":                          {consumerEffective, "best efforts are derived results; batch-loaded sources"},
	"internal/database/activities_db.go:countStreamChannels":                             {consumerNA, "counts sensor channels"},
	"internal/database/activities_db.go:getStreamPointsLightweight":                      {consumerRaw, "raw lightweight loader: every stored row"},
	"internal/database/activities_db.go:getStreams":                                      {consumerRaw, "raw API-response loader: every stored row"},
	"internal/database/activities_db.go:deleteStreams":                                   {consumerRaw, "writer, covered by the streams_rev guard"},
	"internal/database/activities_db.go:getStreamPoints":                                 {consumerRaw, "raw point loader behind GetStreamPoints and GetStreamPointsTx"},
	"internal/database/activities_extended.go:GetActivityStreams":                        {consumerRaw, "HR-zone fallback only"},
	"internal/database/activities_extended.go:GetPowerStreamsForPeriod":                  {consumerNA, "power only"},
	"internal/database/analytics_health.go:GetActivityGlucose":                           {consumerNA, "glucose only"},
	"internal/database/autotitle.go:GetAutoTitleActivityInput":                           {consumerNA, "altitude, lat, lng only"},
	"internal/database/dem.go:ApplyDEMElevation":                                         {consumerRaw, "DEM correction rewrites the stored rows"},
	"internal/database/dem.go:DEMCoverage":                                               {consumerRaw, "coverage of the DEM rewrite's point set"},
	"internal/database/developer_field_reimport.go:ListDeveloperFieldReimportCandidates": {consumerNA, "developer fields only"},
	"internal/database/developer_fields.go:getDeveloperFieldsForActivity":                {consumerNA, "developer fields only"},
	"internal/database/dive_db.go:getDivePo2Stats":                                       {consumerNA, "dive pO2 and depth only"},
	"internal/database/effective_details.go:effectiveDetailWindowSQL":                    {consumerEffective, "device laps, splits and segment laps adjusted to the effective values on read"},
	"internal/database/effective_session.go:EffectiveSessionGradeStats":                  {consumerEffective, "session grade statistics from the effective per-point grade"},
	"internal/database/effective_streams.go:effectiveAllSQL":                             {consumerEffective, "unwindowed fallback of the effective loads when the activity window holds none of the rows (stored values, stale)"},
	"internal/database/effective_streams.go:effectiveGPSRawAllSQL":                       {consumerEffective, "unwindowed fallback of the file-only effective GPS load (stored values, stale)"},
	"internal/database/effective_streams.go:effectiveGPSRawWindowSQL":                    {consumerEffective, "file-only effective GPS load: window rows with a position"},
	"internal/database/effective_streams.go:effectiveWindowSQL":                          {consumerEffective, "window suffix of every effective stream load"},
	"internal/database/effective_streams.go:pmcFileSQL":                                  {consumerEffective, "unwindowed fallback of the file-only training-load load (stored values, stale)"},
	"internal/database/effective_streams.go:pmcFileWindowSQL":                            {consumerEffective, "file-only training-load load: window rows"},
	"internal/database/effective_streams.go:GetEffectiveStreamPoints":                    {consumerEffective, "effective loader"},
	"internal/database/effective_laps_probe.go:loadProbeWindowTimes":                     {consumerNA, "calibration probe: row times only, to count the rows device laps leave out"},
	"internal/database/effective_streams_probe.go:ProbeEffectiveStream":                  {consumerEffective, "calibration probe: counts stored rows outside the window and runs the derived load for given sources"},
	"internal/database/enrichment_db.go:getStreamPointNearTime":                          {consumerNA, "time, lat, lng only"},
	"internal/database/gdpr.go:DeleteUserData":                                           {consumerRaw, "writer, covered by the streams_rev guard (user deletion)"},
	"internal/database/segments.go:getActivityGPSStream":                                 {consumerRaw, "raw geometry loader (lat, lng, speed); consumers that need effective speed use GetEffectiveGPSStream"},
	"internal/database/stream_dedup.go:CountActivityStreamDuplicates":                    {consumerNA, "counts rows"},
	"internal/database/stream_rewrite.go:hasStreamPoints":                                {consumerNA, "counts rows"},
	"internal/database/stream_rewrite.go:ReplaceStreamsTx":                               {consumerRaw, "stream rewrite primitive; stored rows"},
	"internal/database/stream_rewrite.go:RewriteStreams":                                 {consumerRaw, "stream rewrite primitive; stored rows"},
	"internal/database/tracks.go:batchDwellInCircleQ":                                    {consumerRaw, "geofence dwell gate (speed_ms < 3.0) accepted on stored values next to a sample-count, duration and radius test"},
	"internal/database/tracks.go:ensureActivityTrackOn":                                  {consumerNA, "track geometry"},
	"internal/database/tracks.go:rebuildActivityTrack":                                   {consumerNA, "track geometry"},
	"internal/database/value_check_input.go:LoadValueCheckInputTx":                       {consumerRaw, "input of the plausibility check; must not depend on decisions"},
	"internal/database/value_check_input.go:loadValueCheckSiblings":                      {consumerRaw, "input of the plausibility check; must not depend on decisions"},
	"internal/database/value_check_input.go:loadValueCheckStream":                        {consumerRaw, "input of the plausibility check; must not depend on decisions"},
	"internal/enrichment/lift_enrich.go:readStage3WindowRow":                             {consumerRaw, "lift detection; must not depend on decisions"},
	"internal/enrichment/re_enrich.go:reEnrichActivity":                                  {consumerEffective, "ascents, stops and intervals use the effective stream; surfaces read geometry only"},
	"internal/enrichment/stage1.go:RunGeoAndPublishStage2":                               {consumerNA, "surface analysis reads geometry only"},
	"internal/enrichment/stage1.go:RunStage1":                                            {consumerNA, "surface analysis reads geometry only"},
	"internal/enrichment/stream_enrich.go:GetEnrichmentStream":                           {consumerRaw, "exported raw loader for geometry-only callers"},
	"internal/enrichment/stream_enrich.go:RunStreamEnrichment":                           {consumerEffective, "stops, ascents and intervals use the effective stream; the lift module stays on the raw stream"},
	"internal/enrichment/stream_enrich.go:effectiveEnrichmentStream":                     {consumerEffective, "effective stream for stops, ascents and intervals; the window rows of the stored stream when the effective values are the stored ones"},
	"internal/enrichment/stream_enrich.go:getEnrichmentStream":                           {consumerRaw, "raw enrichment loader"},
	"internal/enrichment/weather_streams.go:MidpointGPS":                                 {consumerNA, "lat, lng only"},
	"internal/enrichment/weather_streams.go:SummitPoint":                                 {consumerNA, "lat, lng, altitude only"},
	"internal/fusion/stitcher.go:loadGPSStream":                                          {consumerRaw, "builds the fused stream from the source recordings"},
	"internal/handler/activities.go:ExportActivity":                                      {consumerEffective, "generated exports serialise effective values"},
	"internal/handler/activities.go:GetZoneDistribution":                                 {consumerNA, "heart rate only"},
	"internal/handler/activities.go:UpdateActivity":                                      {consumerEffective, "best efforts after a sport edit"},
	"internal/handler/activities.go:exportMultiSessionFIT":                               {consumerEffective, "generated exports serialise effective values"},
	"internal/handler/activity_edit_ops.go:SplitActivity":                                {consumerRaw, "computes new file values (origin edited)"},
	"internal/handler/activity_edit_ops.go:mergeStreamFieldsTx":                          {consumerRaw, "writer, covered by the streams_rev guard"},
	"internal/handler/activity_edit_ops.go:recordTrimTx":                                 {consumerRaw, "computes new file values (origin edited)"},
	"internal/handler/admin_stream_dedup.go:applyStreamDedupActivity":                    {consumerRaw, "storage maintenance of the stored rows"},
	"internal/handler/admin_stream_dedup.go:dryRunStreamDedupActivity":                   {consumerRaw, "storage maintenance of the stored rows"},
	"internal/handler/backfill_dev_columns.go:backfillSuuntoColumnsForUser":              {consumerNA, "developer fields only"},
	"internal/handler/backfill_developer_apps.go:BackfillDeveloperApps":                  {consumerNA, "developer fields only"},
	"internal/handler/editor.go:DetectGPSOutliersHandler":                                {consumerRaw, "editor works on the stored rows"},
	"internal/handler/editor.go:DetectHRSpikesHandler":                                   {consumerRaw, "editor works on the stored rows"},
	"internal/handler/editor.go:applyEditDraft":                                          {consumerRaw, "snaps the draft's trim times to the stored points; only the timestamps are read"},
	"internal/handler/editor.go:applySidecarEdits":                                       {consumerRaw, "editor works on the stored rows"},
	"internal/handler/editor.go:recalcActivityMetricsFromStreams":                        {consumerRaw, "editor recalculation computes new file values"},
	"internal/handler/export_zip.go:exportActivityBytes":                                 {consumerEffective, "generated exports serialise effective values"},
	"internal/handler/fusion_merge.go:FusionMerge":                                       {consumerRaw, "builds the fused stream and its file values"},
	"internal/handler/fusion_merge.go:RevertFusion":                                      {consumerEffective, "best efforts after revert"},
	"internal/handler/fusion_merge.go:applyFusionTxExtras":                               {consumerRaw, "builds the fused stream and its file values"},
	"internal/handler/fusion_merge.go:computeElevationFromStreams":                       {consumerRaw, "fusion elevation from the stored rows"},
	"internal/handler/fusion_merge.go:copyTargetStreamsInto":                             {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_merge.go:fusionMergeGPSFromSource":                          {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_merge.go:fusionMergeStreamColumn":                           {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_merge.go:insertUnifiedTimelineInto":                         {consumerRaw, "builds the fused stream"},
	"internal/handler/fusion_merge.go:postCommitFusionCleanup":                           {consumerEffective, "best efforts after fusion"},
	"internal/handler/fusion_merge.go:recomputeFusionAggregates":                         {consumerRaw, "fusion aggregates are file values of the fused recording"},
	"internal/handler/recompute.go:recomputeBestEffortsAndRunningForm":                   {consumerEffective, "best efforts are derived results; running form reads no governed column"},
	"internal/handler/recompute.go:reprocessActivity":                                    {consumerRaw, "speed smoothing rewrites the stored speed; surfaces read geometry only"},
	"internal/handler/route_from_activity.go:RouteDraftFromActivity":                     {consumerRaw, "route geometry from the recording"},
	"internal/handler/route_from_activity.go:RouteFromActivity":                          {consumerRaw, "route geometry from the recording"},
	"internal/handler/route_from_activity.go:RouteFromActivityWaypoints":                 {consumerRaw, "route geometry from the recording"},
	"internal/handler/streams.go:GetStreams":                                             {consumerEffective, "API streams are effective by default; values=stored returns the stored rows"},
	"internal/handler/value_transitions.go:restoreRecordedAltitude":                      {consumerRaw, "switch-back reads the stored rows to restore their recorded altitude"},
	"internal/importer/duplicate_detector.go:CheckTier1":                                 {consumerRaw, "compares recordings"},
	"internal/importer/duplicate_detector.go:CheckTier2WithMaxDuration":                  {consumerRaw, "compares recordings"},
	"internal/importer/service.go:PostProcess":                                           {consumerEffective, "best efforts on import"},
	"internal/pmc/service.go:loadTSSStreams":                                             {consumerEffective, "training load uses effective speed and grade"},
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

// collectStreamConsumers returns key -> first position for every loader call
// and SQL read of activity_streams under root.
func collectStreamConsumers(t *testing.T, root string) map[string]string {
	t.Helper()
	sites := map[string]string{}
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
					key := rel + ":" + vs.Names[i].Name
					ast.Inspect(v, func(n ast.Node) bool {
						if x, ok := n.(*ast.BasicLit); ok && x.Kind == token.STRING {
							if s, err := strconv.Unquote(x.Value); err == nil && activityStreamsReadRe.MatchString(s) {
								if _, seen := sites[key]; !seen {
									sites[key] = rel + ":" + strconv.Itoa(fset.Position(x.Pos()).Line)
								}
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
			key := rel + ":" + fd.Name.Name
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
					if streamLoaderNames[name] || strings.HasPrefix(name, effectiveLoaderPrefix) {
						if _, seen := sites[key]; !seen {
							sites[key] = rel + ":" + strconv.Itoa(fset.Position(x.Pos()).Line)
						}
					}
				case *ast.BasicLit:
					if x.Kind != token.STRING {
						return true
					}
					s, err := strconv.Unquote(x.Value)
					if err == nil && activityStreamsReadRe.MatchString(s) {
						if _, seen := sites[key]; !seen {
							sites[key] = rel + ":" + strconv.Itoa(fset.Position(x.Pos()).Line)
						}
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
	return sites
}

// TestEveryActivityStreamsConsumerIsClassified requires every function that
// loads activity stream points (or reads activity_streams in SQL) to be
// classified as raw, effective or n/a with a reason. A new consumer
// fails until it is classified; a renamed or removed one fails as stale.
func TestEveryActivityStreamsConsumerIsClassified(t *testing.T) {
	sites := collectStreamConsumers(t, "../..")
	if len(sites) == 0 {
		t.Fatal("scanner found no stream consumers; update the scanner")
	}

	var problems []string
	for key, pos := range sites {
		c, ok := streamConsumers[key]
		if !ok {
			problems = append(problems, key+" ("+pos+"): unclassified stream consumer; add it to streamConsumers as raw, effective or n/a with a reason")
		}
		_ = c
	}
	for key, c := range streamConsumers {
		if _, ok := sites[key]; !ok {
			problems = append(problems, key+": classified consumer no longer exists")
		}
		switch c.class {
		case consumerRaw, consumerEffective, consumerNA:
		default:
			problems = append(problems, key+": unknown class "+string(c.class))
		}
		if strings.TrimSpace(c.reason) == "" {
			problems = append(problems, key+": missing reason")
		}
	}
	slices.Sort(problems)
	if len(problems) > 0 {
		t.Errorf("stream consumers out of sync with the inventory:\n  %s", strings.Join(problems, "\n  "))
	}
}

package database

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// How a table that references activities relates to the effective values.
type derivedStoreKind string

const (
	// derivedByQueue: derived from the effective stream and rebuilt by the
	// stream-only recompute (activity_derived_recompute_queue, queued by
	// the totals write path through enqueueDerivedRecomputeTx; see
	// internal/handler/stream_recompute.go).
	derivedByQueue derivedStoreKind = "recomputed by the queue"
	// derivedFromFile: device records parsed from the source file; an
	// import or a reprocess writes them, they keep the recorded values (a
	// reader that shows governed values applies the decisions on read).
	derivedFromFile derivedStoreKind = "device record from the source file"
	// derivedFromGeometry: built from positions and times only, which no
	// value decision changes (a trim or split edit rebuilds them itself).
	derivedFromGeometry derivedStoreKind = "positions and times only"
	// valueCheckInput: an input of the plausibility check; its writers
	// queue a re-check (TestEveryValueCheckInputWriterRechecks).
	valueCheckInput derivedStoreKind = "value-check input"
	// valueCheckState: state of the value plausibility itself.
	valueCheckState derivedStoreKind = "value plausibility state"
	// notDerived: user content, links or bookkeeping, not computed from the
	// activity's values.
	notDerived derivedStoreKind = "not derived"
)

// activityStores classifies every table that names activities (see
// TestEveryActivityStoreIsClassified).
// A new table fails TestEveryActivityStoreIsClassified until it is listed:
// a store derived from the effective stream must be rebuilt by the
// stream-only recompute, or say why not.
var activityStores = map[string]struct {
	kind   derivedStoreKind
	reason string
}{
	"activities":                           {notDerived, "parent_id: the activity row itself; its totals come from the re-check, running form and training load from the queue"},
	"activity_climb_pro_events":            {derivedFromFile, "climb events recorded by the device"},
	"activity_climbs":                      {derivedByQueue, "ascent detection (RunStreamEnrichment)"},
	"activity_derived_recompute_queue":     {valueCheckState, "the recompute and re-check queue"},
	"activity_detected_laps":               {derivedByQueue, "lap detection (DetectAndStoreLaps)"},
	"activity_developer_apps":              {derivedFromFile, "developer data field metadata"},
	"activity_dive_gases":                  {derivedFromFile, "dive gas settings"},
	"activity_dive_settings":               {derivedFromFile, "dive computer settings"},
	"activity_edits":                       {valueCheckInput, "trim and split edits"},
	"activity_enrichment_meta":             {derivedFromGeometry, "track analysis of the route geometry"},
	"activity_enrichments":                 {derivedFromGeometry, "track analysis of the route geometry"},
	"activity_events":                      {valueCheckInput, "timer events of the source file"},
	"activity_fusion_memberships":          {valueCheckInput, "fusion sources and the multisport flag"},
	"workshop_assignment_reviews":          {notDerived, "unconfirmed gear choices retained for review"},
	"activity_gear_assignments":            {notDerived, "gear links; gear usage is refreshed after a totals change commits (AfterTotalsChange)"},
	"activity_geo_tags":                    {derivedByQueue, "stop places are rebuilt with the stops (RunStreamEnrichment); the other place tags come from positions"},
	"activity_hr_data":                     {derivedFromFile, "heart rate records; heart rate is no governed value"},
	"activity_intervals":                   {derivedByQueue, "interval detection (RunStreamEnrichment)"},
	"activity_jumps":                       {derivedFromFile, "jumps recorded by the device"},
	"activity_laps":                        {derivedFromFile, "laps recorded by the device; read with the decisions applied (GetEffectiveLaps)"},
	"activity_lengths":                     {derivedFromFile, "pool lengths recorded by the device"},
	"activity_lift_candidates":             {valueCheckInput, "lift segments"},
	"activity_photos":                      {notDerived, "user photos"},
	"activity_privacy_sections":            {notDerived, "user privacy zones of the route"},
	"activity_rr_intervals":                {derivedFromFile, "beat-to-beat intervals"},
	"activity_segment_laps":                {derivedFromFile, "segment laps recorded by the device; read with the decisions applied (GetEffectiveSegmentLaps)"},
	"activity_sensors":                     {valueCheckInput, "sensors of the recording"},
	"activity_sets":                        {derivedFromFile, "strength sets recorded by the device"},
	"activity_split_summaries":             {derivedFromFile, "split summaries recorded by the device; read with the decisions applied (GetEffectiveSplits)"},
	"activity_splits":                      {derivedFromFile, "splits recorded by the device; read with the decisions applied (GetEffectiveSplits)"},
	"activity_stops":                       {derivedByQueue, "stop detection (RunStreamEnrichment)"},
	"activity_streams":                     {valueCheckInput, "the stream; its writers re-check or rewrite through the transitions"},
	"activity_gear_removals":               {notDerived, "user gear removals"},
	"activity_tag_removals":                {notDerived, "user tag removals"},
	"activity_tags":                        {valueCheckInput, "tag links; a removed modifier tag clears its flag"},
	"activity_time_in_zone":                {derivedFromFile, "time in heart rate and power zones; neither is a governed value"},
	"activity_tracks":                      {derivedFromGeometry, "the route geometry"},
	"activity_sport_changes":               {notDerived, "pending refreshes after a change of sport"},
	"activity_value_check_cache":           {valueCheckState, "check results keyed by a hash of the check inputs"},
	"activity_value_decisions":             {valueCheckState, "the persisted decisions, written with the totals"},
	"activity_value_transitions":           {valueCheckState, "pending source transitions"},
	"activity_weather":                     {derivedFromGeometry, "weather at the start time and position"},
	"best_effort_exclusions":               {notDerived, "user exclusions of best efforts"},
	"best_efforts":                         {derivedByQueue, "best efforts (recomputeBestEffortsAndRunningForm)"},
	"counting_changes":                     {notDerived, "pending refreshes of stored results, written by triggers"},
	"counting_companion_changes":           {notDerived, "pending writes of counting settings to companion files"},
	"enrichment_errors":                    {notDerived, "enrichment error log"},
	"fusion_candidates":                    {derivedFromGeometry, "time overlap and field richness of two recordings"},
	"fusion_pair_checks":                   {derivedFromGeometry, "pairs compared for fusion_candidates, keyed by a fingerprint of their inputs"},
	"garmin_entries":                       {notDerived, "import bookkeeping"},
	"heatmap_lines":                        {derivedFromGeometry, "heatmap of the route geometry"},
	"heatmap_points":                       {notDerived, "no longer written or read; kept for older versions"},
	"import_log":                           {notDerived, "import bookkeeping"},
	"recording_group_members":              {valueCheckInput, "recording-group siblings"},
	"recording_groups":                     {valueCheckInput, "recording groups (the primary activity)"},
	"segment_efforts":                      {derivedByQueue, "segment matching (MatchActivitySegments), counts of the segment per batch"},
	"segment_recalculation_run_activities": {notDerived, "segment recalculation bookkeeping"},
	"segments":                             {notDerived, "a segment created from the activity's route"},
	"target_activity_observations":         {derivedByQueue, "rebuilt from the segment efforts"},
	"target_reports":                       {notDerived, "user reports naming the activity"},
	"target_user_content":                  {notDerived, "user content attached to the activity"},
	"user_daily_features":                  {notDerived, "values per day; no service writes the table"},
}

// TestEveryActivityStoreIsClassified fails when a table with a foreign key
// to activities or a column activity_id is missing from activityStores, or an
// entry names no such table. The hypertables have the column only: triggers
// replace their foreign key.
func TestEveryActivityStoreIsClassified(t *testing.T) {
	pool := testdb.Open(t)
	rows, err := pool.Query(context.Background(), `
		SELECT c.relname
		  FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public'
		 WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
		   AND (EXISTS (SELECT FROM pg_constraint k WHERE k.conrelid = c.oid
		                AND k.contype = 'f' AND k.confrelid = 'public.activities'::regclass)
		        OR EXISTS (SELECT FROM pg_attribute a WHERE a.attrelid = c.oid
		                   AND a.attname = 'activity_id' AND NOT a.attisdropped))
		 ORDER BY 1`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	var problems []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan: %v", err)
		}
		seen[name] = true
		e, ok := activityStores[name]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s references activities: classify it in activityStores (a store derived from the effective stream must be rebuilt by the stream-only recompute)", name))
		case e.kind == "" || strings.TrimSpace(e.reason) == "":
			problems = append(problems, name+": entry without a kind or reason")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	for name := range activityStores {
		if !seen[name] {
			problems = append(problems, name+": stale activityStores entry (no reference to activities)")
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("tables referencing activities:\n  %s", strings.Join(problems, "\n  "))
	}
}

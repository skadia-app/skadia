package database

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// jobOrigins lists every job kind that this process starts, claims or
// resumes, grouped by the source of its identity.
var jobOrigins = func() map[string]dbaccount.WorkOrigin {
	kinds := map[string]dbaccount.WorkOrigin{}
	for _, group := range []struct {
		origin dbaccount.WorkOrigin
		kinds  []string
	}{
		{dbaccount.WorkOrigin{Source: dbaccount.JobRow}, []string{
			JobTypeLoadRecompute, JobTypeValueCheck, JobTypeStreamRecompute, JobTypeCountingRefresh,
			JobTypeValueTransition, JobTypeValueBulk, JobTypeSegmentEffortZones, JobTypeRecordingGroupSports,
			JobTypeSportChanges, JobTypePrivacyTracks, JobTypeWorkshopTakeover,
			JobTypeApplyRules, JobTypeApplyRule, "activity_derived_refresh", "activity_re_enrich", "activity_recompute",
			"recompute_multisport", "fusion_queue_compute", "enrichment_backfill", "geocoding_backfill",
			"lift_recompute", "phash_backfill", "photo_embed_backfill", "photo_preview_recompute",
			"photo_thumb_recompute", "shadowfs_rename", "weather_backfill", "recalc_best_efforts",
			"garmin_import", "strava_import", "komoot_import", "data_import", "gdpr_export",
			"best_efforts_recalc", "data_import_enrichment", "heatmap_rebuild", "pmc_recalc", "segment_matching"}},
		{dbaccount.WorkOrigin{Source: dbaccount.WorkRow, Purpose: dbaccount.Upkeep}, []string{
			"admin_stream_dedup", "backfill_activity_countries", "backfill_activity_enrichments",
			"meta_backfill", "recalc_best_efforts_all", "shadowfs_reconcile", "thumbnail_backfill"}},
		{dbaccount.WorkOrigin{Source: dbaccount.WorkRow, Purpose: dbaccount.Compare}, []string{"segment_recalculation"}},
		{dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Compare}, []string{"segment_recompute"}},
		{dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Admin}, []string{"compression_toggle"}},
		{dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Maps}, []string{"dem_import", "osm_enrichment"}},
	} {
		for _, kind := range group.kinds {
			if _, twice := kinds[kind]; twice {
				panic("job kind " + kind + " has two origins")
			}
			kinds[kind] = group.origin
		}
	}
	return kinds
}()

// JobOrigin is shared by direct starts, lease claims and legacy resumes.
// Scheduled runs carry their origin on the task definition.
func JobOrigin(kind string) dbaccount.WorkOrigin { return jobOrigins[kind] }

// JobKinds returns every job kind that has an origin, sorted.
func JobKinds() []string { return slices.Sorted(maps.Keys(jobOrigins)) }

// ActivityWork checks an activity referenced by a queue row or upload event
// before entering account work. A lost lookup must not become a missing owner.
func (db *DB) ActivityWork(ctx context.Context, activityID, asserted string) (context.Context, error) {
	owner := asserted
	if db.Accounts.Enabled() {
		if _, err := uuid.Parse(activityID); err != nil {
			return ctx, db.Accounts.WorkConflict()
		}
		var err error
		owner, err = assignmentOwnerTx(dbaccount.System(ctx, dbaccount.Upkeep), db.Pool, activityID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return ctx, err
		}
	}
	return (dbaccount.WorkOrigin{Source: dbaccount.StoredObject}).Bind(ctx, db.Accounts, owner, asserted)
}

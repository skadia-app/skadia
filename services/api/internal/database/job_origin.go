package database

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// JobOrigin is shared by direct starts, lease claims and legacy resumes.
// Scheduled runs carry their origin on the task definition.
func JobOrigin(kind string) dbaccount.WorkOrigin {
	switch kind {
	case JobTypeLoadRecompute, JobTypeValueCheck, JobTypeStreamRecompute, JobTypeCountingRefresh,
		JobTypeValueTransition, JobTypeValueBulk, JobTypeSegmentEffortZones, JobTypeRecordingGroupSports,
		JobTypeSportChanges, JobTypePrivacyTracks, JobTypeWorkshopTakeover,
		JobTypeApplyRules, JobTypeApplyRule, "activity_derived_refresh", "activity_re_enrich", "activity_recompute",
		"recompute_multisport", "fusion_queue_compute", "enrichment_backfill", "geocoding_backfill",
		"lift_recompute", "phash_backfill", "photo_embed_backfill", "photo_preview_recompute",
		"photo_thumb_recompute", "shadowfs_rename", "weather_backfill", "recalc_best_efforts",
		"garmin_import", "strava_import", "komoot_import", "data_import", "gdpr_export",
		"best_efforts_recalc", "data_import_enrichment", "heatmap_rebuild", "pmc_recalc", "segment_matching":
		return dbaccount.WorkOrigin{Source: dbaccount.JobRow}
	case "admin_stream_dedup", "backfill_activity_countries", "backfill_activity_enrichments",
		"meta_backfill", "recalc_best_efforts_all", "shadowfs_reconcile", "thumbnail_backfill":
		return dbaccount.WorkOrigin{Source: dbaccount.WorkRow, Purpose: dbaccount.Upkeep}
	case "segment_recalculation":
		return dbaccount.WorkOrigin{Source: dbaccount.WorkRow, Purpose: dbaccount.Compare}
	case "segment_recompute":
		return dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Compare}
	case "compression_toggle":
		return dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Admin}
	case "dem_import", "osm_enrichment":
		return dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Maps}
	}
	return dbaccount.WorkOrigin{}
}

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

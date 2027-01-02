package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activitytitle"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// InsertMultisportParent inserts a bare parent activity for a multisport session.
// The parent holds no metrics itself; metrics are aggregated from children via
// AggregateParentMetrics after all children are inserted.
// file_hash is stored so re-imports of the same file can detect the existing parent.
// A Strava ID that another activity holds stays there and is cleared in act.
func (db *DB) InsertMultisportParent(ctx context.Context, act *model.Activity) error {
	if err := insertMultisportParent(ctx, db.Pool, act); err != nil {
		return err
	}
	db.ActivityImported()
	return nil
}

// InsertMultisportParentTx is InsertMultisportParent within a transaction. The
// caller reports the import with ActivityImported once it has committed.
func InsertMultisportParentTx(ctx context.Context, tx pgx.Tx, act *model.Activity) error {
	return insertMultisportParent(ctx, tx, act)
}

func insertMultisportParent(ctx context.Context, q rowQuerier, act *model.Activity) error {
	return q.QueryRow(ctx, `
		INSERT INTO activities (
			id, user_id, sport_type, sub_type, title, started_at, file_hash,
			is_indoor, is_electric, is_virtual, exclude_from_heatmap, has_gps,
			visibility, enrichment_status, garmin_activity_id, strava_activity_id, komoot_tour_id,
			source, import_pending_hash, rule_unavailable_sources, description, ended_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10, $11, $15, 'complete', $12,
			(SELECT $13::bigint WHERE NOT EXISTS (SELECT 1 FROM activities WHERE user_id = $2 AND strava_activity_id = $13)),
			$14, $16, $17, $18, $19, $20)
		RETURNING strava_activity_id`,
		act.ID, act.UserID, act.SportType, act.SubType, act.Title, act.StartedAt, act.FileHash,
		act.IsIndoor, act.IsElectric, act.IsVirtual, act.HasGPS, act.GarminActivityID, act.StravaActivityID, act.KomootTourID,
		visibilityOrDefault(act.Visibility), act.Source, act.ImportPendingHash, ImportRuleSources(), act.Description, act.EndedAt,
	).Scan(&act.StravaActivityID)
}

// AcquireMultisportImportLock serializes a recording's hash and platform
// identities across replicas. Small pools cannot spare another connection
// while a child holds its own postprocess lock and performs queries.
func (db *DB) AcquireMultisportImportLock(ctx context.Context, userID string) (func(), error) {
	// Even imports started from a background context must be able to give
	// up waiting for a stalled replica. This only bounds acquisition.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	key := "!multisport:" + userID
	cfg := db.Pool.Config()
	if db.ProcessConnections() >= 40 {
		return db.AcquireActivityPostProcessLock(ctx, key)
	}
	conn, err := db.Accounts.Connect(ctx, cfg.ConnConfig)
	if err != nil {
		return nil, err
	}
	closeConn := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(closeCtx); err != nil {
			slog.Warn("multisport import connection close failed", "error", err)
		}
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended('activity_postprocess:' || $1, 0))`, key); err != nil {
		closeConn()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			defer closeConn()
			// Confirm release before the next operation tries a shared lock.
			// Closing a connection alone does not wait for server-side cleanup.
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var unlocked bool
			err := conn.QueryRow(unlockCtx,
				`SELECT pg_advisory_unlock(hashtextextended('activity_postprocess:' || $1, 0))`,
				key).Scan(&unlocked)
			if err != nil || !unlocked {
				slog.Warn("multisport import advisory unlock failed; closing backend session",
					"unlocked", unlocked, "error", err)
			}
		})
	}, nil
}

// FindMultisportRecording resolves an original even if an older importer
// merged it into one activity, or attached its platform ID to a leg. The file
// decides before the IDs. legStravaIDs are those of its legs. They only lead to
// one stored recording with legs, as any other holder is an activity of its own.
func (db *DB) FindMultisportRecording(ctx context.Context, key *model.Activity, legStravaIDs ...int64) (*model.Activity, error) {
	// A group the user made of single activities is no recording.
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT ON (COALESCE(p.id, a.id)) COALESCE(p.id, a.id), CASE
		    WHEN a.file_hash = $2 OR a.sport_type = 'multisport' AND a.import_pending_hash = $2 THEN 0
		    WHEN a.strava_activity_id = ANY($6) THEN 2
		    ELSE 1 END AS proof
		FROM activities a
		LEFT JOIN activities p ON p.id = a.parent_id AND p.user_id = a.user_id AND p.sport_type = 'multisport'
		WHERE a.user_id = $1 AND (a.file_hash = $2 OR (a.sport_type = 'multisport' AND a.import_pending_hash = $2)
		    OR a.garmin_activity_id = $3 OR a.komoot_tour_id = $5
		    OR a.strava_activity_id = $4 AND (p.id IS NULL OR p.file_hash IS NOT NULL)
		    OR a.strava_activity_id = ANY($6) AND CASE WHEN p.id IS NULL THEN a.sport_type = 'multisport' AND a.file_hash IS NOT NULL
		        ELSE p.file_hash IS NOT NULL END)
		ORDER BY COALESCE(p.id, a.id), proof`,
		key.UserID, key.FileHash, key.GarminActivityID, key.StravaActivityID, key.KomootTourID, legStravaIDs)
	if err != nil {
		return nil, err
	}
	const byLeg = 2
	type match struct {
		ID    string
		Proof int
	}
	matches, err := pgx.CollectRows(rows, pgx.RowToStructByPos[match])
	if err != nil || len(matches) == 0 {
		return nil, err
	}
	slices.SortStableFunc(matches, func(a, b match) int { return a.Proof - b.Proof })
	best := matches[0]
	if len(matches) > 1 && matches[1].Proof == best.Proof {
		if best.Proof == byLeg {
			return nil, nil
		}
		return nil, fmt.Errorf("file and platform identifiers match different recordings")
	}
	return db.GetActivity(ctx, best.ID)
}

// lockRecordingTx locks a multisport activity and its legs in id order, as
// deletion, reprocessing and new time zones do. Writers of the whole and then
// of its legs take it first, or they could wait for each other.
func lockRecordingTx(ctx context.Context, tx pgx.Tx, userID, id string) error {
	_, err := tx.Exec(ctx, `
		SELECT 1 FROM activities WHERE user_id = $1 AND (id = $2 OR parent_id = $2)
		ORDER BY id FOR NO KEY UPDATE`, userID, id)
	if err != nil {
		return fmt.Errorf("lock multisport recording: %w", err)
	}
	return nil
}

// BackfillRecordingIDs keeps identifiers already attached to a legacy leg and
// lets uniqueness violations of Garmin and Komoot IDs from unrelated activities
// reach the caller. A Strava ID that such an activity holds stays there, and
// taken is set. commutes are the file hashes of the legs that Strava marks as
// commutes. As with SetActivityStravaID, only the first link flags them and the
// recording. flagged reports whether that has changed an activity.
func (db *DB) BackfillRecordingIDs(ctx context.Context, id string, key *model.Activity, commutes ...string) (flagged, taken bool, err error) {
	if key.GarminActivityID == nil && key.StravaActivityID == nil && key.KomootTourID == nil {
		return false, false, nil
	}
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if len(commutes) != 0 {
			// The flag also assigns its system tag.
			if err := LockUserTagAutomationLifecycleTx(ctx, tx, key.UserID); err != nil {
				return err
			}
		}
		if err := lockRecordingTx(ctx, tx, key.UserID, id); err != nil {
			return err
		}
		var linked bool
		err := tx.QueryRow(ctx, `
			UPDATE activities a SET
			    garmin_activity_id = COALESCE(a.garmin_activity_id, CASE WHEN NOT EXISTS (
			        SELECT 1 FROM activities c WHERE c.user_id = a.user_id AND c.parent_id = a.id AND c.garmin_activity_id = $3) THEN $3 END),
			    strava_activity_id = COALESCE(a.strava_activity_id, CASE WHEN NOT EXISTS (
			        SELECT 1 FROM activities c WHERE c.user_id = a.user_id AND c.strava_activity_id = $4) THEN $4 END),
			    komoot_tour_id = COALESCE(a.komoot_tour_id, CASE WHEN NOT EXISTS (
			        SELECT 1 FROM activities c WHERE c.user_id = a.user_id AND c.parent_id = a.id AND c.komoot_tour_id = $5) THEN $5 END)
			FROM (SELECT id, strava_activity_id FROM activities WHERE user_id = $1 AND id = $2 FOR UPDATE) before
			WHERE a.id = before.id
			RETURNING before.strava_activity_id IS NULL AND a.strava_activity_id IS NOT NULL, EXISTS (
			    SELECT 1 FROM activities c WHERE c.user_id = a.user_id AND c.strava_activity_id = $4
			    AND c.id <> a.id AND c.parent_id IS DISTINCT FROM a.id)`,
			key.UserID, id, key.GarminActivityID, key.StravaActivityID, key.KomootTourID).Scan(&linked, &taken)
		if err != nil || !linked || len(commutes) == 0 {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE activities SET is_commute = true
			WHERE user_id = $1 AND (id = $2 OR parent_id = $2 AND file_hash = ANY($3)) AND NOT is_commute`,
			key.UserID, id, commutes)
		flagged = tag.RowsAffected() > 0
		return err
	})
	return flagged, taken, err
}

// FreeLegStravaIDs prepares the legs of a recording to be linked to Strava.
// legs holds the file hash of the leg each ID belongs to. An earlier import can
// have linked the recording as a whole, or another leg, to it; the ID is taken
// from there unless its leg is linked already. The recording then gets its own
// ID, if it has one. IDs of activities outside the recording stay where they
// are and are returned.
func (db *DB) FreeLegStravaIDs(ctx context.Context, userID, recordingID string, ownID int64, legs map[int64]string) (taken []int64, err error) {
	ids, hashes := make([]int64, 0, len(legs)), make([]string, 0, len(legs))
	for id, hash := range legs {
		ids, hashes = append(ids, id), append(hashes, hash)
	}
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockRecordingTx(ctx, tx, userID, recordingID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE activities a SET strava_activity_id = CASE WHEN a.id = $2 AND NOT EXISTS (
			    SELECT 1 FROM activities o WHERE o.user_id = $1 AND o.strava_activity_id = $5) THEN NULLIF($5::bigint, 0) END
			FROM unnest($3::bigint[], $4::text[]) leg(id, hash)
			WHERE a.user_id = $1 AND (a.id = $2 OR a.parent_id = $2) AND a.strava_activity_id = leg.id
			  AND NOT EXISTS (SELECT 1 FROM activities l WHERE l.user_id = $1 AND l.parent_id = $2 AND l.file_hash = leg.hash
			      AND l.strava_activity_id IS NOT NULL)`, userID, recordingID, ids, hashes, ownID); err != nil {
			return fmt.Errorf("move strava IDs to legs: %w", err)
		}
		rows, err := tx.Query(ctx, `
			SELECT strava_activity_id FROM activities
			WHERE user_id = $1 AND strava_activity_id = ANY($3) AND id <> $2 AND parent_id IS DISTINCT FROM $2`, userID, recordingID, ids)
		if err != nil {
			return err
		}
		taken, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	})
	return taken, err
}

// SetRecordingCommute marks a recording all legs of which are commutes. Once
// its import has finished, the flag is a choice of its own.
func (db *DB) SetRecordingCommute(ctx context.Context, userID, recordingID string) error {
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// The flag also assigns its system tag.
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE activities SET is_commute = true
			WHERE user_id = $1 AND id = $2 AND import_pending_hash IS NOT NULL AND NOT is_commute`, userID, recordingID)
		return err
	})
	if err != nil {
		return fmt.Errorf("set commute flag of recording: %w", err)
	}
	return nil
}

// FillImportedLegTitle names a leg that has no title.
func (db *DB) FillImportedLegTitle(ctx context.Context, userID, legID, title string) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE activities SET title = $3
		WHERE user_id = $1 AND id = $2 AND parent_id IS NOT NULL AND COALESCE(title, '') = '' AND NOT COALESCE(title_is_manual, false)`, userID, legID, title)
	if err != nil {
		return false, fmt.Errorf("fill title of leg: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// BeginMultisportReplacement records the incoming file and all outstanding
// legs together. Until ReplaceMultisportOriginal swaps the original, legs
// keep their current hash so the shared file still resolves by session index.
// A trimmed or split leg keeps its recording, so the replacement fails.
func (db *DB) BeginMultisportReplacement(ctx context.Context, parent *model.Activity, hash string, oldHashes []string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockRecordingTx(ctx, tx, parent.UserID, parent.ID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE activities SET import_pending_hash = $4, rule_unavailable_sources = $5
			WHERE user_id = $1 AND id = $2 AND file_hash = $3 AND import_pending_hash IS NULL`,
			parent.UserID, parent.ID, parent.FileHash, hash, ImportRuleSources())
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("multisport recording changed before replacement")
		}
		tag, err = tx.Exec(ctx, `
			UPDATE activities SET import_pending_hash = file_hash, rule_unavailable_sources = $4
			WHERE user_id = $1 AND parent_id = $2 AND file_hash = ANY($3) AND import_pending_hash IS NULL
				AND NOT `+WindowEditedSQL("activities.id"),
			parent.UserID, parent.ID, oldHashes, ImportRuleSources())
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(oldHashes)) {
			return fmt.Errorf("multisport legs changed before replacement")
		}
		return nil
	})
}

// ReplaceMultisportOriginal changes the parent original and its derived
// session identities together. A concurrent change to any leg aborts the swap.
func (db *DB) ReplaceMultisportOriginal(ctx context.Context, parent *model.Activity, fileHash, fileID, format, filename string, oldHashes, newHashes []string) error {
	if parent.FileHash == nil {
		return fmt.Errorf("multisport recording changed during replacement")
	}
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockRecordingTx(ctx, tx, parent.UserID, parent.ID); err != nil {
			return err
		}
		var content *string
		if parent.ImportPendingHash != nil && fileID != "" {
			content = &fileHash
		}
		linked, err := LinkActivityOriginalFileTx(ctx, tx, ActivityOriginalLink{
			RequireActiveContent:  content,
			UserID:                parent.UserID,
			ActivityID:            parent.ID,
			FileID:                fileID,
			Format:                format,
			Filename:              filename,
			OverwriteFileIdentity: true,
			FileHash:              &fileHash,
			RequireFileHash:       parent.FileHash,
			RequireMultisport:     true,
		})
		if err != nil {
			return err
		}
		if !linked {
			return fmt.Errorf("multisport recording changed during replacement")
		}
		tag, err := tx.Exec(ctx, `
			UPDATE activities a SET file_hash = h.new_hash
			FROM unnest($3::text[], $4::text[]) h(old_hash, new_hash)
			WHERE a.user_id = $1 AND a.parent_id = $2 AND a.file_hash = h.old_hash`,
			parent.UserID, parent.ID, oldHashes, newHashes)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(oldHashes)) {
			return fmt.Errorf("multisport legs changed during replacement")
		}
		return nil
	})
}

// InsertActivityWithParent inserts an activity and links it to a multisport parent.
// Mirrors InsertActivity but adds parent_id to the INSERT.
func (db *DB) InsertActivityWithParent(ctx context.Context, userID string, data *model.ActivityData, parentID string) (*model.Activity, error) {
	return insertActivityWithParent(ctx, db.Pool, userID, data, parentID)
}

// InsertActivityWithParentTx is InsertActivityWithParent in the transaction of
// the caller.
func (db *DB) InsertActivityWithParentTx(ctx context.Context, tx pgx.Tx, userID string, data *model.ActivityData, parentID string) (*model.Activity, error) {
	return insertActivityWithParent(ctx, tx, userID, data, parentID)
}

func insertActivityWithParent(ctx context.Context, q rowQuerier, userID string, data *model.ActivityData, parentID string) (*model.Activity, error) {
	var id string
	var createdAt, updatedAt time.Time
	var isElectric bool

	// Re-use the same column set as InsertActivity, adding parent_id.
	err := q.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO activities (
			user_id, file_hash, sport_type, sub_type,
			parsed_sport_type, parsed_sub_type,
			fit_sport_id, fit_sub_sport_id,
			started_at, ended_at, elapsed_time_s, moving_time_s,
			distance_m, elevation_gain_m, elevation_loss_m,
			max_elevation_m, min_elevation_m,
			avg_speed_ms, max_speed_ms,
			%s,
			parent_id,
			visibility,
			sport_conflict_pending,
			-- FIT SDK new fields below
			workout_id,
			total_cycles, total_work_j, total_fat_calories, metabolic_calories, total_moving_time_s,
			swim_stroke, pool_length_m, pool_length_unit,
			num_lengths, num_active_lengths, avg_stroke_count, avg_stroke_distance_m,
			stroke_count, zone_count,
			avg_fractional_cadence, max_fractional_cadence, total_fractional_cycles,
			avg_vertical_oscillation_mm, avg_stance_time_ms, avg_stance_time_pct,
			avg_stance_time_balance_pct, avg_step_length_mm, avg_vertical_ratio_pct,
			avg_grade_pct, avg_pos_grade_pct, avg_neg_grade_pct, max_pos_grade_pct, max_neg_grade_pct,
			avg_pos_vertical_speed_ms, avg_neg_vertical_speed_ms,
			max_pos_vertical_speed_ms, max_neg_vertical_speed_ms, avg_vam_ms,
			avg_altitude_m, total_fractional_ascent_m, total_fractional_descent_m,
			avg_left_torque_effectiveness_pct, avg_right_torque_effectiveness_pct,
			avg_left_pedal_smoothness_pct, avg_right_pedal_smoothness_pct,
			avg_combined_pedal_smoothness_pct,
			avg_left_pco_mm, avg_right_pco_mm,
			avg_left_power_phase_start_deg, avg_left_power_phase_end_deg,
			avg_left_power_phase_peak_start_deg, avg_left_power_phase_peak_end_deg,
			avg_right_power_phase_start_deg, avg_right_power_phase_end_deg,
			avg_right_power_phase_peak_start_deg, avg_right_power_phase_peak_end_deg,
			avg_power_position_w, max_power_position_w,
			avg_cadence_position, max_cadence_position,
			time_standing_s, stand_count,
			avg_lev_motor_power_w, max_lev_motor_power_w, lev_battery_consumption_pct,
			total_grit, total_flow, avg_grit, avg_flow,
			jump_count,
			max_ball_speed_ms, avg_ball_speed_ms, player_score, opponent_score, opponent_name,
			avg_total_hemoglobin_conc, min_total_hemoglobin_conc, max_total_hemoglobin_conc,
			avg_saturated_hemoglobin_pct, min_saturated_hemoglobin_pct, max_saturated_hemoglobin_pct,
			avg_depth_m, max_depth_m, surface_interval_s, dive_number,
			start_cns_pct, end_cns_pct, start_n2_pct, end_n2_pct, o2_toxicity_otu,
			max_respiration_rate, min_respiration_rate, sdrr_hrv_ms,
			min_core_temperature_c, max_core_temperature_c,
			avg_lap_time_s, best_lap_index, num_laps, first_lap_index,
			intensity_factor, left_right_balance, sport_profile_name, sport_index,
			nec_lat, nec_lng, swc_lat, swc_lng, import_pending_hash, rule_unavailable_sources, timer_time_s, is_commute, description
		) VALUES (
			-- Core ($1-$4, parsed reuses $3/$4)
			$1, $2, $3, $4,
			$3, $4,
			-- FIT Sport IDs ($5-$6)
			$5, $6,
			-- Time ($7-$10)
			$7, $8, $9, $10,
			-- Distance / Elevation ($11-$15)
			$11, $12, $13,
			$14, $15,
			-- Speed ($16-$17)
			$16, $17,
			-- Heart Rate ($18-$19)
			$18, $19,
			-- Power ($20-$22)
			$20, $21, $22,
			-- Cadence / Temperature ($23-$24)
			$23, $24,
			-- TSS / TRIMP / Flags ($25-$29)
			$25, $26, $27, $28, $29,
			-- Virtual / counting flags ($30-$32)
			$30, $31, $32,
			-- Start/End Location ($33-$36)
			CASE WHEN ($33::float8 != 0 OR $34::float8 != 0) THEN ST_SetSRID(ST_MakePoint($34::float8, $33::float8), 4326) ELSE NULL END,
			CASE WHEN ($35::float8 != 0 OR $36::float8 != 0) THEN ST_SetSRID(ST_MakePoint($36::float8, $35::float8), 4326) ELSE NULL END,
			-- File / Source ($37-$40)
			$37, $38,
			$39, $40,
			-- Parent ID ($41)
			$41,
			-- Visibility / Conflict ($42-$43)
			$42,
			$43,
			-- FIT SDK: Workout ($44)
			$44,
			-- FIT SDK: Cycles/Work/Calories ($45-$49)
			$45, $46, $47, $48, $49,
			-- FIT SDK: Swimming ($50-$58)
			$50, $51, $52,
			$53, $54, $55, $56,
			$57, $58,
			-- FIT SDK: Fractional Cadence ($59-$61)
			$59, $60, $61,
			-- FIT SDK: Running Dynamics ($62-$67)
			$62, $63, $64,
			$65, $66, $67,
			-- FIT SDK: Grade ($68-$72)
			$68, $69, $70, $71, $72,
			-- FIT SDK: Vertical Speed ($73-$77)
			$73, $74,
			$75, $76, $77,
			-- FIT SDK: Altitude / Fractional ($78-$80)
			$78, $79, $80,
			-- FIT SDK: Pedal Torque/Smoothness ($81-$85)
			$81, $82,
			$83, $84,
			$85,
			-- FIT SDK: PCO ($86-$87)
			$86, $87,
			-- FIT SDK: Power Phase Left ($88-$91)
			$88, $89,
			$90, $91,
			-- FIT SDK: Power Phase Right ($92-$95)
			$92, $93,
			$94, $95,
			-- FIT SDK: Power/Cadence Position ($96-$99)
			$96, $97,
			$98, $99,
			-- FIT SDK: Standing ($100-$101)
			$100, $101,
			-- FIT SDK: LEV/E-Bike ($102-$104)
			$102, $103, $104,
			-- FIT SDK: Grit/Flow ($105-$109)
			$105, $106, $107, $108,
			$109,
			-- FIT SDK: Ball Sports ($110-$114)
			$110, $111, $112, $113, $114,
			-- FIT SDK: Hemoglobin ($115-$120)
			$115, $116, $117,
			$118, $119, $120,
			-- FIT SDK: Diving ($121-$129)
			$121, $122, $123, $124,
			$125, $126, $127, $128, $129,
			-- FIT SDK: Respiration/HRV/Core ($130-$134)
			$130, $131, $132,
			$133, $134,
			-- FIT SDK: Lap Stats ($135-$138)
			$135, $136, $137, $138,
			-- FIT SDK: Intensity/Balance/Profile ($139-$142)
			$139, $140, $141, $142,
			-- Bounding Box ($143-$146)
			$143, $144, $145, $146, $147, $148, $149, $150, $151
		)
		RETURNING id, is_electric, created_at, updated_at`, recordingMetricAndSourceColumns),
		recordingInsertArgs(userID, data,
			parentID,                             // $41
			visibilityOrDefault(data.Visibility), // $42
			data.SportConflictPending,            // $43
			// FIT SDK new fields
			data.WorkoutID,                                                                                          // $44
			data.TotalCycles, data.TotalWorkJ, data.TotalFatCalories, data.MetabolicCalories, data.TotalMovingTimeS, // $45-$49
			data.SwimStroke, data.PoolLengthM, data.PoolLengthUnit, // $50-$52
			data.NumLengths, data.NumActiveLengths, data.AvgStrokeCount, data.AvgStrokeDistanceM, // $53-$56
			data.StrokeCount, data.ZoneCount, // $57-$58
			data.AvgFractionalCadence, data.MaxFractionalCadence, data.TotalFractionalCycles, // $59-$61
			data.AvgVerticalOscillationMm, data.AvgStanceTimeMs, data.AvgStanceTimePct, // $62-$64
			data.AvgStanceTimeBalancePct, data.AvgStepLengthMm, data.AvgVerticalRatioPct, // $65-$67
			data.AvgGradePct, data.AvgPosGradePct, data.AvgNegGradePct, data.MaxPosGradePct, data.MaxNegGradePct, // $68-$72
			data.AvgPosVerticalSpeedMs, data.AvgNegVerticalSpeedMs, // $73-$74
			data.MaxPosVerticalSpeedMs, data.MaxNegVerticalSpeedMs, data.AvgVamMs, // $75-$77
			data.AvgAltitudeM, data.TotalFractionalAscentM, data.TotalFractionalDescentM, // $78-$80
			data.AvgLeftTorqueEffectivenessPct, data.AvgRightTorqueEffectivenessPct, // $81-$82
			data.AvgLeftPedalSmoothnessPct, data.AvgRightPedalSmoothnessPct, // $83-$84
			data.AvgCombinedPedalSmoothnessPct,    // $85
			data.AvgLeftPcoMm, data.AvgRightPcoMm, // $86-$87
			data.AvgLeftPowerPhaseStartDeg, data.AvgLeftPowerPhaseEndDeg, // $88-$89
			data.AvgLeftPowerPhasePeakStartDeg, data.AvgLeftPowerPhasePeakEndDeg, // $90-$91
			data.AvgRightPowerPhaseStartDeg, data.AvgRightPowerPhaseEndDeg, // $92-$93
			data.AvgRightPowerPhasePeakStartDeg, data.AvgRightPowerPhasePeakEndDeg, // $94-$95
			data.AvgPowerPositionW, data.MaxPowerPositionW, // $96-$97
			data.AvgCadencePosition, data.MaxCadencePosition, // $98-$99
			data.TimeStandingS, data.StandCount, // $100-$101
			data.AvgLevMotorPowerW, data.MaxLevMotorPowerW, data.LevBatteryConsumptionPct, // $102-$104
			data.TotalGrit, data.TotalFlow, data.AvgGrit, data.AvgFlow, // $105-$108
			data.JumpCount,                                                                                    // $109
			data.MaxBallSpeedMs, data.AvgBallSpeedMs, data.PlayerScore, data.OpponentScore, data.OpponentName, // $110-$114
			data.AvgTotalHemoglobinConc, data.MinTotalHemoglobinConc, data.MaxTotalHemoglobinConc, // $115-$117
			data.AvgSaturatedHemoglobinPct, data.MinSaturatedHemoglobinPct, data.MaxSaturatedHemoglobinPct, // $118-$120
			data.AvgDepthM, data.MaxDepthM, data.SurfaceIntervalS, data.DiveNumber, // $121-$124
			data.StartCnsPct, data.EndCnsPct, data.StartN2Pct, data.EndN2Pct, data.O2ToxicityOtu, // $125-$129
			data.MaxRespirationRate, data.MinRespirationRate, data.SdrrHrvMs, // $130-$132
			data.MinCoreTemperatureC, data.MaxCoreTemperatureC, // $133-$134
			data.AvgLapTimeS, data.BestLapIndex, data.NumLaps, data.FirstLapIndex, // $135-$138
			data.IntensityFactor, data.LeftRightBalance, data.SportProfileName, data.SportIndex, // $139-$142
			data.NecLat, data.NecLng, data.SwcLat, data.SwcLng, nilIfEmpty(data.ImportPendingHash), initialRuleSources(data.ImportPendingHash), // $143-$148
			data.TimerTimeS, data.IsCommute, nilIfEmpty(data.Description), // $149-$151
		)...,
	).Scan(&id, &isElectric, &createdAt, &updatedAt)
	if err != nil {
		return nil, fmt.Errorf("insert activity with parent: %w", err)
	}
	if err := persistActivitySessionMetrics(ctx, q, id, data); err != nil {
		return nil, err
	}

	act := &model.Activity{
		ID:                   id,
		UserID:               userID,
		SportType:            data.SportType,
		SubType:              ptrString(data.SubType),
		Source:               ptrString(data.Source),
		SourceDevice:         ptrString(data.SourceDevice),
		IsElectric:           isElectric,
		IsVirtual:            data.IsVirtual,
		IsCommute:            data.IsCommute,
		Description:          ptrString(data.Description),
		Counting:             model.LegacyCounting(false, data.IsVirtual),
		IsIndoor:             data.IsIndoor,
		HasGPS:               data.HasGPS,
		NeedsClassification:  data.SportType == "unknown",
		OriginalFilename:     ptrString(data.OriginalName),
		Visibility:           visibilityOrDefault(data.Visibility),
		EnrichmentStatus:     "pending",
		ParentID:             &parentID,
		SportConflictPending: data.SportConflictPending,
	}
	setActivitySessionMetricFields(act, data)
	return act, nil
}

// GetChildActivities returns all child activities for a given parent ID.
func (db *DB) GetChildActivities(ctx context.Context, parentID string) ([]model.Activity, error) {
	return getChildActivities(ctx, db.Pool, parentID, "")
}

// An account ID selects the canonical request query. The legacy pool callers
// keep their parent-derived ownership check and existing settings resolution.
func getChildActivities(ctx context.Context, q dbQueryer, parentID, accountID string) ([]model.Activity, error) {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	activitiesTable := "activities"
	ownerPredicate := "a.user_id = (SELECT user_id FROM activities WHERE id = $1)"
	args := []any{parentID}
	if accountID != "" {
		activityTitleSQL = activitytitle.DisplayTitleSQLWithPublicSettings("a")
		activitiesTable = "public.activities"
		ownerPredicate = "a.user_id = $2"
		args = append(args, accountID)
	}
	rows, err := q.Query(ctx, `
		SELECT a.id, a.user_id, a.sport_type, a.sub_type, a.title, NULLIF(`+activityTitleSQL+`, ''), a.title_auto, COALESCE(a.title_is_manual, false), a.started_at, a.ended_at,
		       a.elapsed_time_s, a.timer_time_s, a.moving_time_s, a.distance_m, a.elevation_gain_m,
		       a.elevation_loss_m, a.avg_heart_rate, a.avg_power_w, a.parent_id,
		       a.is_indoor, a.is_electric, a.is_virtual, a.is_commute, `+countingFlagsSQL("a")+`, `+inheritedCountingSQL+`, a.has_gps, a.enrichment_status, a.visibility,
		       COALESCE(a.tags, '{}'),
		       a.file_hash, a.import_pending_hash, a.file_id, a.original_filename, a.original_file_format,
		       a.strava_activity_id, COALESCE(a.sport_type_is_manual, false), COALESCE(a.sport_conflict_pending, false)
		FROM `+activitiesTable+` a
		WHERE a.parent_id = $1 AND `+ownerPredicate+`
		ORDER BY a.started_at`, args...)
	if err != nil {
		return nil, fmt.Errorf("get child activities: %w", err)
	}
	defer rows.Close()

	var activities []model.Activity
	for rows.Next() {
		var a model.Activity
		var flags countingFlags
		var inherited []countingSource
		if err := rows.Scan(
			&a.ID, &a.UserID, &a.SportType, &a.SubType, &a.Title, &a.DisplayTitle, &a.TitleAuto, &a.TitleIsManual, &a.StartedAt, &a.EndedAt,
			&a.ElapsedTimeS, &a.TimerTimeS, &a.MovingTimeS, &a.DistanceM, &a.ElevationGainM,
			&a.ElevationLossM, &a.AvgHeartRate, &a.AvgPowerW, &a.ParentID,
			&a.IsIndoor, &a.IsElectric, &a.IsVirtual, &a.IsCommute, &flags, &inherited, &a.HasGPS, &a.EnrichmentStatus, &a.Visibility,
			&a.Tags,
			&a.FileHash, &a.ImportPendingHash, &a.FileID, &a.OriginalFilename, &a.OriginalFileFormat,
			&a.StravaActivityID, &a.SportTypeIsManual, &a.SportConflictPending,
		); err != nil {
			return nil, fmt.Errorf("scan child activity: %w", err)
		}
		flags.apply(&a)
		applyCountingSources(&a, inherited)
		if a.Tags == nil {
			a.Tags = []string{}
		}
		activities = append(activities, a)
	}
	return activities, rows.Err()
}

// GetActivitiesByIDs loads multiple activities and verifies ownership via user_id.
func (db *DB) GetActivitiesByIDs(ctx context.Context, userID string, ids []string) ([]model.Activity, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, user_id, sport_type, title, started_at, ended_at,
		        elapsed_time_s, timer_time_s, moving_time_s, distance_m, elevation_gain_m, parent_id
		 FROM activities
		 WHERE id = ANY($1::uuid[]) AND user_id = $2`,
		ids, userID)
	if err != nil {
		return nil, fmt.Errorf("get activities by ids: %w", err)
	}
	defer rows.Close()
	var result []model.Activity
	for rows.Next() {
		var a model.Activity
		if err := rows.Scan(
			&a.ID, &a.UserID, &a.SportType, &a.Title, &a.StartedAt, &a.EndedAt,
			&a.ElapsedTimeS, &a.TimerTimeS, &a.MovingTimeS, &a.DistanceM, &a.ElevationGainM, &a.ParentID,
		); err != nil {
			return nil, fmt.Errorf("scan activity: %w", err)
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

// beginMultisportGroupTx takes the importer's per-user decision lock before
// any row locks. Contention rolls back the transaction and releases the pool
// slot before retrying, so even a one-connection pool can make progress.
func (db *DB) beginMultisportGroupTx(ctx context.Context, userID string) (pgx.Tx, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	backoff := 10 * time.Millisecond
	for {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		var acquired bool
		err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(
			hashtextextended('activity_postprocess:!multisport:' || $1, 0))`, userID).Scan(&acquired)
		if err == nil && acquired {
			return tx, nil
		}
		rollbackCtx, rollbackCancel := context.WithTimeout(context.Background(), 5*time.Second)
		rollbackErr := tx.Rollback(rollbackCtx)
		rollbackCancel()
		if err != nil {
			return nil, err
		}
		if rollbackErr != nil {
			return nil, rollbackErr
		}
		timer := time.NewTimer(backoff + time.Duration(rand.Int64N(int64(backoff/2))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, 100*time.Millisecond)
	}
}

// ErrActivityAlreadyGrouped means a selected activity already has a parent.
var ErrActivityAlreadyGrouped = errors.New("one or more activities already belong to a group")

// ErrActivityInRecordingGroup means a selected activity is one of several
// recordings of the same outing. See ErrMultisportLeg for the other direction.
var ErrActivityInRecordingGroup = errors.New("one or more activities are part of a recording group")

// ErrActivityHasLegs means a selected activity is a multisport activity
// itself. Its legs would have two activities above them, but every reader
// looks for one.
var ErrActivityHasLegs = errors.New("one or more activities already consist of several parts")

// CreateMultisportGroup commits the parent, owned child links and aggregated
// metrics together. The locked selection must still contain every requested ID.
func (db *DB) CreateMultisportGroup(ctx context.Context, parent *model.Activity, activityIDs []string) error {
	tx, err := db.beginMultisportGroupTx(ctx, parent.UserID)
	if err != nil {
		return err
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	dissolved, err := prepareMultisportLegsTx(ctx, tx, parent, activityIDs)
	if err != nil {
		return err
	}
	var hasLegs bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM activities a WHERE a.id = ANY($1::uuid[]) AND `+multisportParentSQL+`)`, activityIDs).Scan(&hasLegs); err != nil {
		return err
	}
	if hasLegs {
		return ErrActivityHasLegs
	}
	if err := insertMultisportParent(ctx, tx, parent); err != nil {
		return err
	}
	// The sums count the parent. It takes an exclusion that all legs have:
	// what did not count before must not count as part of a whole.
	var flags countingFlags
	if err := tx.QueryRow(ctx, parentCountingSQL, parent.ID, activityIDs, parent.UserID).Scan(&flags); err != nil {
		return err
	}
	flags.apply(parent)
	tag, err := tx.Exec(ctx, `UPDATE activities SET parent_id = $1
		WHERE id = ANY($2::uuid[]) AND user_id = $3`, parent.ID, activityIDs, parent.UserID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(activityIDs)) {
		return pgx.ErrNoRows
	}
	if _, err := aggregateParentMetrics(ctx, tx, parent.ID); err != nil {
		return err
	}
	if err := FinishGroupSportTx(ctx, tx, parent.UserID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if dissolved {
		db.StartQueuedRecompute(ctx, parent.UserID)
	} else {
		db.StartCountingRefresh(ctx, parent.UserID)
	}
	return nil
}

var (
	ErrUnmergedRecordings = errors.New("release the remaining recordings before creating a multisport activity")
	ErrSeparateFusions    = errors.New("the recording group contains independent merges")
)

// The multisport decision lock precedes the fusion lock. Discover groups
// before taking any activity locks, then lock all members and standalone
// legs in one pass. A concurrent import may not have taken the fusion lock.
func prepareMultisportLegsTx(ctx context.Context, tx pgx.Tx, parent *model.Activity, ids []string) (bool, error) {
	userID := parent.UserID
	if err := requireFusionLockTx(ctx, tx, userID); err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT m.group_id::text FROM recording_group_members m
		JOIN activities a ON a.id=m.activity_id AND a.user_id=$1
		WHERE m.activity_id=ANY($2::uuid[]) ORDER BY 1`, userID, ids)
	if err != nil {
		return false, err
	}
	groups, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	if err := lockSeparatingGroupsTx(ctx, tx, userID, groups); err != nil {
		return false, err
	}
	members, err := lockCurrentMembersTx(ctx, tx, userID, groups, ids)
	if errors.Is(err, ErrActivityNotFound) {
		return false, pgx.ErrNoRows
	}
	if err != nil {
		return false, err
	}
	rows, err = tx.Query(ctx, `SELECT a.id::text, a.started_at, a.parent_id, COALESCE(m.group_id::text,'')
		FROM activities a LEFT JOIN recording_group_members m ON m.activity_id=a.id
		WHERE a.id=ANY($1::uuid[]) AND a.user_id=$2 ORDER BY a.started_at,a.id`, ids, userID)
	if err != nil {
		return false, err
	}
	type groupChild struct {
		ID       string
		Start    time.Time
		ParentID *string
		Group    string
	}
	legs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[groupChild])
	if err != nil {
		return false, err
	}
	if len(legs) < 2 || len(legs) != len(ids) {
		return false, pgx.ErrNoRows
	}
	parent.StartedAt = legs[0].Start
	fusions, err := loadRecordingFusions(ctx, tx, userID, append(slices.Clone(members.ids), ids...))
	if err != nil {
		return false, err
	}
	selected := make(map[string]string)
	for _, leg := range legs {
		if members.origin[leg.ID] != leg.Group {
			return false, ErrFusionOperationInProgress
		}
		if len(fusions.parents[leg.ID]) > 0 {
			return false, ErrFusionSource
		}
		if leg.ParentID != nil {
			return false, ErrActivityAlreadyGrouped
		}
		if leg.Group != "" {
			selected[leg.Group] = leg.ID
		}
	}
	return len(groups) > 0, dissolveLegGroupsTx(ctx, tx, userID, groups, members, selected, fusions)
}

func dissolveLegGroupsTx(ctx context.Context, tx pgx.Tx, userID string, groups []string, members confirmedMembers, selected map[string]string, fusions recordingFusions) error {
	for _, group := range groups {
		result, ok := selected[group]
		if !ok {
			return ErrFusionOperationInProgress
		}
		var groupIDs []string
		for _, id := range members.ids {
			if members.origin[id] == group {
				groupIDs = append(groupIDs, id)
			}
		}
		if err := fusions.checkMultisportResult(result, groupIDs); err != nil {
			return err
		}
		if err := removeRecordingsTx(ctx, tx, userID, group, groupIDs, nil); err != nil {
			return err
		}
	}
	return nil
}

// detachMultisportLegs clears the link of all legs of the given activities. The
// legs keep the exclusions they had through their parent: what did not count
// before must not count afterwards. The heatmap exclusion of a virtual parent is
// not handed over, as in skadia_activity_recordings: it comes with the flag, and
// each virtual leg has its own. Sources of a fusion are no legs; their link goes
// with the deleted result. The caller has locked the parents.
func detachMultisportLegs(ctx context.Context, q Querier, userID string, parentIDs []string) ([]string, error) {
	rows, err := q.Query(ctx, `
		UPDATE activities a
		SET parent_id = NULL,
		    `+detachedCountingSQL+`
		FROM activities parent
		WHERE parent.id = a.parent_id AND parent.user_id = a.user_id
		  AND a.user_id = $1 AND a.parent_id = ANY($2::uuid[])
		  AND `+multisportParentIDSQL+` IS NOT NULL
		RETURNING a.id::text`, userID, parentIDs)
	if err != nil {
		return nil, fmt.Errorf("detach multisport legs: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("detach multisport legs: %w", err)
	}
	return ids, nil
}

// AggregateParentMetrics serializes parent refreshes. The child totals,
// windows and timer transitions below all come from one statement snapshot.
// It reports false and changes nothing for an activity without legs, such as
// a manual multisport entry: its totals are its own.
func (db *DB) AggregateParentMetrics(ctx context.Context, parentID string) (aggregated bool, err error) {
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		aggregated, err = aggregateParentMetrics(ctx, tx, parentID)
		return err
	}); err != nil || !aggregated {
		return false, err
	}
	return true, db.refreshGearUsageForActivity(ctx, parentID)
}

// CompleteParentMetrics aggregates a multisport parent that lacks a value or
// the time zone one of its legs has, as in rows of older versions. A complete
// parent keeps what it has.
func (db *DB) CompleteParentMetrics(ctx context.Context, parentID string) error {
	var incomplete bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activities a JOIN activities parent ON parent.id = a.parent_id AND parent.user_id = a.user_id
			WHERE a.parent_id = $1 AND `+multisportParentIDSQL+` IS NOT NULL
			  AND ((COALESCE(parent.timezone, '') = '' AND a.timezone <> '')
			       OR (parent.distance_m IS NULL AND a.distance_m IS NOT NULL)
			       OR (parent.elapsed_time_s IS NULL AND a.elapsed_time_s IS NOT NULL)
			       OR (parent.timer_time_s IS NULL AND a.timer_time_s IS NOT NULL)
			       OR (parent.moving_time_s IS NULL AND a.moving_time_s IS NOT NULL)))`, parentID).Scan(&incomplete); err != nil {
		return fmt.Errorf("check parent metrics: %w", err)
	}
	if !incomplete {
		return nil
	}
	_, err := db.AggregateParentMetrics(ctx, parentID)
	return err
}

// CorrectMixedMultisportFlagsTx applies the rule of aggregateParentMetrics to
// the multisport activities of the given legs: with a leg that is not virtual,
// neither is the whole, and the heatmap exclusion that came with the flag goes.
// It serves data from before one virtual leg was no longer enough.
func CorrectMixedMultisportFlagsTx(ctx context.Context, tx pgx.Tx, legIDs []string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE activities parent SET is_virtual = false, exclude_from_heatmap = false
		WHERE parent.is_virtual AND parent.id IN (
			SELECT `+multisportParentIDSQL+`::uuid FROM activities a
			WHERE a.id = ANY($1::uuid[]) AND a.user_id = parent.user_id AND NOT a.is_virtual)`, legIDs); err != nil {
		return fmt.Errorf("correct virtual multisport activities: %w", err)
	}
	return nil
}

// aggregateParentMetrics writes the parent's totals from its legs and reports
// whether it has any. The parent is virtual only if all legs are. Once a leg is
// real, the parent's heatmap exclusion is lifted, as it came with the flag.
func aggregateParentMetrics(ctx context.Context, tx pgx.Tx, parentID string) (bool, error) {
	var userID string
	if err := tx.QueryRow(ctx, `SELECT user_id FROM activities WHERE id=$1 FOR NO KEY UPDATE`, parentID).Scan(&userID); err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, `
  SELECT a.started_at, `+activitytime.StoredEndSQL+`,
         a.timer_time_s, a.moving_time_s, e.at, e.types,
         SUM(a.distance_m) OVER (), SUM(a.elevation_gain_m) OVER (),
         SUM(a.elevation_loss_m) OVER (), SUM(a.total_calories) OVER (),
         COALESCE(BOOL_AND(a.is_indoor) OVER (),false),
         COALESCE(BOOL_OR(a.is_electric) OVER (),false),
         COALESCE(BOOL_AND(a.is_virtual) OVER (),false),
         COALESCE(BOOL_OR(a.has_gps) OVER (),false)
  FROM activities a
  LEFT JOIN LATERAL (
    SELECT array_agg(timestamp ORDER BY timestamp,event_type DESC) AS at,
           array_agg(event_type ORDER BY timestamp,event_type DESC) AS types
    FROM activity_events WHERE activity_id=a.id AND event=$3
  ) e ON true
  WHERE a.parent_id=$1 AND a.user_id=$2
    AND NOT EXISTS (SELECT FROM activity_fusion_memberships m
      WHERE m.merged_id=a.parent_id AND m.source_id=a.id AND m.user_id=a.user_id)`, parentID, userID, valueCheckEventTimer)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var windows []activitytime.Source
	var movement []activitytime.Movement
	var distance, gain, loss *float64
	var calories *int
	var indoor, electric, virtual, gps bool
	for rows.Next() {
		var s activitytime.Source
		var moving *int
		var times []time.Time
		var types []int16
		if err := rows.Scan(&s.Start, &s.End, &s.Timer, &moving, &times, &types, &distance, &gain, &loss, &calories, &indoor, &electric, &virtual, &gps); err != nil {
			return false, err
		}
		for i, t := range times {
			s.Events = append(s.Events, model.EventRecord{Timestamp: t, EventType: types[i]})
		}
		windows = append(windows, s)
		if moving != nil {
			movement = append(movement, activitytime.Movement{Start: s.Start, End: s.End, Seconds: *moving})
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(windows) == 0 {
		return false, nil
	}
	window, _ := activitytime.Combine(windows)
	var moving *int
	if len(movement) > 0 {
		moving = new(activitytime.Moving(movement))
	}
	zones, err := zonesOfLegs(ctx, tx, userID, []string{parentID}, nil, nil)
	if err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `
  UPDATE activities SET started_at=COALESCE($2,started_at),ended_at=$3,
   elapsed_time_s=$4,timer_time_s=$5,moving_time_s=$6,
   distance_m=$7,elevation_gain_m=$8,elevation_loss_m=$9,total_calories=$10,
   is_indoor=$11,is_electric=$12,is_virtual=$13,has_gps=$14,timezone=COALESCE(NULLIF($16,''),timezone),
   exclude_from_heatmap=`+HeatmapExclusionSQL("", "$13::boolean")+`
  WHERE id=$1 AND user_id=$15`, parentID, nilIfZeroTime(window.Start), nilIfZeroTime(window.End),
		window.Elapsed(), window.Timer, moving, distance, gain, loss, calories, indoor, electric, virtual, gps, userID, zones[parentID])
	return err == nil, err
}

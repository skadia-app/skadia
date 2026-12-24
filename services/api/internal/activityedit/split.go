package activityedit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SplitRejection is a split point the activity's window or stream points do
// not allow. TooFewPoints: the point lies inside the window, but one of the
// parts would hold fewer than two stream points.
type SplitRejection struct {
	TooFewPoints bool
	msg          string
}

func (e *SplitRejection) Error() string { return e.msg }

// Split is one split: ActivityID keeps part 1, NewID becomes part 2. AtText
// is At as it is stored in the audit rows (the idempotency guard compares it).
// Timing is the recording the activity was cut from, nil if unknown.
type Split struct {
	ActivityID, UserID, NewID string
	At                        time.Time
	AtText                    string
	Timing                    *database.RecordingTiming
}

// splitParts are the stream points and window values of both parts.
type splitParts struct {
	part1, part2       []model.StreamPoint
	metrics1, metrics2 editor.WindowTotals
	window             editor.Window // of the activity before the split
	title              *string
	events             []model.EventRecord
}

// CheckSplitTx reports whether the activity can be split as s asks, without
// writing anything; the errors are those of SplitTx.
func CheckSplitTx(ctx context.Context, db *database.DB, tx pgx.Tx, s Split) error {
	_, err := prepareSplitTx(ctx, db, tx, s)
	return err
}

// prepareSplitTx validates the split against the activity's window and its
// stored points inside the caller's stream-lock transaction and returns the
// parts (*SplitRejection when the point is not allowed,
// database.ErrActivityNotFound when the activity is gone). The stored streams
// keep the whole recording (trims are logical), so both parts are cut from
// the activity's current window, resolved from its stored edits exactly as a
// reprocess replays them: a trimmed-off start or end stays off, an untrimmed
// side stays open.
func prepareSplitTx(ctx context.Context, db *database.DB, tx pgx.Tx, s Split) (splitParts, error) {
	var p splitParts
	act, err := loadEditActivityTx(ctx, tx, s.ActivityID)
	if err != nil {
		return p, err
	}
	if act.userID != s.UserID {
		return p, database.ErrActivityNotFound
	}
	p.title = act.title
	if !s.At.After(act.startedAt) {
		return p, &SplitRejection{msg: "split_at must be after activity start"}
	}
	if act.endedAt != nil && !s.At.Before(*act.endedAt) {
		return p, &SplitRejection{msg: "split_at must be before activity end"}
	}
	streams, err := db.GetStreamPointsTx(ctx, tx, s.ActivityID)
	if err != nil {
		return p, fmt.Errorf("load streams: %w", err)
	}
	current, _, err := database.ActivityEditWindow(ctx, tx, s.ActivityID, s.UserID)
	if err != nil {
		return p, fmt.Errorf("resolve current window: %w", err)
	}
	p.window = current
	basis, _, err := editBasisTx(ctx, tx, s.UserID, s.ActivityID, s.Timing)
	if err != nil {
		return p, err
	}
	current = current.Within(basis.Window)
	if (current.From != nil && !s.At.After(*current.From)) || (current.To != nil && !s.At.Before(*current.To)) {
		return p, &SplitRejection{msg: "split_at must be within the recording window"}
	}
	window1, window2 := editor.Window{From: current.From, To: &s.At}, editor.Window{From: &s.At, To: current.To}
	p.part1, p.part2 = window1.Filter(streams), window2.Filter(streams)
	// The parts keep the stored power: part 2 is stored as it is.
	filled := func(window editor.Window) []model.StreamPoint {
		points := slices.Clone(streams)
		window.FillPower(points, act.kind)
		return window.Filter(points)
	}
	if p.metrics1, err = windowTotals(streams, filled(window1), act.sportType, act.subType); err != nil {
		return p, &SplitRejection{TooFewPoints: true, msg: "split point too close to activity start (fewer than 2 stream points in part 1)"}
	}
	if p.metrics2, err = windowTotals(streams, filled(window2), act.sportType, act.subType); err != nil {
		return p, &SplitRejection{TooFewPoints: true, msg: "split point too close to activity end (fewer than 2 stream points in part 2)"}
	}
	p.events = basis.Events
	p.metrics1.ApplyTiming(window1, basis)
	p.metrics2.ApplyTiming(window2, basis)
	return p, nil
}

// SplitAlreadyAppliedTx reports whether a split at this point was recorded
// for the activity by the user (the request text or its UTC form).
func SplitAlreadyAppliedTx(ctx context.Context, tx pgx.Tx, s Split) (bool, error) {
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_edits
		WHERE activity_id = $1 AND user_id = $2 AND edit_type = 'split'
		  AND edit_data->>'split_at' IN ($3, $4)`,
		s.ActivityID, s.UserID, s.AtText, s.At.UTC().Format(time.RFC3339)).Scan(&n); err != nil {
		return false, fmt.Errorf("read split audit rows: %w", err)
	}
	return n > 0, nil
}

// SplitTx splits the activity inside the caller's stream-lock
// transaction, which holds the activity's post-process lock outside (lock
// order: see the package comment): part 1 keeps the activity (window and
// totals up to the split point), part 2 is created as s.NewID with a copy
// of the stored rows of its window, its track, the gear and no value
// decisions. If the activity does not count because another recording of its
// group does, part 2 joins that group. Both parts get their audit row and their totals
// (applyWindowTotals). The caller makes sure the stored altitude is not
// elevation model altitude.
func SplitTx(ctx context.Context, db *database.DB, tx pgx.Tx, s Split) (ch1, ch2 database.TotalsChange, err error) {
	p, err := prepareSplitTx(ctx, db, tx, s)
	if err != nil {
		return ch1, ch2, err
	}
	editData1, _ := json.Marshal(map[string]any{
		"split_at":        s.AtText,
		"new_activity_id": s.NewID,
		"part":            1,
	})
	part2 := map[string]any{
		"split_at":             s.AtText,
		"original_activity_id": s.ActivityID,
		"part":                 2,
		"part_end":             p.metrics2.EndedAt,
		"source_file_id":       "",
	}
	if s.Timing != nil {
		fileID := s.Timing.Identity.FileID
		if fileID == "" {
			fileID = s.Timing.Identity.ParentFileID
		}
		part2["source_file_id"] = fileID
		part2["source_hash"] = s.Timing.Identity.FileHash
		part2["source_activity_id"] = s.Timing.SourceID
		if s.Timing.SourceID == s.ActivityID && !s.Timing.Window.Start.IsZero() {
			if err := database.ReplaceTimerEventsTx(ctx, tx, s.ActivityID, p.events, time.Time{}, time.Time{}); err != nil {
				return ch1, ch2, err
			}
		}
	}
	editData2, _ := json.Marshal(part2)

	// Determine suffix for the new activity title.
	origTitle := "(Teil 2)"
	if p.title != nil && *p.title != "" {
		origTitle = *p.title + " (Teil 2)"
	}

	// Both parts, their streams, audit rows and totals commit together. The
	// part 2 stream copy is half of one activity's stream, which one
	// transaction holds without trouble. Part 1: window first, its audit
	// row and totals follow below once part 2 exists.
	if err := applyWindowColumns(ctx, tx, s.ActivityID, p.metrics1, true); err != nil {
		return ch1, ch2, fmt.Errorf("update part 1 window: %w", err)
	}

	// Create the new activity for part 2 by copying the original's
	// properties, including the check inputs that come from the recording
	// (flags, recording device and, below, its sensors), so both parts are
	// checked alike, and all settings that limit where and to whom it is
	// shown. The governed totals of the INSERT are its initial values;
	// applyWindowTotals stores them as file values below.
	_, err = tx.Exec(ctx, `
		INSERT INTO activities (
			id, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type, sport_type_is_manual, sport_conflict_pending,
			fit_sport_id, fit_sub_sport_id,
			title, description,
			is_indoor, is_electric, is_virtual, is_manual_entry,
			recording_device_id,
			visibility, hide_map, data_visibility, exclude_from_heatmap, exclude_from_stats,
			enrichment_status,
			source, source_device,
			original_filename, original_file_format,
			started_at, ended_at, elapsed_time_s, timer_time_s, moving_time_s,
			distance_m,
			avg_speed_ms, max_speed_ms,
			avg_heart_rate, max_heart_rate,
			avg_power_w, max_power_w,
			avg_cadence, avg_temperature_c,
			has_gps, start_location, end_location,
			has_edits, aerobic_decoupling, normalized_power_w
		)
		SELECT
			$2, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type, sport_type_is_manual, sport_conflict_pending,
			fit_sport_id, fit_sub_sport_id,
			$3, description,
			is_indoor, is_electric, is_virtual, is_manual_entry,
			recording_device_id,
			visibility, hide_map, data_visibility, exclude_from_heatmap, exclude_from_stats,
			'pending',
			source, source_device,
			original_filename, original_file_format,
			$4, $5, $6, $21, $7,
			$8::float8,
			CASE WHEN $8::float8 IS NOT NULL THEN $9::float8 END,
			CASE WHEN $8::float8 IS NOT NULL OR $10::float8 > 0 THEN $10::float8 END,
			$11, $12,
			$13, $14,
			$15, $16,
			false,
			CASE WHEN $17::float8 IS NULL THEN NULL
			     ELSE ST_SetSRID(ST_MakePoint($18::float8, $17::float8), 4326) END,
			CASE WHEN $19::float8 IS NULL THEN NULL
			     ELSE ST_SetSRID(ST_MakePoint($20::float8, $19::float8), 4326) END,
			true, $22, $23
		FROM activities WHERE id = $1`,
		s.ActivityID, s.NewID, origTitle,
		p.metrics2.StartedAt,
		p.metrics2.EndedAt,
		p.metrics2.ElapsedS,
		p.metrics2.MovingS,
		p.metrics2.DistanceM,
		p.metrics2.AvgSpeedMS,
		p.metrics2.MaxSpeedMS,
		p.metrics2.AvgHR, p.metrics2.MaxHR,
		p.metrics2.AvgPW, p.metrics2.MaxPW,
		p.metrics2.AvgCad, p.metrics2.AvgTemp,
		p.metrics2.StartLat, p.metrics2.StartLng,
		p.metrics2.EndLat, p.metrics2.EndLng, p.metrics2.TimerS, p.metrics2.AerobicDecoupling, p.metrics2.NormalizedPW,
	)
	if err != nil {
		return ch1, ch2, fmt.Errorf("create split activity: %w", err)
	}
	if err := database.CopySportQuestionTx(ctx, tx, s.UserID, s.ActivityID, s.NewID); err != nil {
		return ch1, ch2, err
	}

	// The second part starts at a different instant and needs its own
	// eligibility check. A missing source assignment needs no action.
	var gearID string
	err = tx.QueryRow(ctx, `SELECT gear_id FROM activity_gear_assignments
 WHERE user_id=$1 AND activity_id=$2 AND role_key='primary'`, s.UserID, s.ActivityID).Scan(&gearID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return ch1, ch2, fmt.Errorf("read split gear: %w", err)
	}
	if gearID != "" {
		if _, err := database.SetPrimaryGearForActivityTx(ctx, tx, s.NewID, gearID, "split"); err != nil {
			return ch1, ch2, fmt.Errorf("inherit split gear: %w", err)
		}
	}
	if _, err := database.InheritGearTx(ctx, tx, database.GearInheritance{ActivityID: s.NewID, PrimaryGearID: gearID, SourceIDs: []string{s.ActivityID}, Source: "split"}); err != nil {
		return ch1, ch2, fmt.Errorf("inherit split gear: %w", err)
	}

	if err := database.ReplaceTimerEventsTx(ctx, tx, s.NewID, p.events, p.metrics2.StartedAt, p.metrics2.EndedAt); err != nil {
		return ch1, ch2, err
	}

	// Part 2 was recorded with the same sensors.
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_sensors (
			activity_id, device_index, serial_number, source_type,
			antplus_device_type, all_device_types, manufacturer, manufacturer_id,
			garmin_product, garmin_product_id, product_name,
			software_version, hardware_version, battery_status, battery_voltage,
			ant_device_number, device_id
		)
		SELECT
			$2, device_index, serial_number, source_type,
			antplus_device_type, all_device_types, manufacturer, manufacturer_id,
			garmin_product, garmin_product_id, product_name,
			software_version, hardware_version, battery_status, battery_voltage,
			ant_device_number, device_id
		FROM activity_sensors WHERE activity_id = $1
		ORDER BY device_index, id`, s.ActivityID, s.NewID); err != nil {
		return ch1, ch2, fmt.Errorf("copy part 2 sensors: %w", err)
	}

	// Part 2 is new in this transaction and stores no stream rows yet.
	if err := database.InitNewActivityStreamTimeRangeTx(ctx, tx, s.NewID); err != nil {
		return ch1, ch2, fmt.Errorf("init part 2 stream time range: %w", err)
	}
	if err := db.InsertStreamsTx(ctx, tx, s.NewID, p.part2); err != nil {
		return ch1, ch2, fmt.Errorf("insert part 2 streams: %w", err)
	}

	// Audit rows precede the totals: the check reads them as "window
	// edited", and a reprocess replays each part's window from its row.
	// Part 2 starts without decisions.
	if err := insertWindowEdit(ctx, tx, s.ActivityID, s.UserID, editor.AuditEditSplit, editData1); err != nil {
		return ch1, ch2, err
	}
	if err := insertWindowEdit(ctx, tx, s.NewID, s.UserID, editor.AuditEditSplit, editData2); err != nil {
		return ch1, ch2, err
	}
	if ch1, err = applyWindowTotals(ctx, db, tx, s.ActivityID, p.part1, p.metrics1); err != nil {
		return ch1, ch2, fmt.Errorf("apply part 1 totals: %w", err)
	}
	// The check of the totals reads the lifts.
	if err := database.CopyLiftDecisionsTx(ctx, tx, s.ActivityID, s.NewID, editor.Window{From: &s.At, To: p.window.To}); err != nil {
		return ch1, ch2, err
	}
	if ch2, err = applyWindowTotals(ctx, db, tx, s.NewID, p.part2, p.metrics2); err != nil {
		return ch1, ch2, fmt.Errorf("apply part 2 totals: %w", err)
	}
	if err := db.JoinGroupOfSecondaryTx(ctx, tx, s.ActivityID, s.NewID); err != nil {
		return ch1, ch2, err
	}
	// Part 2 first: both are cut from the track the activity still has.
	before := database.TrackSource{ActivityID: s.ActivityID, Window: p.window}
	for _, id := range []string{s.NewID, s.ActivityID} {
		if err := db.FollowEditWindowTx(ctx, tx, id, s.UserID, before); err != nil {
			return ch1, ch2, fmt.Errorf("cut track of split: %w", err)
		}
	}
	return ch1, ch2, nil
}

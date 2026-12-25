package activityedit

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// SplitWindow returns the part of the recording an activity covers after
// its splits alone (open bounds without a split).
func SplitWindow(edits []editor.AuditEdit) (editor.Window, error) {
	var splits []editor.AuditEdit
	for _, e := range edits {
		if e.Type == editor.AuditEditSplit {
			splits = append(splits, e)
		}
	}
	w, _, err := editor.ResolveWindow(splits)
	return w, err
}

// windowEdges returns the closed bounds of w on streams: an open bound is the
// first or last stream point inside w.
func windowEdges(w editor.Window, streams []model.StreamPoint) (from, to time.Time) {
	points := w.Filter(streams)
	if w.From != nil {
		from = *w.From
	} else if len(points) > 0 {
		from = points[0].Time
	}
	if w.To != nil {
		to = *w.To
	} else if len(points) > 0 {
		to = points[len(points)-1].Time
	}
	return from, to
}

// windowTotals returns the values of an edit window. points are the points
// inside it with filled power (activityutil.FillPower), recording those of the
// whole recording.
func windowTotals(recording, points []model.StreamPoint, sportType, subType string) (editor.WindowTotals, error) {
	totals, err := editor.WindowMetrics(recording, points, sportType, subType)
	if err != nil {
		return totals, err
	}
	totals.AerobicDecoupling = enrichment.AerobicDecoupling(points)
	if power, ok := pmc.PowerTotalsOf(points); ok && power.NormalizedW > 0 {
		totals.NormalizedPW = &power.NormalizedW
	}
	return totals, nil
}

// applyWindowColumns writes the window values of an edit that are not
// governed totals to the activity row: start and end time, elapsed time,
// heart rate, power, cadence, temperature and the start and end position. A
// value the window points cannot provide (heart rate, power, cadence,
// temperature) keeps the stored value; a window without positions is stored
// as no position, one with too little power as no normalized power. The
// governed totals follow through applyWindowTotals.
func applyWindowColumns(ctx context.Context, q database.Querier, activityID string, m editor.WindowTotals, markEdited bool) error {
	_, err := q.Exec(ctx,
		`UPDATE activities SET
			started_at      = $2,
			ended_at        = $3,
			elapsed_time_s  = $4,
			timer_time_s    = $15,
			avg_heart_rate  = COALESCE($5, avg_heart_rate),
			max_heart_rate  = COALESCE($6, max_heart_rate),
			avg_power_w     = COALESCE($7, avg_power_w),
			max_power_w     = COALESCE($8, max_power_w),
			normalized_power_w = CASE WHEN $7::float8 IS NULL THEN normalized_power_w ELSE $18::float8 END,
			avg_cadence     = COALESCE($9, avg_cadence),
			avg_temperature_c = COALESCE($10, avg_temperature_c),
			start_location  = CASE WHEN $11::float8 IS NULL THEN NULL
			                       ELSE ST_SetSRID(ST_MakePoint($12::float8, $11::float8), 4326) END,
			end_location    = CASE WHEN $13::float8 IS NULL THEN NULL
			                       ELSE ST_SetSRID(ST_MakePoint($14::float8, $13::float8), 4326) END,
			has_edits       = has_edits OR $16,
			aerobic_decoupling = $17
		WHERE id = $1`,
		activityID,
		m.StartedAt,
		m.EndedAt,
		m.ElapsedS,
		m.AvgHR,
		m.MaxHR,
		m.AvgPW,
		m.MaxPW,
		m.AvgCad,
		m.AvgTemp,
		m.StartLat, m.StartLng,
		m.EndLat, m.EndLng, m.TimerS, markEdited, m.AerobicDecoupling, m.NormalizedPW,
	)
	if err != nil {
		return fmt.Errorf("update window values: %w", err)
	}
	return nil
}

// insertWindowEdit records a trim or split in the activity_edits audit log.
func insertWindowEdit(ctx context.Context, q database.Querier, activityID, userID, editType string, editData []byte) error {
	if _, err := q.Exec(ctx,
		`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
		 VALUES ($1, $2, $3, $4)`,
		activityID, userID, editType, editData,
	); err != nil {
		return fmt.Errorf("insert %s audit record: %w", editType, err)
	}
	return nil
}

func insertSplit(ctx context.Context, q database.Querier, activityID, userID string, split editor.SplitRecord) error {
	editData, err := json.Marshal(split)
	if err != nil {
		return fmt.Errorf("encode split: %w", err)
	}
	return insertWindowEdit(ctx, q, activityID, userID, editor.AuditEditSplit, editData)
}

// windowFileTotals builds the file totals of a trimmed or split window with
// origin edited: moving time, distance and speeds from m, gain and loss from
// the window's recorded altitude in elevationPoints (the stored window
// points, or the parsed original's while the stored altitude is elevation
// model altitude; see trimElevationPoints). Distance and speeds apply only
// when the window's distance is known, elevation only when elevationPoints have
// altitude; the other metrics keep their stored file values. A window's
// distance, moving time, gain and loss are values even when zero; a reprocess
// that replays the window (Narrow, database.FileTotalsFromData) stores the
// same file values.
func windowFileTotals(elevationPoints []model.StreamPoint, m editor.WindowTotals) database.FileTotals {
	ft := database.FileTotals{
		MovingTimeS: new(float64(m.MovingS)),
		Origins: model.TotalsOrigins{
			Elevation:  model.OriginEdited,
			MovingTime: model.OriginEdited,
		},
		Only: []valuecheck.Metric{valuecheck.MetricMovingTime},
	}
	if m.DistanceM != nil {
		ft.Only = append(ft.Only, valuecheck.MetricDistance)
		ft.SetWindowDistance(*m.DistanceM, m.AvgSpeedMS, m.MaxSpeedMS)
	}
	if gain, loss, ok := ElevationTotals(elevationPoints); ok {
		ft.Only = append(ft.Only, valuecheck.MetricElevation)
		ft.ElevationGainM, ft.ElevationLossM = gain, loss
	}
	return ft
}

// ElevationTotals derives the elevation gain and loss of a window from
// the stored altitude of its points (raw haversine distances, as the check
// derives its elevation candidate); ok is false when the window has no
// usable altitude.
func ElevationTotals(points []model.StreamPoint) (gain, loss *float64, ok bool) {
	el := valuecheck.DeriveElevation(valuecheck.Input{Points: points}, false)
	if !el.Available {
		return nil, nil, false
	}
	return new(el.GainM), new(el.LossM), true
}

// applyWindowTotals writes the governed totals of an edit window (distance,
// elevation, moving time, speeds; windowFileTotals) through the value
// decision write path inside tx: they become the activity's file values with
// origin edited, and its decisions are re-evaluated against them. It is the
// only writer of the governed totals of trim and split. elevationPoints are
// the window points the file elevation is derived from (windowFileTotals).
func applyWindowTotals(ctx context.Context, db *database.DB, tx pgx.Tx, activityID string, elevationPoints []model.StreamPoint, m editor.WindowTotals) (database.TotalsChange, error) {
	ft := windowFileTotals(elevationPoints, m)
	ch, err := db.ApplyActivityTotalsTx(ctx, tx, activityID, database.TotalsOptions{File: &ft})
	if err != nil {
		return ch, err
	}
	return database.QueueWindowChangeTx(ctx, tx, ch)
}

// applyWindowEditTx applies a trim window to an activity in tx: the window
// columns, the audit row (before the totals, so the check sees the edited
// window) and the governed totals.
func applyWindowEditTx(ctx context.Context, db *database.DB, tx pgx.Tx, activityID, userID, editType string, editData []byte, elevationPoints []model.StreamPoint, m editor.WindowTotals) (database.TotalsChange, error) {
	if err := applyWindowColumns(ctx, tx, activityID, m, true); err != nil {
		return database.TotalsChange{}, err
	}
	if err := insertWindowEdit(ctx, tx, activityID, userID, editType, editData); err != nil {
		return database.TotalsChange{}, err
	}
	return applyWindowTotals(ctx, db, tx, activityID, elevationPoints, m)
}

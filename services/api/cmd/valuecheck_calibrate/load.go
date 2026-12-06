package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// FIT timer event codes (activity_events.event / event_type).
const (
	eventTimer         int16 = 0
	eventTypeStart     int16 = 0
	eventTypeStop      int16 = 1
	eventTypeStopAll   int16 = 4
	eventTypeStopDis   int16 = 8
	eventTypeStopDisAl int16 = 9
)

// maxSiblings bounds how many recording-group siblings are loaded per
// activity.
const maxSiblings = 4

type timerEvent struct {
	At        time.Time
	EventType int16
}

// pauseRanges turns timer stop/start events (ordered by time) into paused
// intervals. A stop without a following start pauses until windowEnd (zero
// windowEnd drops it). Repeated stops keep the earliest.
func pauseRanges(events []timerEvent, windowEnd time.Time) []valuecheck.TimeRange {
	var out []valuecheck.TimeRange
	var stop time.Time
	open := false
	for _, e := range events {
		switch e.EventType {
		case eventTypeStop, eventTypeStopAll, eventTypeStopDis, eventTypeStopDisAl:
			if !open {
				stop, open = e.At, true
			}
		case eventTypeStart:
			if open {
				if e.At.After(stop) {
					out = append(out, valuecheck.TimeRange{Start: stop, End: e.At})
				}
				open = false
			}
		}
	}
	if open && !windowEnd.IsZero() && windowEnd.After(stop) {
		out = append(out, valuecheck.TimeRange{Start: stop, End: windowEnd})
	}
	return out
}

// activityRow holds the stored facts one check needs.
type activityRow struct {
	ID, Sport, SubType string
	StartedAt          time.Time
	EndedAt            *time.Time
	ElapsedS, MovingS  *int32
	DistanceM          *float64
	GainM, LossM       *float64
	Indoor, Virtual    bool
	Manual             bool
	Format             string
	PlatformLinked     bool
	ElevationSource    string
	NumSessions        int16
	DeviceID           string
	// DeviceName, DeviceManufacturer and DeviceProductID describe the
	// linked recording device; SourceDevice is the recorder name stored on
	// the activity itself.
	DeviceName         string
	DeviceManufacturer string
	DeviceProductID    *int32
	SourceDevice       string
}

func loadActivityRow(ctx context.Context, tx pgx.Tx, id string) (activityRow, error) {
	var r activityRow
	var format, elevSrc, devID, devName, devMfr, srcDev *string
	var sessions *int16
	err := tx.QueryRow(ctx, `
		SELECT a.id::text, a.sport_type, COALESCE(a.sub_type, ''),
		       a.started_at, a.ended_at, a.elapsed_time_s, a.moving_time_s,
		       a.distance_m, a.elevation_gain_m, a.elevation_loss_m,
		       COALESCE(a.is_indoor, false), COALESCE(a.is_virtual, false),
		       COALESCE(a.is_manual_entry, false),
		       a.original_file_format,
		       (a.strava_activity_id IS NOT NULL OR a.komoot_tour_id IS NOT NULL),
		       a.elevation_source, a.num_sessions,
		       a.recording_device_id::text,
		       d.product_name, d.manufacturer, d.product_id, a.source_device
		FROM activities a
		LEFT JOIN devices d ON d.id = a.recording_device_id
		WHERE a.id = $1`, id).Scan(
		&r.ID, &r.Sport, &r.SubType,
		&r.StartedAt, &r.EndedAt, &r.ElapsedS, &r.MovingS,
		&r.DistanceM, &r.GainM, &r.LossM,
		&r.Indoor, &r.Virtual, &r.Manual,
		&format, &r.PlatformLinked,
		&elevSrc, &sessions, &devID, &devName, &devMfr, &r.DeviceProductID, &srcDev)
	if err != nil {
		return r, fmt.Errorf("activity row: %w", err)
	}
	r.Format = deref(format)
	r.ElevationSource = deref(elevSrc)
	r.DeviceID = deref(devID)
	r.DeviceName = deref(devName)
	r.DeviceManufacturer = deref(devMfr)
	r.SourceDevice = deref(srcDev)
	if sessions != nil {
		r.NumSessions = *sessions
	}
	return r, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// loadInput reads the stream, timer pauses and non-rejected lift segments of
// one activity. Rows sharing a timestamp have no stored sequence; the device
// cumulative distance orders them as the device recorded them.
func loadInput(ctx context.Context, tx pgx.Tx, row activityRow) (valuecheck.Input, error) {
	in := valuecheck.Input{Start: row.StartedAt}
	if row.EndedAt != nil {
		in.End = *row.EndedAt
	}

	rows, err := tx.Query(ctx, `
		SELECT time, lat, lng, altitude_m, speed_ms, distance_m, gps_accuracy_m
		FROM activity_streams
		WHERE activity_id = $1
		ORDER BY time ASC, distance_m ASC NULLS LAST`, row.ID)
	if err != nil {
		return in, fmt.Errorf("stream query: %w", err)
	}
	for rows.Next() {
		var p model.StreamPoint
		if err := rows.Scan(&p.Time, &p.Lat, &p.Lng, &p.AltitudeM, &p.SpeedMS, &p.DistanceM, &p.GpsAccuracyM); err != nil {
			rows.Close()
			return in, fmt.Errorf("stream scan: %w", err)
		}
		in.Points = append(in.Points, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return in, fmt.Errorf("stream rows: %w", err)
	}

	evRows, err := tx.Query(ctx, `
		SELECT timestamp, event_type
		FROM activity_events
		WHERE activity_id = $1 AND event = $2
		ORDER BY timestamp`, row.ID, eventTimer)
	if err != nil {
		return in, fmt.Errorf("events query: %w", err)
	}
	var evs []timerEvent
	for evRows.Next() {
		var e timerEvent
		if err := evRows.Scan(&e.At, &e.EventType); err != nil {
			evRows.Close()
			return in, fmt.Errorf("events scan: %w", err)
		}
		evs = append(evs, e)
	}
	evRows.Close()
	if err := evRows.Err(); err != nil {
		return in, fmt.Errorf("events rows: %w", err)
	}
	in.Paused = pauseRanges(evs, in.End)

	// A trim or split sets the window and keeps the stored rows.
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM activity_edits
		               WHERE activity_id = $1 AND edit_type IN ('trim', 'split'))`,
		row.ID).Scan(&in.WindowEdited); err != nil {
		return in, fmt.Errorf("edits query: %w", err)
	}

	liftRows, err := tx.Query(ctx, `
		SELECT started_at, ended_at
		FROM activity_lift_candidates
		WHERE activity_id = $1 AND NOT rejected_by_user
		ORDER BY started_at`, row.ID)
	if err != nil {
		return in, fmt.Errorf("lifts query: %w", err)
	}
	for liftRows.Next() {
		var tr valuecheck.TimeRange
		if err := liftRows.Scan(&tr.Start, &tr.End); err != nil {
			liftRows.Close()
			return in, fmt.Errorf("lifts scan: %w", err)
		}
		in.Lifts = append(in.Lifts, tr)
	}
	liftRows.Close()
	return in, liftRows.Err()
}

// loadSiblings returns the non-fused recording-group siblings with their own
// cleaned GPS distance and quality.
func loadSiblings(ctx context.Context, tx pgx.Tx, id string) ([]valuecheck.Sibling, error) {
	rows, err := tx.Query(ctx, `
		SELECT m2.activity_id::text
		FROM recording_group_members m1
		JOIN recording_group_members m2 ON m2.group_id = m1.group_id AND m2.activity_id <> m1.activity_id
		WHERE m1.activity_id = $1 AND NOT m2.is_fused
		ORDER BY m2.activity_id
		LIMIT $2`, id, maxSiblings)
	if err != nil {
		return nil, fmt.Errorf("siblings query: %w", err)
	}
	var ids []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return nil, fmt.Errorf("siblings scan: %w", err)
		}
		ids = append(ids, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("siblings rows: %w", err)
	}

	var out []valuecheck.Sibling
	for _, sid := range ids {
		srow, err := loadActivityRow(ctx, tx, sid)
		if err != nil {
			return nil, err
		}
		sin, err := loadInput(ctx, tx, srow)
		if err != nil {
			return nil, err
		}
		if len(sin.Points) == 0 {
			continue
		}
		d := valuecheck.CleanGPSDistance(sin, valuecheck.MotionOptionsFor(valuecheck.DeriveElevation(sin, srow.ElevationSource == valuecheck.AltitudeSourceDEM)))
		gq := valuecheck.AssessGPS(sin, d)
		out = append(out, valuecheck.Sibling{
			ActivityID:   sid,
			GPSDistanceM: d.TotalM,
			GPSBridgedM:  d.BridgedM,
			GPSQuality:   gq.Tier,
			GPSCoverage:  gq.Coverage,
			Recording:    valuecheck.Fingerprint(sin, srow.DeviceID),
			Span:         valuecheck.TimeRange{Start: sin.Start, End: sin.End},
		})
	}
	return out, nil
}

func f64(v *int32) *float64 {
	if v == nil {
		return nil
	}
	x := float64(*v)
	return &x
}

// buildCheckInput maps the stored facts to the valuecheck input.
func buildCheckInput(row activityRow, in valuecheck.Input, siblings []valuecheck.Sibling, inc valuecheck.LiftInclusion) valuecheck.CheckInput {
	return valuecheck.CheckInput{
		Input: in,
		File: valuecheck.FileValues{
			DistanceM:      row.DistanceM,
			ElevationGainM: row.GainM,
			ElevationLossM: row.LossM,
			MovingTimeS:    f64(row.MovingS),
		},
		ElapsedS: f64(row.ElapsedS),
		Flags: valuecheck.ActivityFlags{
			IsManual:         row.Manual,
			IsVirtual:        row.Virtual,
			IsIndoor:         row.Indoor,
			WaterSport:       row.Sport == "swimming",
			OpenWater:        row.Sport == "swimming" && row.SubType == "open_water",
			MultisportParent: row.NumSessions > 1,
		},
		LiftInclusion: inc,
		AltitudeIsDEM: row.ElevationSource == valuecheck.AltitudeSourceDEM,
		DeviceID:      row.DeviceID,
		Siblings:      siblings,
	}
}

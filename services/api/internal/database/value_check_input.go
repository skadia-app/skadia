package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// FIT timer event codes (activity_events.event / event_type).
const (
	valueCheckEventTimer         int16 = 0
	valueCheckEventTypeStart     int16 = 0
	valueCheckEventTypeStop      int16 = 1
	valueCheckEventTypeStopAll   int16 = 4
	valueCheckEventTypeStopDis   int16 = 8
	valueCheckEventTypeStopDisAl int16 = 9
)

// valueCheckMaxSiblings bounds how many recording-group siblings are loaded
// per checked activity.
const valueCheckMaxSiblings = 4

// valueCheckSensorTypes are the stored sensor types (activity_sensors.
// antplus_device_type) that measure distance or speed themselves. An
// activity with one of them paired has a sensor-based file distance.
var valueCheckSensorTypes = []string{"bike_speed", "bike_speed_cadence", "stride_speed_distance"}

// ValueCheckSiblingKey identifies the stored state of one recording-group
// sibling as far as the check of another activity depends on it.
type ValueCheckSiblingKey struct {
	ActivityID        string
	StreamsRev        int64
	StartedAt         time.Time
	EndedAt           time.Time // zero when unset
	RecordingDeviceID string    // empty when unset
	// AltitudeIsDEM marks the sibling's stored altitude as rewritten from
	// the elevation model (its elevation_source mirror). It changes the
	// sibling's motion options and with them its GPS distance.
	AltitudeIsDEM bool
	// Paused, Lifts and WindowEdited are the sibling's window context, as
	// the own key holds it: its summary (GPS quality, lift-split motion
	// options) depends on them, and lift reviews, lift re-detection, timer
	// event rewrites and trims change them without touching its stream
	// revision or window.
	Paused       []valuecheck.TimeRange
	Lifts        []valuecheck.TimeRange
	WindowEdited bool
	// FileGainM and FileLossM are the elevation the sibling's device
	// reported: its file values (the decision row's, without a row its
	// columns) when their origin is device_session; nil otherwise. A total
	// the parser or a platform counted from the stored altitude is no second
	// count of it. The check compares them with the sibling's own recording.
	FileGainM, FileLossM *float64

	// pointCount is the sibling's activity_tracks.point_count (0 without a
	// track), its stream loader's capacity hint. Not part of the hash.
	pointCount int
}

// ValueCheckKey holds every input of the plausibility check except the
// stream rows themselves, which are covered by StreamsRev. It is loaded
// without reading the stream (ValueCheckKeyTx), so a reader can test a
// cached result for freshness cheaply. Hash is the cache key.
type ValueCheckKey struct {
	AlgorithmVersion int
	StreamsRev       int64
	// Start and End are the activity window; End is zero when unset.
	Start, End time.Time
	ElapsedS   *float64
	Paused     []valuecheck.TimeRange
	Lifts      []valuecheck.TimeRange
	// WindowEdited marks a window set by a trim or split.
	WindowEdited  bool
	File          valuecheck.FileValues
	Flags         valuecheck.ActivityFlags
	SportType     string
	SubType       string
	DeviceID      string
	AltitudeIsDEM bool
	LiftInclusion valuecheck.LiftInclusion
	Siblings      []ValueCheckSiblingKey

	// pointCount is activity_tracks.point_count (0 without a track), the
	// stream loader's capacity hint. Not part of the hash.
	pointCount int
}

// Canonical JSON form of a ValueCheckKey. Field names are fixed here so a
// rename of a Go field does not change the hash; times are UTC RFC 3339
// with nanoseconds ("" for zero), floats use the shortest exact decimal
// form (null for absent).
type canonRange struct {
	Start string `json:"s"`
	End   string `json:"e"`
}

type canonSibling struct {
	ActivityID string       `json:"id"`
	StreamsRev int64        `json:"streams_rev"`
	StartedAt  string       `json:"started_at"`
	EndedAt    string       `json:"ended_at"`
	DeviceID   string       `json:"device_id"`
	DEM        bool         `json:"altitude_is_dem"`
	Paused     []canonRange `json:"paused"`
	Lifts      []canonRange `json:"lifts"`
	Edited     bool         `json:"window_edited"`
	FileGainM  *string      `json:"file_gain_m"`
	FileLossM  *string      `json:"file_loss_m"`
}

type canonKey struct {
	AlgorithmVersion   int            `json:"algorithm_version"`
	StreamsRev         int64          `json:"streams_rev"`
	Start              string         `json:"start"`
	End                string         `json:"end"`
	ElapsedS           *string        `json:"elapsed_s"`
	Paused             []canonRange   `json:"paused"`
	Lifts              []canonRange   `json:"lifts"`
	WindowEdited       bool           `json:"window_edited"`
	FileDistanceM      *string        `json:"file_distance_m"`
	FileGainM          *string        `json:"file_gain_m"`
	FileLossM          *string        `json:"file_loss_m"`
	FileMovingTimeS    *string        `json:"file_moving_time_s"`
	FileMovingDerived  bool           `json:"file_moving_time_derived"`
	FileElevPlatform   bool           `json:"file_elevation_platform"`
	IsManual           bool           `json:"is_manual"`
	IsVirtual          bool           `json:"is_virtual"`
	IsIndoor           bool           `json:"is_indoor"`
	WaterSport         bool           `json:"water_sport"`
	OpenWater          bool           `json:"open_water"`
	Swim               bool           `json:"swim"`
	SwimUntyped        bool           `json:"swim_untyped"`
	PoolSwim           bool           `json:"pool_swim"`
	MultisportParent   bool           `json:"multisport_parent"`
	DistanceFromSensor bool           `json:"distance_from_sensor"`
	SportType          string         `json:"sport_type"`
	SubType            string         `json:"sub_type"`
	DeviceID           string         `json:"device_id"`
	AltitudeIsDEM      bool           `json:"altitude_is_dem"`
	LiftInclusion      string         `json:"lift_inclusion"`
	Siblings           []canonSibling `json:"siblings"`
}

func canonTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func canonFloat(v *float64) *string {
	if v == nil {
		return nil
	}
	s := strconv.FormatFloat(*v, 'g', -1, 64)
	return &s
}

func canonRanges(rs []valuecheck.TimeRange) []canonRange {
	out := make([]canonRange, len(rs))
	for i, r := range rs {
		out[i] = canonRange{Start: canonTime(r.Start), End: canonTime(r.End)}
	}
	return out
}

// Hash returns the hex sha256 of the canonical JSON form of k.
func (k ValueCheckKey) Hash() string {
	c := canonKey{
		AlgorithmVersion:   k.AlgorithmVersion,
		StreamsRev:         k.StreamsRev,
		Start:              canonTime(k.Start),
		End:                canonTime(k.End),
		ElapsedS:           canonFloat(k.ElapsedS),
		Paused:             canonRanges(k.Paused),
		Lifts:              canonRanges(k.Lifts),
		WindowEdited:       k.WindowEdited,
		FileDistanceM:      canonFloat(k.File.DistanceM),
		FileGainM:          canonFloat(k.File.ElevationGainM),
		FileLossM:          canonFloat(k.File.ElevationLossM),
		FileMovingTimeS:    canonFloat(k.File.MovingTimeS),
		FileMovingDerived:  k.File.MovingTimeDerived,
		FileElevPlatform:   k.File.ElevationPlatform,
		IsManual:           k.Flags.IsManual,
		IsVirtual:          k.Flags.IsVirtual,
		IsIndoor:           k.Flags.IsIndoor,
		WaterSport:         k.Flags.WaterSport,
		OpenWater:          k.Flags.OpenWater,
		Swim:               k.Flags.Swim,
		SwimUntyped:        k.Flags.SwimUntyped,
		PoolSwim:           k.Flags.PoolSwim,
		MultisportParent:   k.Flags.MultisportParent,
		DistanceFromSensor: k.Flags.DistanceFromSensor,
		SportType:          k.SportType,
		SubType:            k.SubType,
		DeviceID:           k.DeviceID,
		AltitudeIsDEM:      k.AltitudeIsDEM,
		LiftInclusion:      string(k.LiftInclusion),
		Siblings:           make([]canonSibling, len(k.Siblings)),
	}
	for i, s := range k.Siblings {
		c.Siblings[i] = canonSibling{
			ActivityID: s.ActivityID,
			StreamsRev: s.StreamsRev,
			StartedAt:  canonTime(s.StartedAt),
			EndedAt:    canonTime(s.EndedAt),
			DeviceID:   s.RecordingDeviceID,
			DEM:        s.AltitudeIsDEM,
			Paused:     canonRanges(s.Paused),
			Lifts:      canonRanges(s.Lifts),
			Edited:     s.WindowEdited,
			FileGainM:  canonFloat(s.FileGainM),
			FileLossM:  canonFloat(s.FileLossM),
		}
	}
	// Strings, bools, ints and slices of them cannot fail to marshal.
	b, err := json.Marshal(c)
	if err != nil {
		panic(fmt.Sprintf("value check key: marshal: %v", err))
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ValueCheckKeyTx loads the check key of one activity without reading its
// stream rows. file holds the file values to check (a moving time that fell
// back to the elapsed time is passed as nil; a non-finite value counts as
// absent); altitudeIsDEM marks stored altitude rewritten from the
// elevation model.
func ValueCheckKeyTx(ctx context.Context, q Querier, activityID string, file valuecheck.FileValues, altitudeIsDEM bool) (ValueCheckKey, error) {
	k := ValueCheckKey{
		AlgorithmVersion: valuecheck.AlgorithmVersion,
		File:             file.Finite(),
		AltitudeIsDEM:    altitudeIsDEM,
		// No importer states yet whether its distance includes lifts.
		LiftInclusion: valuecheck.LiftsUnknown,
	}
	var endedAt *time.Time
	var elapsed *int32
	var deviceID *string
	err := q.QueryRow(ctx, `
		SELECT a.streams_rev, a.started_at, a.ended_at, a.elapsed_time_s,
		       a.sport_type, COALESCE(a.sub_type, ''),
		       COALESCE(a.is_manual_entry, false), COALESCE(a.is_virtual, false),
		       COALESCE(a.is_indoor, false),
		       a.recording_device_id::text,
		       `+multisportParentSQL+`,
		       EXISTS (SELECT 1 FROM activity_sensors s
		               WHERE s.activity_id = a.id AND s.antplus_device_type = ANY($2)),
		       COALESCE((SELECT t.point_count FROM activity_tracks t WHERE t.activity_id = a.id), 0)
		FROM activities a
		WHERE a.id = $1`, activityID, valueCheckSensorTypes).Scan(
		&k.StreamsRev, &k.Start, &endedAt, &elapsed,
		&k.SportType, &k.SubType,
		&k.Flags.IsManual, &k.Flags.IsVirtual, &k.Flags.IsIndoor,
		&deviceID, &k.Flags.MultisportParent, &k.Flags.DistanceFromSensor,
		&k.pointCount)
	if err != nil {
		return k, fmt.Errorf("value check activity %s: %w", activityID, err)
	}
	if endedAt != nil {
		k.End = *endedAt
	}
	if elapsed != nil {
		x := float64(*elapsed)
		k.ElapsedS = &x
	}
	if deviceID != nil {
		k.DeviceID = *deviceID
	}
	if def, ok := sport.GetSportDef(k.SportType); ok && def.CategoryKey == "water" {
		k.Flags.WaterSport = true
		k.Flags.OpenWater = k.SubType == "open_water"
		k.Flags.Swim = k.SportType == "swimming"
		k.Flags.SwimUntyped = k.Flags.Swim && k.SubType == ""
		k.Flags.PoolSwim = k.Flags.Swim && k.SubType == "lap_swimming"
	}
	if k.SubType == "track" {
		k.Flags.DistanceFromSensor = true
	}

	if k.Paused, k.Lifts, k.WindowEdited, err = loadValueCheckWindowContext(ctx, q, activityID, k.End); err != nil {
		return k, err
	}
	if k.Siblings, err = loadValueCheckSiblingKeys(ctx, q, activityID); err != nil {
		return k, err
	}
	return k, nil
}

// LoadValueCheckInputTx loads the check input of one activity and its key.
// The whole stored stream is read, including rows outside the activity
// window (the check counts them for the window mismatch rule). Rows sharing
// a timestamp have no stored sequence; the device cumulative distance orders
// them as the device recorded them.
func LoadValueCheckInputTx(ctx context.Context, tx pgx.Tx, activityID string, file valuecheck.FileValues, altitudeIsDEM bool) (valuecheck.CheckInput, ValueCheckKey, error) {
	k, err := ValueCheckKeyTx(ctx, tx, activityID, file, altitudeIsDEM)
	if err != nil {
		return valuecheck.CheckInput{}, k, err
	}
	var points []model.StreamPoint
	var sibs []valuecheck.Sibling
	err = withoutParallelGather(ctx, tx, func() error {
		var err error
		if points, err = loadValueCheckStream(ctx, tx, activityID, k.pointCount); err != nil {
			return err
		}
		sibs, err = loadValueCheckSiblings(ctx, tx, k.Siblings)
		return err
	})
	if err != nil {
		return valuecheck.CheckInput{}, k, err
	}
	in := valuecheck.Input{
		Points:       points,
		Start:        k.Start,
		End:          k.End,
		Paused:       k.Paused,
		Lifts:        k.Lifts,
		WindowEdited: k.WindowEdited,
	}
	return valuecheck.CheckInput{
		Input:         in,
		File:          k.File,
		ElapsedS:      k.ElapsedS,
		Flags:         k.Flags,
		LiftInclusion: k.LiftInclusion,
		AltitudeIsDEM: k.AltitudeIsDEM,
		DeviceID:      k.DeviceID,
		Siblings:      sibs,
	}, k, nil
}

// withoutParallelGather runs fn with max_parallel_workers_per_gather = 0
// in tx and restores the previous transaction-local value afterwards, also
// when fn fails, so a caller that goes on with the transaction after the
// error keeps its planner setting. The unwindowed, sorted stream scan of
// the check can get a parallel plan whose worker start-up costs far more
// than the scan of a mid-size stream; the serial plan returns the same rows
// in the same order.
func withoutParallelGather(ctx context.Context, tx pgx.Tx, fn func() error) (err error) {
	var prev string
	if err := tx.QueryRow(ctx, `
		SELECT current_setting('max_parallel_workers_per_gather'),
		       set_config('max_parallel_workers_per_gather', '0', true)`).Scan(&prev, nil); err != nil {
		return fmt.Errorf("value check: disable parallel gather: %w", err)
	}
	defer func() {
		_, rerr := tx.Exec(ctx, `SELECT set_config('max_parallel_workers_per_gather', $1, true)`, prev)
		// After a failed fn the transaction may be aborted, which also
		// fails the restore; fn's error is the one to report then.
		if err == nil && rerr != nil {
			err = fmt.Errorf("value check: restore parallel gather: %w", rerr)
		}
	}()
	return fn()
}

// valueCheckStreamLoadHook is called with the activity id of every stream
// loadValueCheckStream reads, in tests (to count stream reads); nil in
// production.
var valueCheckStreamLoadHook func(activityID string)

// loadValueCheckStream reads the whole stored stream of one activity in the
// order the check expects. pointCount (activity_tracks.point_count, 0 when
// unknown) sizes the slice (streamCapacityHint). Non-finite stored values
// are read as absent (valuecheck.FinitePoint). The statement is not
// prepared on the connection, so it is always planned for its activity
// instead of switching to a generic plan over every chunk; a valid stored
// stream time range bounds the chunks it plans (loadActivityStreamRows).
func loadValueCheckStream(ctx context.Context, q Querier, activityID string, pointCount int) ([]model.StreamPoint, error) {
	if valueCheckStreamLoadHook != nil {
		valueCheckStreamLoadHook(activityID)
	}
	var out []model.StreamPoint
	alloc := func() {
		out = nil
		if n := streamCapacityHint(pointCount, -1); n > 0 {
			out = make([]model.StreamPoint, 0, n)
		}
	}
	alloc()
	err := loadActivityStreamRows(ctx, q, activityID,
		`SELECT `+derivationInputColumnsSQL+` FROM activity_streams WHERE activity_id = $1`,
		` ORDER BY time ASC, distance_m ASC NULLS LAST`,
		nil, []any{pgx.QueryExecModeCacheDescribe}, alloc,
		func(rows pgx.Rows) error {
			var p model.StreamPoint
			if err := rows.Scan(derivationInputScanDest(&p)...); err != nil {
				return fmt.Errorf("value check stream scan: %w", err)
			}
			valuecheck.FinitePoint(&p)
			out = append(out, p)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("value check stream query: %w", err)
	}
	return out, nil
}

type valueCheckTimerEvent struct {
	At        time.Time
	EventType int16
}

// valueCheckPauseRanges turns timer stop/start events (ordered by time) into
// paused intervals. A stop without a following start pauses until windowEnd
// (a zero windowEnd drops it). Repeated stops keep the earliest.
func valueCheckPauseRanges(events []valueCheckTimerEvent, windowEnd time.Time) []valuecheck.TimeRange {
	var out []valuecheck.TimeRange
	var stop time.Time
	open := false
	for _, e := range events {
		switch e.EventType {
		case valueCheckEventTypeStop, valueCheckEventTypeStopAll, valueCheckEventTypeStopDis, valueCheckEventTypeStopDisAl:
			if !open {
				stop, open = e.At, true
			}
		case valueCheckEventTypeStart:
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

// loadValueCheckPauses reads the timer events of one activity and returns
// its paused intervals (valueCheckPauseRanges).
func loadValueCheckPauses(ctx context.Context, q Querier, activityID string, windowEnd time.Time) ([]valuecheck.TimeRange, error) {
	evRows, err := q.Query(ctx, `
		SELECT timestamp, event_type
		FROM public.activity_events
		WHERE activity_id = $1 AND event = $2
		ORDER BY timestamp, event_type DESC`, activityID, valueCheckEventTimer)
	if err != nil {
		return nil, fmt.Errorf("value check events query: %w", err)
	}
	defer evRows.Close()
	var evs []valueCheckTimerEvent
	for evRows.Next() {
		var e valueCheckTimerEvent
		if err := evRows.Scan(&e.At, &e.EventType); err != nil {
			return nil, fmt.Errorf("value check events scan: %w", err)
		}
		evs = append(evs, e)
	}
	if err := evRows.Err(); err != nil {
		return nil, fmt.Errorf("value check events rows: %w", err)
	}
	return valueCheckPauseRanges(evs, windowEnd), nil
}

// loadValueCheckWindowContext reads the timer pauses, the non-rejected lift
// segments and whether a trim or split set the window of one activity.
func loadValueCheckWindowContext(ctx context.Context, q Querier, activityID string, windowEnd time.Time) (paused, lifts []valuecheck.TimeRange, edited bool, err error) {
	if paused, err = loadValueCheckPauses(ctx, q, activityID, windowEnd); err != nil {
		return nil, nil, false, err
	}

	// A trim or split sets the window and keeps the stored rows.
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM activity_edits
		               WHERE activity_id = $1 AND edit_type IN ('trim', 'split'))`,
		activityID).Scan(&edited); err != nil {
		return nil, nil, false, fmt.Errorf("value check edits query: %w", err)
	}

	liftRows, err := q.Query(ctx, `
		SELECT started_at, ended_at
		FROM activity_lift_candidates
		WHERE activity_id = $1 AND NOT rejected_by_user
		ORDER BY started_at`, activityID)
	if err != nil {
		return nil, nil, false, fmt.Errorf("value check lifts query: %w", err)
	}
	defer liftRows.Close()
	for liftRows.Next() {
		var tr valuecheck.TimeRange
		if err := liftRows.Scan(&tr.Start, &tr.End); err != nil {
			return nil, nil, false, fmt.Errorf("value check lifts scan: %w", err)
		}
		lifts = append(lifts, tr)
	}
	if err := liftRows.Err(); err != nil {
		return nil, nil, false, fmt.Errorf("value check lifts rows: %w", err)
	}
	return paused, lifts, edited, nil
}

// loadValueCheckSiblingKeys returns the non-fused members of the activity's
// recording group, at most valueCheckMaxSiblings, in id order, each with its
// window context (timer pauses, non-rejected lifts, trim/split flag). It is
// one statement however many siblings there are: the key is loaded on every
// cached read, and the stream loads of a cache miss reuse the context.
//
// The timer events are aggregated into two arrays sorted by the same total
// order (timestamp, then row id), so the arrays stay aligned element by
// element and events sharing a timestamp come out in the same order on
// every load. Lift starts are unique per activity. The member list is cut to
// the cap before the per-sibling reads run.
func loadValueCheckSiblingKeys(ctx context.Context, q Querier, activityID string) ([]ValueCheckSiblingKey, error) {
	rows, err := q.Query(ctx, `
		SELECT a.id::text, a.streams_rev, a.started_at, a.ended_at, a.recording_device_id::text,
		       COALESCE(a.elevation_source = 'dem', false),
		       COALESCE((SELECT t.point_count FROM activity_tracks t WHERE t.activity_id = a.id), 0),
		       d.activity_id IS NOT NULL, d.file_origin, a.original_file_format, `+platformLinkedSQL+`,
		       CASE WHEN d.activity_id IS NULL THEN a.elevation_gain_m ELSE d.file_value END,
		       CASE WHEN d.activity_id IS NULL THEN a.elevation_loss_m ELSE d.file_loss_value END,
		       ev.at, ev.types, lf.starts, lf.ends,
		       EXISTS (SELECT 1 FROM activity_edits ed
		               WHERE ed.activity_id = a.id AND ed.edit_type IN ('trim', 'split'))
		FROM (
			SELECT m2.activity_id
			FROM recording_group_members m1
			JOIN recording_group_members m2 ON m2.group_id = m1.group_id AND m2.activity_id <> m1.activity_id
			WHERE m1.activity_id = $1 AND NOT m2.is_fused
			ORDER BY m2.activity_id
			LIMIT $2
		) sib
		JOIN activities a ON a.id = sib.activity_id
		LEFT JOIN activity_value_decisions d ON d.activity_id = a.id AND d.metric = 'elevation'
		CROSS JOIN LATERAL (
			SELECT array_agg(e.timestamp ORDER BY e.timestamp, e.event_type DESC, e.id) AS at,
			       array_agg(e.event_type ORDER BY e.timestamp, e.event_type DESC, e.id) AS types
			FROM activity_events e
			WHERE e.activity_id = a.id AND e.event = $3
		) ev
		CROSS JOIN LATERAL (
			SELECT array_agg(l.started_at ORDER BY l.started_at) AS starts,
			       array_agg(l.ended_at ORDER BY l.started_at) AS ends
			FROM activity_lift_candidates l
			WHERE l.activity_id = a.id AND NOT l.rejected_by_user
		) lf
		ORDER BY sib.activity_id`, activityID, valueCheckMaxSiblings, valueCheckEventTimer)
	if err != nil {
		return nil, fmt.Errorf("value check siblings query: %w", err)
	}
	defer rows.Close()
	var out []ValueCheckSiblingKey
	for rows.Next() {
		var s ValueCheckSiblingKey
		var ended *time.Time
		var dev *string
		var evAt, liftStarts, liftEnds []time.Time
		var evTypes []int16
		var hasRow, platformLinked bool
		var rowOrigin, format *string
		if err := rows.Scan(&s.ActivityID, &s.StreamsRev, &s.StartedAt, &ended, &dev, &s.AltitudeIsDEM, &s.pointCount,
			&hasRow, &rowOrigin, &format, &platformLinked, &s.FileGainM, &s.FileLossM, &evAt, &evTypes, &liftStarts, &liftEnds, &s.WindowEdited); err != nil {
			return nil, fmt.Errorf("value check siblings scan: %w", err)
		}
		if len(evAt) != len(evTypes) || len(liftStarts) != len(liftEnds) {
			return nil, fmt.Errorf("value check sibling %s: misaligned window context arrays", s.ActivityID)
		}
		if ended != nil {
			s.EndedAt = *ended
		}
		if dev != nil {
			s.RecordingDeviceID = *dev
		}
		// The origin as newTotalsState resolves it: the row's, without a
		// row the one the format implies.
		origin := model.TotalsOrigin(strOrEmpty(rowOrigin))
		if !hasRow {
			origin = totalsActivity{OriginalFileFormat: strOrEmpty(format), PlatformLinked: platformLinked}.defaultOrigins().Elevation
		}
		if origin != model.OriginDeviceSession {
			s.FileGainM, s.FileLossM = nil, nil
		}
		evs := make([]valueCheckTimerEvent, len(evAt))
		for i := range evAt {
			evs[i] = valueCheckTimerEvent{At: evAt[i], EventType: evTypes[i]}
		}
		s.Paused = valueCheckPauseRanges(evs, s.EndedAt)
		for i := range liftStarts {
			s.Lifts = append(s.Lifts, valuecheck.TimeRange{Start: liftStarts[i], End: liftEnds[i]})
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("value check siblings rows: %w", err)
	}
	return out, nil
}

// loadValueCheckSiblings summarises each sibling (valuecheck.SummariseSibling:
// cleaned GPS distance, GPS quality, recording fingerprint and elevation
// band), using the window context its key carries. Siblings without stream
// rows are left out.
func loadValueCheckSiblings(ctx context.Context, q Querier, keys []ValueCheckSiblingKey) ([]valuecheck.Sibling, error) {
	var out []valuecheck.Sibling
	for _, sk := range keys {
		points, err := loadValueCheckStream(ctx, q, sk.ActivityID, sk.pointCount)
		if err != nil {
			return nil, err
		}
		if len(points) == 0 {
			continue
		}
		sin := valuecheck.Input{
			Points: points, Start: sk.StartedAt, End: sk.EndedAt,
			Paused: sk.Paused, Lifts: sk.Lifts, WindowEdited: sk.WindowEdited,
		}
		// The elevation_source mirror (written with the elevation decision)
		// says whether the sibling's stored altitude came from the DEM.
		file := valuecheck.FileValues{ElevationGainM: sk.FileGainM, ElevationLossM: sk.FileLossM}
		out = append(out, valuecheck.SummariseSibling(sk.ActivityID, sin, sk.RecordingDeviceID, sk.AltitudeIsDEM, file))
	}
	return out, nil
}

// ValueCheckCache stores the last check result of an activity with the
// hash of its input. It holds only regenerable data and sits behind an
// interface so it can move to a shared cache later.
type ValueCheckCache interface {
	// Get returns the cached hash and result; ok is false without an entry.
	Get(ctx context.Context, q Querier, activityID string) (hash string, res valuecheck.Result, ok bool, err error)
	// Put stores (replaces) the entry of an activity.
	Put(ctx context.Context, q Querier, activityID, userID, hash string, res valuecheck.Result) error
}

// PgValueCheckCache is the ValueCheckCache on activity_value_check_cache.
type PgValueCheckCache struct{}

var _ ValueCheckCache = PgValueCheckCache{}

// Get implements ValueCheckCache.
func (PgValueCheckCache) Get(ctx context.Context, q Querier, activityID string) (string, valuecheck.Result, bool, error) {
	var hash string
	var raw []byte
	err := q.QueryRow(ctx, `
		SELECT input_hash, result FROM activity_value_check_cache WHERE activity_id = $1`,
		activityID).Scan(&hash, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", valuecheck.Result{}, false, nil
	}
	if err != nil {
		return "", valuecheck.Result{}, false, fmt.Errorf("value check cache get: %w", err)
	}
	var res valuecheck.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", valuecheck.Result{}, false, fmt.Errorf("value check cache decode: %w", err)
	}
	return hash, res, true, nil
}

// Put implements ValueCheckCache.
func (PgValueCheckCache) Put(ctx context.Context, q Querier, activityID, userID, hash string, res valuecheck.Result) error {
	raw, err := json.Marshal(res)
	if err != nil {
		return fmt.Errorf("value check cache encode: %w", err)
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO activity_value_check_cache (activity_id, user_id, input_hash, result, computed_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (activity_id) DO UPDATE
		SET user_id = EXCLUDED.user_id,
		    input_hash = EXCLUDED.input_hash,
		    result = EXCLUDED.result,
		    computed_at = EXCLUDED.computed_at`,
		activityID, userID, hash, raw); err != nil {
		return fmt.Errorf("value check cache put: %w", err)
	}
	return nil
}

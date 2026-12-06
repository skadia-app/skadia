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
	ActivityID string `json:"id"`
	StreamsRev int64  `json:"streams_rev"`
	StartedAt  string `json:"started_at"`
	EndedAt    string `json:"ended_at"`
	DeviceID   string `json:"device_id"`
	DEM        bool   `json:"altitude_is_dem"`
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
	IsManual           bool           `json:"is_manual"`
	IsVirtual          bool           `json:"is_virtual"`
	IsIndoor           bool           `json:"is_indoor"`
	WaterSport         bool           `json:"water_sport"`
	OpenWater          bool           `json:"open_water"`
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
		IsManual:           k.Flags.IsManual,
		IsVirtual:          k.Flags.IsVirtual,
		IsIndoor:           k.Flags.IsIndoor,
		WaterSport:         k.Flags.WaterSport,
		OpenWater:          k.Flags.OpenWater,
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
// back to the elapsed time is passed as nil); altitudeIsDEM marks stored
// altitude rewritten from the elevation model.
func ValueCheckKeyTx(ctx context.Context, q Querier, activityID string, file valuecheck.FileValues, altitudeIsDEM bool) (ValueCheckKey, error) {
	k := ValueCheckKey{
		AlgorithmVersion: valuecheck.AlgorithmVersion,
		File:             file,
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
		       EXISTS (SELECT 1 FROM activities c WHERE c.parent_id = a.id),
		       EXISTS (SELECT 1 FROM activity_sensors s
		               WHERE s.activity_id = a.id AND s.antplus_device_type = ANY($2))
		FROM activities a
		WHERE a.id = $1`, activityID, valueCheckSensorTypes).Scan(
		&k.StreamsRev, &k.Start, &endedAt, &elapsed,
		&k.SportType, &k.SubType,
		&k.Flags.IsManual, &k.Flags.IsVirtual, &k.Flags.IsIndoor,
		&deviceID, &k.Flags.MultisportParent, &k.Flags.DistanceFromSensor)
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
	points, err := loadValueCheckStream(ctx, tx, activityID)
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
	sibs, err := loadValueCheckSiblings(ctx, tx, k.Siblings)
	if err != nil {
		return valuecheck.CheckInput{}, k, err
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

func loadValueCheckStream(ctx context.Context, q Querier, activityID string) ([]model.StreamPoint, error) {
	rows, err := q.Query(ctx, `SELECT time, lat, lng, altitude_m, speed_ms, distance_m, gps_accuracy_m FROM activity_streams WHERE activity_id = $1 ORDER BY time ASC, distance_m ASC NULLS LAST`, activityID)
	if err != nil {
		return nil, fmt.Errorf("value check stream query: %w", err)
	}
	defer rows.Close()
	var out []model.StreamPoint
	for rows.Next() {
		var p model.StreamPoint
		if err := rows.Scan(&p.Time, &p.Lat, &p.Lng, &p.AltitudeM, &p.SpeedMS, &p.DistanceM, &p.GpsAccuracyM); err != nil {
			return nil, fmt.Errorf("value check stream scan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("value check stream rows: %w", err)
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

// loadValueCheckWindowContext reads the timer pauses, the non-rejected lift
// segments and whether a trim or split set the window of one activity.
func loadValueCheckWindowContext(ctx context.Context, q Querier, activityID string, windowEnd time.Time) (paused, lifts []valuecheck.TimeRange, edited bool, err error) {
	evRows, err := q.Query(ctx, `
		SELECT timestamp, event_type
		FROM activity_events
		WHERE activity_id = $1 AND event = $2
		ORDER BY timestamp`, activityID, valueCheckEventTimer)
	if err != nil {
		return nil, nil, false, fmt.Errorf("value check events query: %w", err)
	}
	var evs []valueCheckTimerEvent
	for evRows.Next() {
		var e valueCheckTimerEvent
		if err := evRows.Scan(&e.At, &e.EventType); err != nil {
			evRows.Close()
			return nil, nil, false, fmt.Errorf("value check events scan: %w", err)
		}
		evs = append(evs, e)
	}
	evRows.Close()
	if err := evRows.Err(); err != nil {
		return nil, nil, false, fmt.Errorf("value check events rows: %w", err)
	}
	paused = valueCheckPauseRanges(evs, windowEnd)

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
// recording group, at most valueCheckMaxSiblings, in id order.
func loadValueCheckSiblingKeys(ctx context.Context, q Querier, activityID string) ([]ValueCheckSiblingKey, error) {
	rows, err := q.Query(ctx, `
		SELECT a.id::text, a.streams_rev, a.started_at, a.ended_at, a.recording_device_id::text,
		       COALESCE(a.elevation_source = 'dem', false)
		FROM recording_group_members m1
		JOIN recording_group_members m2 ON m2.group_id = m1.group_id AND m2.activity_id <> m1.activity_id
		JOIN activities a ON a.id = m2.activity_id
		WHERE m1.activity_id = $1 AND NOT m2.is_fused
		ORDER BY m2.activity_id
		LIMIT $2`, activityID, valueCheckMaxSiblings)
	if err != nil {
		return nil, fmt.Errorf("value check siblings query: %w", err)
	}
	defer rows.Close()
	var out []ValueCheckSiblingKey
	for rows.Next() {
		var s ValueCheckSiblingKey
		var ended *time.Time
		var dev *string
		if err := rows.Scan(&s.ActivityID, &s.StreamsRev, &s.StartedAt, &ended, &dev, &s.AltitudeIsDEM); err != nil {
			return nil, fmt.Errorf("value check siblings scan: %w", err)
		}
		if ended != nil {
			s.EndedAt = *ended
		}
		if dev != nil {
			s.RecordingDeviceID = *dev
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("value check siblings rows: %w", err)
	}
	return out, nil
}

// loadValueCheckSiblings summarises each sibling with its own cleaned GPS
// distance, GPS quality and recording fingerprint. Siblings without stream
// rows are left out.
func loadValueCheckSiblings(ctx context.Context, q Querier, keys []ValueCheckSiblingKey) ([]valuecheck.Sibling, error) {
	var out []valuecheck.Sibling
	for _, sk := range keys {
		points, err := loadValueCheckStream(ctx, q, sk.ActivityID)
		if err != nil {
			return nil, err
		}
		if len(points) == 0 {
			continue
		}
		paused, lifts, edited, err := loadValueCheckWindowContext(ctx, q, sk.ActivityID, sk.EndedAt)
		if err != nil {
			return nil, err
		}
		sin := valuecheck.Input{
			Points: points, Start: sk.StartedAt, End: sk.EndedAt,
			Paused: paused, Lifts: lifts, WindowEdited: edited,
		}
		// The elevation_source mirror (written with the elevation decision)
		// says whether the sibling's stored altitude came from the DEM.
		d := valuecheck.CleanGPSDistance(sin, valuecheck.MotionOptionsFor(valuecheck.DeriveElevation(sin, sk.AltitudeIsDEM)))
		gq := valuecheck.AssessGPS(sin, d)
		out = append(out, valuecheck.Sibling{
			ActivityID:   sk.ActivityID,
			GPSDistanceM: d.TotalM,
			GPSBridgedM:  d.BridgedM,
			GPSQuality:   gq.Tier,
			GPSCoverage:  gq.Coverage,
			Recording:    valuecheck.Fingerprint(sin, sk.RecordingDeviceID),
			Span:         valuecheck.TimeRange{Start: sin.Start, End: sin.End},
		})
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

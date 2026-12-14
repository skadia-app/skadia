package database

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Synthetic position far from any real data.
const (
	vcTestLat = -51.3
	vcTestLng = -141.7
)

var vcBase = time.Date(2031, 3, 4, 8, 0, 0, 0, time.UTC)

func vcAt(s int) time.Time { return vcBase.Add(time.Duration(s) * time.Second) }

func TestValueCheckPauseRanges(t *testing.T) {
	base := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	ev := func(s int, typ int16) valueCheckTimerEvent { return valueCheckTimerEvent{At: at(s), EventType: typ} }

	t.Run("stop and start", func(t *testing.T) {
		got := valueCheckPauseRanges([]valueCheckTimerEvent{ev(0, 0), ev(100, 4), ev(160, 0), ev(300, 1), ev(330, 0)}, at(400))
		want := []valuecheck.TimeRange{{Start: at(100), End: at(160)}, {Start: at(300), End: at(330)}}
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("got %v want %v", got, want)
		}
	})
	t.Run("repeated stop keeps earliest", func(t *testing.T) {
		got := valueCheckPauseRanges([]valueCheckTimerEvent{ev(50, 1), ev(60, 4), ev(90, 0)}, at(400))
		if len(got) != 1 || got[0].Start != at(50) || got[0].End != at(90) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("trailing stop runs to window end", func(t *testing.T) {
		got := valueCheckPauseRanges([]valueCheckTimerEvent{ev(0, 0), ev(200, 4)}, at(260))
		if len(got) != 1 || got[0].Start != at(200) || got[0].End != at(260) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("trailing stop without window end is dropped", func(t *testing.T) {
		if got := valueCheckPauseRanges([]valueCheckTimerEvent{ev(200, 4)}, time.Time{}); len(got) != 0 {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("start without stop and zero-length ignored", func(t *testing.T) {
		if got := valueCheckPauseRanges([]valueCheckTimerEvent{ev(0, 0), ev(10, 1), ev(10, 0)}, at(100)); len(got) != 0 {
			t.Fatalf("got %v", got)
		}
	})
}

//go:fix inline
func vcF(x float64) *float64 { return new(x) }

func vcBaseKey() ValueCheckKey {
	return ValueCheckKey{
		AlgorithmVersion: valuecheck.AlgorithmVersion,
		StreamsRev:       3,
		Start:            vcAt(0),
		End:              vcAt(3600),
		ElapsedS:         new(float64(3600)),
		Paused:           []valuecheck.TimeRange{{Start: vcAt(100), End: vcAt(160)}},
		Lifts:            []valuecheck.TimeRange{{Start: vcAt(1000), End: vcAt(1300)}},
		File: valuecheck.FileValues{
			DistanceM: new(float64(10000)), ElevationGainM: new(float64(300)), ElevationLossM: new(float64(290)), MovingTimeS: new(float64(3400)),
		},
		SportType:     "running",
		SubType:       "trail",
		DeviceID:      "00000000-0000-4000-8000-000000000001",
		LiftInclusion: valuecheck.LiftsUnknown,
		Siblings: []ValueCheckSiblingKey{{
			ActivityID: "00000000-0000-4000-8000-0000000000a1", StreamsRev: 1,
			StartedAt: vcAt(0), EndedAt: vcAt(3600), RecordingDeviceID: "00000000-0000-4000-8000-000000000002",
		}},
	}
}

func TestValueCheckKeyHash(t *testing.T) {
	base := vcBaseKey()
	h0 := base.Hash()
	if len(h0) != 64 {
		t.Fatalf("hash %q is not hex sha256", h0)
	}

	t.Run("equal inputs give equal hashes", func(t *testing.T) {
		same := vcBaseKey()
		// The same instants in another location are the same input.
		loc := time.FixedZone("synthetic", 5*3600)
		same.Start = same.Start.In(loc)
		same.Paused = []valuecheck.TimeRange{{Start: vcAt(100).In(loc), End: vcAt(160).In(loc)}}
		same.Siblings[0].StartedAt = same.Siblings[0].StartedAt.In(loc)
		// An empty list is the same input as none.
		same.Siblings[0].Paused = []valuecheck.TimeRange{}
		if got := same.Hash(); got != h0 {
			t.Fatalf("hash changed for equal input: %s vs %s", got, h0)
		}
	})

	cases := []struct {
		name string
		mut  func(k *ValueCheckKey)
	}{
		{"algorithm version", func(k *ValueCheckKey) { k.AlgorithmVersion++ }},
		{"streams rev", func(k *ValueCheckKey) { k.StreamsRev++ }},
		{"start", func(k *ValueCheckKey) { k.Start = vcAt(1) }},
		{"end", func(k *ValueCheckKey) { k.End = vcAt(3599) }},
		{"end unset", func(k *ValueCheckKey) { k.End = time.Time{} }},
		{"elapsed", func(k *ValueCheckKey) { k.ElapsedS = new(float64(3601)) }},
		{"elapsed nil", func(k *ValueCheckKey) { k.ElapsedS = nil }},
		{"pause moved", func(k *ValueCheckKey) { k.Paused[0].End = vcAt(161) }},
		{"pause added", func(k *ValueCheckKey) {
			k.Paused = append(k.Paused, valuecheck.TimeRange{Start: vcAt(200), End: vcAt(210)})
		}},
		{"pauses removed", func(k *ValueCheckKey) { k.Paused = nil }},
		{"lift moved", func(k *ValueCheckKey) { k.Lifts[0].Start = vcAt(999) }},
		{"lifts removed", func(k *ValueCheckKey) { k.Lifts = nil }},
		{"window edited", func(k *ValueCheckKey) { k.WindowEdited = true }},
		{"file distance", func(k *ValueCheckKey) { k.File.DistanceM = new(10000.5) }},
		{"file distance nil", func(k *ValueCheckKey) { k.File.DistanceM = nil }},
		{"file gain", func(k *ValueCheckKey) { k.File.ElevationGainM = new(float64(301)) }},
		{"file moving time derived", func(k *ValueCheckKey) { k.File.MovingTimeDerived = true }},
		{"swim", func(k *ValueCheckKey) { k.Flags.Swim = true }},
		{"untyped swim", func(k *ValueCheckKey) { k.Flags.SwimUntyped = true }},
		{"pool swim", func(k *ValueCheckKey) { k.Flags.PoolSwim = true }},
		{"file elevation platform", func(k *ValueCheckKey) { k.File.ElevationPlatform = true }},
		{"file loss", func(k *ValueCheckKey) { k.File.ElevationLossM = new(float64(291)) }},
		{"file moving time", func(k *ValueCheckKey) { k.File.MovingTimeS = new(float64(3401)) }},
		{"file moving time fallback nil", func(k *ValueCheckKey) { k.File.MovingTimeS = nil }},
		{"manual", func(k *ValueCheckKey) { k.Flags.IsManual = true }},
		{"virtual", func(k *ValueCheckKey) { k.Flags.IsVirtual = true }},
		{"indoor", func(k *ValueCheckKey) { k.Flags.IsIndoor = true }},
		{"water sport", func(k *ValueCheckKey) { k.Flags.WaterSport = true }},
		{"open water", func(k *ValueCheckKey) { k.Flags.OpenWater = true }},
		{"multisport parent", func(k *ValueCheckKey) { k.Flags.MultisportParent = true }},
		{"distance from sensor", func(k *ValueCheckKey) { k.Flags.DistanceFromSensor = true }},
		{"sport type", func(k *ValueCheckKey) { k.SportType = "walking" }},
		{"sub type", func(k *ValueCheckKey) { k.SubType = "street" }},
		{"device", func(k *ValueCheckKey) { k.DeviceID = "" }},
		{"altitude dem", func(k *ValueCheckKey) { k.AltitudeIsDEM = true }},
		{"lift inclusion", func(k *ValueCheckKey) { k.LiftInclusion = valuecheck.LiftsIncluded }},
		{"sibling id", func(k *ValueCheckKey) { k.Siblings[0].ActivityID = "00000000-0000-4000-8000-0000000000a2" }},
		{"sibling streams rev", func(k *ValueCheckKey) { k.Siblings[0].StreamsRev++ }},
		{"sibling start", func(k *ValueCheckKey) { k.Siblings[0].StartedAt = vcAt(5) }},
		{"sibling end", func(k *ValueCheckKey) { k.Siblings[0].EndedAt = vcAt(3500) }},
		{"sibling device", func(k *ValueCheckKey) { k.Siblings[0].RecordingDeviceID = "" }},
		{"sibling altitude dem", func(k *ValueCheckKey) { k.Siblings[0].AltitudeIsDEM = true }},
		{"sibling pause", func(k *ValueCheckKey) {
			k.Siblings[0].Paused = []valuecheck.TimeRange{{Start: vcAt(100), End: vcAt(160)}}
		}},
		{"sibling lift", func(k *ValueCheckKey) {
			k.Siblings[0].Lifts = []valuecheck.TimeRange{{Start: vcAt(1000), End: vcAt(1300)}}
		}},
		{"sibling window edited", func(k *ValueCheckKey) { k.Siblings[0].WindowEdited = true }},
		{"sibling file gain", func(k *ValueCheckKey) { k.Siblings[0].FileGainM = new(1.0) }},
		{"sibling file loss", func(k *ValueCheckKey) { k.Siblings[0].FileLossM = new(1.0) }},
		{"sibling removed", func(k *ValueCheckKey) { k.Siblings = nil }},
	}
	seen := map[string]string{h0: "base"}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k := vcBaseKey()
			c.mut(&k)
			h := k.Hash()
			if h == h0 {
				t.Fatalf("hash unchanged")
			}
			if other, dup := seen[h]; dup {
				t.Fatalf("hash equals the hash of %q", other)
			}
			seen[h] = c.name
		})
	}
}

// --- DB fixtures ---------------------------------------------------------

type vcActivity struct {
	sport, subType          string
	start, end              time.Time
	elapsed                 *int32
	manual, virtual, indoor bool
	deviceID, parentID      string
	elevationSource         string
}

func vcUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	var userID string
	username := "value-check-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func vcDevice(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO devices (user_id, type) VALUES ($1, 'recorder') RETURNING id`, userID).Scan(&id); err != nil {
		t.Fatalf("insert device: %v", err)
	}
	return id
}

func vcInsertActivity(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID string, a vcActivity) string {
	t.Helper()
	if a.sport == "" {
		a.sport = "running"
	}
	if a.start.IsZero() {
		a.start = vcAt(0)
	}
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, sub_type, started_at, ended_at, elapsed_time_s,
		                        is_manual_entry, is_virtual, is_indoor, recording_device_id, parent_id,
		                        elevation_source)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8, $9,
		        NULLIF($10, '')::uuid, NULLIF($11, '')::uuid, NULLIF($12, ''))
		RETURNING id`,
		userID, a.sport, a.subType, a.start, nullTime(a.end), a.elapsed,
		a.manual, a.virtual, a.indoor, a.deviceID, a.parentID, a.elevationSource).Scan(&id); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return id
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// vcStreamRow is one stored stream row; dist nil stores NULL.
type vcStreamRow struct {
	s    int
	dist *float64
	seed int
}

func vcInsertStream(t *testing.T, ctx context.Context, pool *pgxpool.Pool, activityID string, rows []vcStreamRow) {
	t.Helper()
	for _, r := range rows {
		lat := vcTestLat + float64(r.seed)*0.0001
		lng := vcTestLng + float64(r.seed)*0.0001
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_streams (time, activity_id, lat, lng, altitude_m, speed_ms, distance_m, gps_accuracy_m)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			vcAt(r.s), activityID, lat, lng, 100.0+float64(r.seed), 3.0, r.dist, int16(4)); err != nil {
			t.Fatalf("insert stream row: %v", err)
		}
	}
}

// vcTrack returns n rows one second apart starting at second from, moving
// steadily north.
func vcTrack(from, n int) []vcStreamRow {
	rows := make([]vcStreamRow, n)
	for i := range rows {
		rows[i] = vcStreamRow{s: from + i, dist: new(float64(i) * 11), seed: i}
	}
	return rows
}

func vcLoad(t *testing.T, ctx context.Context, pool *pgxpool.Pool, activityID string, file valuecheck.FileValues, dem bool) (valuecheck.CheckInput, ValueCheckKey) {
	t.Helper()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only
	ci, k, err := LoadValueCheckInputTx(ctx, tx, activityID, file, dem)
	if err != nil {
		t.Fatalf("LoadValueCheckInputTx: %v", err)
	}
	k2, err := ValueCheckKeyTx(ctx, tx, activityID, file, dem)
	if err != nil {
		t.Fatalf("ValueCheckKeyTx: %v", err)
	}
	if k.Hash() != k2.Hash() {
		t.Fatalf("ValueCheckKeyTx hash differs from the loader's key")
	}
	return ci, k
}

// --- DB tests ------------------------------------------------------------

func TestLoadValueCheckInput_StreamWindowAndContext(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := vcUser(t, ctx, pool)
	deviceID := vcDevice(t, ctx, pool, userID)
	id := vcInsertActivity(t, ctx, pool, userID, vcActivity{
		start: vcAt(10), end: vcAt(50), elapsed: new(int32(40)), deviceID: deviceID,
	})

	// Rows outside the window (5, 55) and three rows sharing second 30,
	// inserted out of device order.
	vcInsertStream(t, ctx, pool, id, []vcStreamRow{
		{s: 55, dist: new(float64(500)), seed: 9},
		{s: 30, dist: nil, seed: 3},
		{s: 30, dist: new(float64(300)), seed: 2},
		{s: 5, dist: new(float64(0)), seed: 0},
		{s: 30, dist: new(float64(290)), seed: 1},
		{s: 20, dist: new(float64(200)), seed: 4},
	})
	// Timer: stop at 25, start at 35; a trailing stop at 45 runs to the end.
	for _, e := range []struct{ s, typ int }{{10, 0}, {25, 4}, {35, 0}, {45, 1}} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_events (activity_id, timestamp, event, event_type)
			VALUES ($1, $2, 0, $3)`, id, vcAt(e.s), e.typ); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
	// A non-timer event is ignored.
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_events (activity_id, timestamp, event, event_type)
		VALUES ($1, $2, 9, 1)`, id, vcAt(40)); err != nil {
		t.Fatalf("insert event: %v", err)
	}
	for _, l := range []struct {
		s, e     int
		rejected bool
	}{{12, 18, false}, {38, 42, true}} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, rejected_by_user)
			VALUES ($1, $2, $3, $4, 50, $5)`, id, vcAt(l.s), vcAt(l.e), l.e-l.s, l.rejected); err != nil {
			t.Fatalf("insert lift: %v", err)
		}
	}

	file := valuecheck.FileValues{DistanceM: new(float64(1234)), MovingTimeS: nil}
	ci, k := vcLoad(t, ctx, pool, id, file, true)

	wantOrder := []int{0, 4, 1, 2, 3, 9} // seeds by time ASC, distance ASC NULLS LAST
	if len(ci.Points) != len(wantOrder) {
		t.Fatalf("points = %d, want %d (rows outside the window must be loaded)", len(ci.Points), len(wantOrder))
	}
	for i, seed := range wantOrder {
		wantLat := vcTestLat + float64(seed)*0.0001
		if ci.Points[i].Lat == nil || *ci.Points[i].Lat != wantLat {
			t.Errorf("point %d lat = %v, want seed %d", i, ci.Points[i].Lat, seed)
		}
	}
	if ci.Points[0].GpsAccuracyM == nil || ci.Points[0].SpeedMS == nil || ci.Points[0].AltitudeM == nil {
		t.Errorf("point columns not loaded: %+v", ci.Points[0])
	}
	if !ci.Start.Equal(vcAt(10)) || !ci.End.Equal(vcAt(50)) {
		t.Errorf("window = %v..%v", ci.Start, ci.End)
	}
	wantPaused := []valuecheck.TimeRange{{Start: vcAt(25), End: vcAt(35)}, {Start: vcAt(45), End: vcAt(50)}}
	if !vcRangesEqual(ci.Paused, wantPaused) {
		t.Errorf("paused = %v, want %v", ci.Paused, wantPaused)
	}
	if !vcRangesEqual(ci.Lifts, []valuecheck.TimeRange{{Start: vcAt(12), End: vcAt(18)}}) {
		t.Errorf("lifts = %v", ci.Lifts)
	}
	if ci.WindowEdited {
		t.Errorf("WindowEdited without edits")
	}
	if ci.ElapsedS == nil || *ci.ElapsedS != 40 {
		t.Errorf("ElapsedS = %v", ci.ElapsedS)
	}
	if ci.DeviceID != deviceID || k.DeviceID != deviceID {
		t.Errorf("DeviceID = %q", ci.DeviceID)
	}
	if !ci.AltitudeIsDEM || ci.LiftInclusion != valuecheck.LiftsUnknown {
		t.Errorf("AltitudeIsDEM=%t LiftInclusion=%q", ci.AltitudeIsDEM, ci.LiftInclusion)
	}
	if !reflect.DeepEqual(ci.File, file) {
		t.Errorf("File = %+v", ci.File)
	}
	if k.SportType != "running" || k.AlgorithmVersion != valuecheck.AlgorithmVersion {
		t.Errorf("key = %+v", k)
	}

	// A trim marks the window as edited and changes the key.
	h := k.Hash()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_edits (activity_id, user_id, edit_type) VALUES ($1, $2, 'trim')`, id, userID); err != nil {
		t.Fatalf("insert edit: %v", err)
	}
	ci, k = vcLoad(t, ctx, pool, id, file, true)
	if !ci.WindowEdited || k.Hash() == h {
		t.Fatalf("trim: WindowEdited=%t, hash changed=%t", ci.WindowEdited, k.Hash() != h)
	}

	// A stream rewrite changes the key through streams_rev.
	h = k.Hash()
	if err := BumpStreamsRevTx(ctx, pool, id); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if _, k = vcLoad(t, ctx, pool, id, file, true); k.Hash() == h {
		t.Fatalf("streams_rev bump did not change the key")
	}

	// Rejecting the remaining lift changes the key.
	h = k.Hash()
	if _, err := pool.Exec(ctx, `UPDATE activity_lift_candidates SET rejected_by_user = true WHERE activity_id = $1`, id); err != nil {
		t.Fatalf("reject lift: %v", err)
	}
	if ci, k = vcLoad(t, ctx, pool, id, file, true); k.Hash() == h || len(ci.Lifts) != 0 {
		t.Fatalf("lift rejection: lifts=%v hash changed=%t", ci.Lifts, k.Hash() != h)
	}

	// Unchanged state gives the same key.
	if _, k2 := vcLoad(t, ctx, pool, id, file, true); k2.Hash() != k.Hash() {
		t.Fatalf("key not stable")
	}
}

func vcRangesEqual(a, b []valuecheck.TimeRange) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Start.Equal(b[i].Start) || !a[i].End.Equal(b[i].End) {
			return false
		}
	}
	return true
}

func TestLoadValueCheckInput_Flags(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := vcUser(t, ctx, pool)

	type setup struct {
		act     vcActivity
		sensors []string
		child   bool
	}
	cases := []struct {
		name string
		s    setup
		want valuecheck.ActivityFlags
	}{
		{"plain run", setup{act: vcActivity{sport: "running"}}, valuecheck.ActivityFlags{}},
		{"manual", setup{act: vcActivity{manual: true}}, valuecheck.ActivityFlags{IsManual: true}},
		{"virtual", setup{act: vcActivity{sport: "cycling", virtual: true}}, valuecheck.ActivityFlags{IsVirtual: true}},
		{"indoor", setup{act: vcActivity{indoor: true}}, valuecheck.ActivityFlags{IsIndoor: true}},
		{"pool swim", setup{act: vcActivity{sport: "swimming", subType: "lap_swimming"}},
			valuecheck.ActivityFlags{WaterSport: true, Swim: true, PoolSwim: true}},
		{"open water swim", setup{act: vcActivity{sport: "swimming", subType: "open_water"}},
			valuecheck.ActivityFlags{WaterSport: true, OpenWater: true, Swim: true}},
		{"swim without a sub type", setup{act: vcActivity{sport: "swimming"}},
			valuecheck.ActivityFlags{WaterSport: true, Swim: true, SwimUntyped: true}},
		{"kayaking is a water sport", setup{act: vcActivity{sport: "kayaking"}},
			valuecheck.ActivityFlags{WaterSport: true}},
		{"track run", setup{act: vcActivity{sport: "running", subType: "track"}},
			valuecheck.ActivityFlags{DistanceFromSensor: true}},
		{"speed sensor", setup{act: vcActivity{sport: "cycling"}, sensors: []string{"heart_rate", "bike_speed"}},
			valuecheck.ActivityFlags{DistanceFromSensor: true}},
		{"speed cadence sensor", setup{act: vcActivity{sport: "cycling"}, sensors: []string{"bike_speed_cadence"}},
			valuecheck.ActivityFlags{DistanceFromSensor: true}},
		{"foot pod", setup{act: vcActivity{sport: "running"}, sensors: []string{"stride_speed_distance"}},
			valuecheck.ActivityFlags{DistanceFromSensor: true}},
		{"other sensors only", setup{act: vcActivity{sport: "cycling"}, sensors: []string{"heart_rate", "bike_power", "bike_cadence"}},
			valuecheck.ActivityFlags{}},
		{"multisport parent", setup{act: vcActivity{sport: "multisport"}, child: true},
			valuecheck.ActivityFlags{MultisportParent: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := vcInsertActivity(t, ctx, pool, userID, c.s.act)
			for i, typ := range c.s.sensors {
				if _, err := pool.Exec(ctx, `
					INSERT INTO activity_sensors (activity_id, device_index, source_type, antplus_device_type)
					VALUES ($1, $2, 'antplus', $3)`, id, i, typ); err != nil {
					t.Fatalf("insert sensor: %v", err)
				}
			}
			if c.s.child {
				vcInsertActivity(t, ctx, pool, userID, vcActivity{parentID: id})
			}
			ci, k := vcLoad(t, ctx, pool, id, valuecheck.FileValues{}, false)
			if ci.Flags != c.want {
				t.Fatalf("flags = %+v, want %+v", ci.Flags, c.want)
			}
			if k.Flags != c.want {
				t.Fatalf("key flags = %+v, want %+v", k.Flags, c.want)
			}
		})
	}

	t.Run("a child is not a parent", func(t *testing.T) {
		parent := vcInsertActivity(t, ctx, pool, userID, vcActivity{sport: "multisport"})
		child := vcInsertActivity(t, ctx, pool, userID, vcActivity{parentID: parent})
		if ci, _ := vcLoad(t, ctx, pool, child, valuecheck.FileValues{}, false); ci.Flags.MultisportParent {
			t.Fatalf("child flagged as multisport parent")
		}
	})
}

func TestLoadValueCheckInput_Siblings(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := vcUser(t, ctx, pool)
	devA := vcDevice(t, ctx, pool, userID)
	devB := vcDevice(t, ctx, pool, userID)

	own := vcInsertActivity(t, ctx, pool, userID, vcActivity{start: vcAt(0), end: vcAt(120), deviceID: devA})
	vcInsertStream(t, ctx, pool, own, vcTrack(0, 120))

	var groupID string
	if err := pool.QueryRow(ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, userID).Scan(&groupID); err != nil {
		t.Fatalf("insert group: %v", err)
	}
	// Six other members: one fused, five not; one without stream rows.
	var members []string
	for i := range 6 {
		id := vcInsertActivity(t, ctx, pool, userID, vcActivity{start: vcAt(0), end: vcAt(120), deviceID: devB})
		members = append(members, id)
		if i != 1 {
			vcInsertStream(t, ctx, pool, id, vcTrack(0, 120))
		}
	}
	// One statement: a group with fewer than two members is dissolved by
	// trigger.
	if _, err := pool.Exec(ctx, `
		INSERT INTO recording_group_members (group_id, activity_id, is_fused)
		SELECT $1, m.id, m.id = $3::uuid
		FROM unnest($2::uuid[]) AS m(id)`,
		groupID, append([]string{own}, members...), members[0]); err != nil {
		t.Fatalf("insert members: %v", err)
	}
	nonFused := members[1:]
	var wantIDs []string
	if err := pool.QueryRow(ctx, `
		SELECT array_agg(id::text ORDER BY id) FROM (
			SELECT id FROM activities WHERE id = ANY($1::uuid[]) ORDER BY id LIMIT 4) s`,
		nonFused).Scan(&wantIDs); err != nil {
		t.Fatalf("expected ids: %v", err)
	}

	// The sibling's file elevation, when its device reported it: from its
	// columns without a decision row (a FIT file), from the row's file
	// values with one (even when the columns differ). A total the parser
	// counted is left out, with a row or by the format's default.
	fileGain := map[string]*float64{wantIDs[0]: new(321.0), wantIDs[2]: new(432.0)}
	fileLoss := map[string]*float64{wantIDs[0]: new(301.0)}
	for _, u := range []struct {
		id, format string
	}{{wantIDs[0], "fit"}, {wantIDs[1], "gpx"}, {wantIDs[2], "fit"}, {wantIDs[3], "fit"}} {
		if _, err := pool.Exec(ctx, `UPDATE activities SET elevation_gain_m = 321, elevation_loss_m = 301, original_file_format = $2
		                             WHERE id = $1`, u.id, u.format); err != nil {
			t.Fatalf("set sibling columns: %v", err)
		}
	}
	for _, r := range []struct {
		id, origin string
		gain       float64
	}{{wantIDs[2], "device_session", 432}, {wantIDs[3], "parser_derived", 543}} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_value_decisions (activity_id, user_id, metric, file_value, file_origin)
			VALUES ($1, $2, 'elevation', $3, $4)`, r.id, userID, r.gain, r.origin); err != nil {
			t.Fatalf("insert sibling decision row: %v", err)
		}
	}

	ci, k := vcLoad(t, ctx, pool, own, valuecheck.FileValues{}, false)
	if len(k.Siblings) != 4 {
		t.Fatalf("key siblings = %d, want cap 4", len(k.Siblings))
	}
	for _, s := range k.Siblings {
		if !floatPtrEqual(s.FileGainM, fileGain[s.ActivityID]) || !floatPtrEqual(s.FileLossM, fileLoss[s.ActivityID]) {
			t.Errorf("sibling %s file elevation = %v/%v, want %v/%v", s.ActivityID, s.FileGainM, s.FileLossM, fileGain[s.ActivityID], fileLoss[s.ActivityID])
		}
	}
	for _, s := range ci.Siblings {
		if a := s.Altitude; a != nil && !floatPtrEqual(a.FileGainM, fileGain[s.ActivityID]) {
			t.Errorf("sibling %s summary file gain = %v, want %v", s.ActivityID, a.FileGainM, fileGain[s.ActivityID])
		}
	}
	for i, s := range k.Siblings {
		if s.ActivityID != wantIDs[i] {
			t.Errorf("sibling %d = %s, want %s", i, s.ActivityID, wantIDs[i])
		}
		if s.ActivityID == members[0] {
			t.Errorf("fused member loaded as sibling")
		}
		if s.RecordingDeviceID != devB || !s.StartedAt.Equal(vcAt(0)) || !s.EndedAt.Equal(vcAt(120)) {
			t.Errorf("sibling key %d = %+v", i, s)
		}
	}
	wantLoaded := 0
	for _, id := range wantIDs {
		if id != members[1] {
			wantLoaded++
		}
	}
	if len(ci.Siblings) != wantLoaded {
		t.Fatalf("loaded siblings = %d, want %d (members without rows are skipped)", len(ci.Siblings), wantLoaded)
	}
	for _, s := range ci.Siblings {
		if s.ActivityID == members[1] {
			t.Errorf("sibling without stream rows loaded")
		}
		if s.GPSDistanceM <= 0 || s.Recording.DeviceID != devB || len(s.Recording.Timestamps) != 120 {
			t.Errorf("sibling summary = dist %.1f device %q timestamps %d", s.GPSDistanceM, s.Recording.DeviceID, len(s.Recording.Timestamps))
		}
		if !s.Span.Start.Equal(vcAt(0)) || !s.Span.End.Equal(vcAt(120)) {
			t.Errorf("sibling span = %+v", s.Span)
		}
		// The sibling's own elevation band (its altitude rises 1 m per
		// second over 120 s).
		if a := s.Altitude; a == nil || a.DEM || a.GainM < 50 || a.LooseGainM < a.GainM {
			t.Errorf("sibling altitude = %+v", a)
		}
	}

	// A sibling's stream rewrite changes the key.
	h := k.Hash()
	if err := BumpStreamsRevTx(ctx, pool, wantIDs[0]); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if _, k = vcLoad(t, ctx, pool, own, valuecheck.FileValues{}, false); k.Hash() == h {
		t.Fatalf("sibling streams_rev bump did not change the key")
	}
}

func TestValueCheckCache_RoundTrip(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := vcUser(t, ctx, pool)
	id := vcInsertActivity(t, ctx, pool, userID, vcActivity{start: vcAt(0), end: vcAt(120)})
	vcInsertStream(t, ctx, pool, id, vcTrack(0, 120))

	var cache ValueCheckCache = PgValueCheckCache{}
	if _, _, ok, err := cache.Get(ctx, pool, id); err != nil || ok {
		t.Fatalf("empty cache: ok=%t err=%v", ok, err)
	}

	ci, k := vcLoad(t, ctx, pool, id, valuecheck.FileValues{DistanceM: new(float64(1300))}, false)
	res := valuecheck.Check(ci)
	if err := cache.Put(ctx, pool, id, userID, k.Hash(), res); err != nil {
		t.Fatalf("put: %v", err)
	}
	hash, got, ok, err := cache.Get(ctx, pool, id)
	if err != nil || !ok {
		t.Fatalf("get: ok=%t err=%v", ok, err)
	}
	if hash != k.Hash() {
		t.Errorf("hash = %s, want %s", hash, k.Hash())
	}
	if !reflect.DeepEqual(got, res) {
		t.Errorf("result changed in the round trip:\n got %+v\nwant %+v", got, res)
	}

	// Put replaces the entry.
	res2 := valuecheck.Result{AlgorithmVersion: valuecheck.AlgorithmVersion}
	if err := cache.Put(ctx, pool, id, userID, "other", res2); err != nil {
		t.Fatalf("second put: %v", err)
	}
	hash, got, ok, err = cache.Get(ctx, pool, id)
	if err != nil || !ok || hash != "other" || !reflect.DeepEqual(got, res2) {
		t.Fatalf("after replace: hash=%s ok=%t err=%v res=%+v", hash, ok, err, got)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_value_check_cache WHERE activity_id = $1`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d err=%v", n, err)
	}
}

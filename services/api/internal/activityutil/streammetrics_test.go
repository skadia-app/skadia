package activityutil

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

//go:fix inline
func fptr(v float64) *float64 { return new(v) }

// TestFillGaps_AllNilDistance — classic pre-2015 Garmin: no distance at all.
// Should derive cumulative distance from GPS.
func TestFillGaps_AllNilDistance(t *testing.T) {
	base := time.Date(2014, 6, 21, 14, 0, 0, 0, time.UTC)
	lat1, lng1 := 48.35, 10.90
	lat2, lng2 := 48.36, 10.91 // ~1.3 km away
	lat3, lng3 := 48.37, 10.92

	points := []model.StreamPoint{
		{Time: base, Lat: new(lat1), Lng: new(lng1)},
		{Time: base.Add(60 * time.Second), Lat: new(lat2), Lng: new(lng2)},
		{Time: base.Add(120 * time.Second), Lat: new(lat3), Lng: new(lng3)},
	}

	got := FillMissingDistanceAndSpeed(points)

	// First point should be 0
	if got[0].DistanceM == nil || *got[0].DistanceM != 0 {
		t.Errorf("point 0: want distance 0, got %v", got[0].DistanceM)
	}
	// Subsequent points should have increasing distance
	for i := 1; i < len(got); i++ {
		if got[i].DistanceM == nil {
			t.Fatalf("point %d: DistanceM is nil", i)
		}
		if *got[i].DistanceM <= *got[i-1].DistanceM {
			t.Errorf("point %d: distance not increasing: %f <= %f", i, *got[i].DistanceM, *got[i-1].DistanceM)
		}
	}
	// All should have speed
	for i := 1; i < len(got); i++ {
		if got[i].SpeedMS == nil {
			t.Errorf("point %d: SpeedMS is nil", i)
		}
	}
}

// TestFillGaps_AllHaveDistance — modern device: all points have distance.
// Should be a no-op.
func TestFillGaps_AllHaveDistance(t *testing.T) {
	base := time.Now()
	points := []model.StreamPoint{
		{Time: base, DistanceM: new(float64(0)), SpeedMS: new(5.0), Lat: new(48.0), Lng: new(10.0)},
		{Time: base.Add(time.Second), DistanceM: new(float64(500)), SpeedMS: new(5.0), Lat: new(48.01), Lng: new(10.01)},
		{Time: base.Add(2 * time.Second), DistanceM: new(float64(1000)), SpeedMS: new(5.0), Lat: new(48.02), Lng: new(10.02)},
	}

	got := FillMissingDistanceAndSpeed(points)

	// All original values preserved
	for i, p := range got {
		if *p.DistanceM != *points[i].DistanceM {
			t.Errorf("point %d: distance changed from %f to %f", i, *points[i].DistanceM, *p.DistanceM)
		}
	}
}

// TestFillGaps_MiddleGap — Szenario D: first and last sessions have distance,
// middle session does not. The gap should be filled with Haversine-derived values
// that bridge seamlessly from the last real value.
func TestFillGaps_MiddleGap(t *testing.T) {
	base := time.Now()
	lat, lng := 48.35, 10.90

	points := []model.StreamPoint{
		// Session 1: has distance
		{Time: base, DistanceM: new(float64(0)), Lat: new(lat), Lng: new(lng)},
		{Time: base.Add(10 * time.Second), DistanceM: new(float64(100)), Lat: new(lat + 0.001), Lng: new(lng)},
		// Session 2: NO distance (10h gap)
		{Time: base.Add(10 * time.Hour), Lat: new(lat + 0.01), Lng: new(lng + 0.01)},
		{Time: base.Add(10*time.Hour + 10*time.Second), Lat: new(lat + 0.02), Lng: new(lng + 0.01)},
		// Session 3: has distance again (resets from 0, but fixDistanceResets already ran)
		{Time: base.Add(17 * time.Hour), DistanceM: new(float64(5000)), Lat: new(lat + 0.05), Lng: new(lng + 0.02)},
		{Time: base.Add(17*time.Hour + 10*time.Second), DistanceM: new(float64(5100)), Lat: new(lat + 0.06), Lng: new(lng + 0.02)},
	}

	got := FillMissingDistanceAndSpeed(points)

	// Points 0,1 keep their real values
	if *got[0].DistanceM != 0 {
		t.Errorf("point 0: want 0, got %f", *got[0].DistanceM)
	}
	if *got[1].DistanceM != 100 {
		t.Errorf("point 1: want 100, got %f", *got[1].DistanceM)
	}
	// Points 2,3 should be filled — derived from last known (100m) + haversine
	if got[2].DistanceM == nil {
		t.Fatal("point 2: DistanceM should be filled")
	}
	if *got[2].DistanceM <= 100 {
		t.Errorf("point 2: should be > 100 (last real value), got %f", *got[2].DistanceM)
	}
	if got[3].DistanceM == nil {
		t.Fatal("point 3: DistanceM should be filled")
	}
	if *got[3].DistanceM <= *got[2].DistanceM {
		t.Errorf("point 3: should be > point 2")
	}
	// Points 4,5 keep their real values (5000, 5100) — NOT overwritten
	if *got[4].DistanceM != 5000 {
		t.Errorf("point 4: want 5000, got %f", *got[4].DistanceM)
	}
	if *got[5].DistanceM != 5100 {
		t.Errorf("point 5: want 5100, got %f", *got[5].DistanceM)
	}
}

// TestFillGaps_NoGPS — indoor points: no lat/lng, no distance. Should stay nil.
func TestFillGaps_NoGPS(t *testing.T) {
	base := time.Now()
	points := []model.StreamPoint{
		{Time: base},
		{Time: base.Add(time.Second)},
	}
	got := FillMissingDistanceAndSpeed(points)
	for i, p := range got {
		if p.DistanceM != nil {
			t.Errorf("point %d: DistanceM should be nil for indoor", i)
		}
	}
}

// TestFillGaps_SpeedNotDerivedAcrossLargeGap — speed should NOT be derived
// across gaps > 5min (these are pauses, not travel).
func TestFillGaps_SpeedNotDerivedAcrossLargeGap(t *testing.T) {
	base := time.Now()
	points := []model.StreamPoint{
		{Time: base, Lat: new(48.35), Lng: new(10.90)},
		{Time: base.Add(10 * time.Hour), Lat: new(48.36), Lng: new(10.91)}, // 10h gap
	}
	got := FillMissingDistanceAndSpeed(points)
	// Distance SHOULD be derived (cumulative is always useful)
	if got[0].DistanceM == nil || got[1].DistanceM == nil {
		t.Error("distance should be derived even across large gap")
	}
	// Speed should NOT be derived across 10h gap (would be nonsensically slow)
	if got[1].SpeedMS != nil {
		t.Error("speed should not be derived across >5min gap")
	}
}

// TestFillGaps_MonotonicityWhenGPSOvershootsReal — GPS-derived cumDist can
// exceed the next real value (Haversine overestimates over gaps). The function
// must enforce monotonicity by adjusting the real value upward.
func TestFillGaps_MonotonicityWhenGPSOvershootsReal(t *testing.T) {
	base := time.Now()
	// Real: 500m, then 3 nil points where GPS adds ~700m, then real=500.1m (after fixDistanceResets).
	// Without monotonicity guard: cumDist goes 500 → ~1200 → 500.1 (backwards jump!)
	points := []model.StreamPoint{
		{Time: base, DistanceM: new(float64(500)), Lat: new(48.35), Lng: new(10.90)},
		// Gap with GPS (nil distance) — large Haversine jump
		{Time: base.Add(10 * time.Second), Lat: new(48.36), Lng: new(10.91)}, // ~1.3km away
		{Time: base.Add(20 * time.Second), Lat: new(48.37), Lng: new(10.92)}, // another ~1.3km
		// Real value that is LESS than cumDist (fixDistanceResets output)
		{Time: base.Add(30 * time.Second), DistanceM: new(500.1), Lat: new(48.38), Lng: new(10.93)},
		{Time: base.Add(40 * time.Second), DistanceM: new(float64(800)), Lat: new(48.39), Lng: new(10.94)},
	}

	got := FillMissingDistanceAndSpeed(points)

	// Verify strict monotonicity — no backwards jumps
	var prev float64
	for i, p := range got {
		if p.DistanceM == nil {
			continue
		}
		if *p.DistanceM < prev {
			t.Errorf("point %d: distance decreased from %f to %f (monotonicity violation)", i, prev, *p.DistanceM)
		}
		prev = *p.DistanceM
	}

	// Point 3 should have been adjusted upward (not 500.1)
	if got[3].DistanceM != nil && *got[3].DistanceM < *got[2].DistanceM {
		t.Errorf("point 3: should be >= point 2 (%f), got %f", *got[2].DistanceM, *got[3].DistanceM)
	}
}

// TestFillGaps_FirstPointNilThenReal — first points have nil distance,
// then real values appear. GPS-derived values for the start should seamlessly
// connect to the first real value.
func TestFillGaps_FirstPointNilThenReal(t *testing.T) {
	base := time.Now()
	points := []model.StreamPoint{
		{Time: base, Lat: new(48.35), Lng: new(10.90)},                                                         // nil dist
		{Time: base.Add(10 * time.Second), Lat: new(48.3501), Lng: new(10.9001)},                               // nil dist
		{Time: base.Add(20 * time.Second), DistanceM: new(float64(500)), Lat: new(48.3502), Lng: new(10.9002)}, // real
	}

	got := FillMissingDistanceAndSpeed(points)

	// Points 0,1 should have derived values
	if got[0].DistanceM == nil {
		t.Fatal("point 0: should have derived distance")
	}
	if got[1].DistanceM == nil {
		t.Fatal("point 1: should have derived distance")
	}
	// Point 2 keeps 500 (or is adjusted up if GPS derived more)
	if got[2].DistanceM == nil || *got[2].DistanceM < 500 {
		t.Errorf("point 2: should be >= 500, got %v", got[2].DistanceM)
	}
	// Monotonicity
	if *got[1].DistanceM < *got[0].DistanceM {
		t.Error("not monotonic between points 0 and 1")
	}
	if *got[2].DistanceM < *got[1].DistanceM {
		t.Error("not monotonic between points 1 and 2")
	}
}

// ── FixDistanceResets tests ──────────────────────────────────────────────────

// TestFixDistanceResets_SingleLap — no change for normal progression
func TestFixDistanceResets_Shared_SingleLap(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(0.0)},
		{Time: now.Add(1 * time.Second), DistanceM: new(200.0)},
		{Time: now.Add(2 * time.Second), DistanceM: new(500.0)},
		{Time: now.Add(3 * time.Second), DistanceM: new(800.0)},
	}
	got := FixDistanceResets(points)
	want := []float64{0.0, 200.0, 500.0, 800.0}
	for i, w := range want {
		if got[i].DistanceM == nil {
			t.Fatalf("point %d: DistanceM is nil, want %f", i, w)
		}
		if *got[i].DistanceM != w {
			t.Errorf("point %d: got %f, want %f", i, *got[i].DistanceM, w)
		}
	}
}

// TestFixDistanceResets_TwoLapReset — second lap resets distance to 0
func TestFixDistanceResets_Shared_TwoLapReset(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(200.0)},
		{Time: now.Add(1 * time.Second), DistanceM: new(500.0)},
		// GOTOES Reset: dist drops near 0
		{Time: now.Add(2 * time.Second), DistanceM: new(0.12)},
		{Time: now.Add(3 * time.Second), DistanceM: new(300.0)},
		{Time: now.Add(4 * time.Second), DistanceM: new(700.0)},
	}
	got := FixDistanceResets(points)
	want := []float64{200.0, 500.0, 500.12, 800.0, 1200.0}
	for i, w := range want {
		if got[i].DistanceM == nil {
			t.Fatalf("point %d: DistanceM is nil, want %f", i, w)
		}
		if math.Abs(*got[i].DistanceM-w) > 0.01 {
			t.Errorf("point %d: got %f, want %f", i, *got[i].DistanceM, w)
		}
	}
}

// TestFixDistanceResets_NilDistances — nil points stay nil
func TestFixDistanceResets_Shared_NilDistances(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(200.0)},
		{Time: now.Add(1 * time.Second), DistanceM: nil},
		{Time: now.Add(2 * time.Second), DistanceM: new(0.5)}, // Reset after 200m
		{Time: now.Add(3 * time.Second), DistanceM: new(300.0)},
	}
	got := FixDistanceResets(points)
	if got[1].DistanceM != nil {
		t.Error("point 1: DistanceM should remain nil")
	}
	if got[2].DistanceM == nil {
		t.Fatal("point 2: DistanceM is nil")
	}
	if math.Abs(*got[2].DistanceM-200.5) > 0.01 {
		t.Errorf("point 2: got %f, want 200.5", *got[2].DistanceM)
	}
}

// TestFixDistanceResets_SmallDrop — small backward jump (<100m) is not a reset
func TestFixDistanceResets_Shared_SmallDrop(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(500.0)},
		{Time: now.Add(1 * time.Second), DistanceM: new(498.0)},
		{Time: now.Add(2 * time.Second), DistanceM: new(600.0)},
	}
	got := FixDistanceResets(points)
	if math.Abs(*got[1].DistanceM-498.0) > 0.01 {
		t.Errorf("point 1: got %f, want 498.0", *got[1].DistanceM)
	}
	if math.Abs(*got[2].DistanceM-600.0) > 0.01 {
		t.Errorf("point 2: got %f, want 600.0", *got[2].DistanceM)
	}
}

// TestFixDistanceResets_ThreeSegments — three merged segments (triple reset)
func TestFixDistanceResets_Shared_ThreeSegments(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(0.0)},
		{Time: now.Add(1 * time.Second), DistanceM: new(500.0)},
		{Time: now.Add(2 * time.Second), DistanceM: new(0.1)},
		{Time: now.Add(3 * time.Second), DistanceM: new(400.0)},
		{Time: now.Add(4 * time.Second), DistanceM: new(0.2)},
		{Time: now.Add(5 * time.Second), DistanceM: new(300.0)},
	}
	got := FixDistanceResets(points)
	want := []float64{0.0, 500.0, 500.1, 900.0, 900.2, 1200.0}
	for i, w := range want {
		if got[i].DistanceM == nil {
			t.Fatalf("point %d: DistanceM is nil, want %f", i, w)
		}
		if math.Abs(*got[i].DistanceM-w) > 0.01 {
			t.Errorf("point %d: got %f, want %f", i, *got[i].DistanceM, w)
		}
	}
}

// ── CalcRecordingTime tests ─────────────────────────────────────────────────

// TestCalcRecordingTime_Continuous — no gaps, recording time ≈ elapsed
func TestCalcRecordingTime_Continuous(t *testing.T) {
	base := time.Now()
	// Simulate 60 minutes of recording with 1-minute intervals (all < 5min)
	var points []model.StreamPoint
	for i := 0; i <= 60; i++ {
		points = append(points, model.StreamPoint{Time: base.Add(time.Duration(i) * time.Minute)})
	}
	got := CalcRecordingTime(points)
	if got != 3600 { // 60 min
		t.Errorf("want 3600s, got %d", got)
	}
}

// TestCalcRecordingTime_SampleTownScenario — 3 clusters with multi-hour gaps.
// Only the intervals within clusters should count.
func TestCalcRecordingTime_SampleTownScenario(t *testing.T) {
	base := time.Date(2014, 6, 21, 14, 19, 22, 0, time.UTC)
	// Build clusters with 1-minute intervals within each cluster
	var points []model.StreamPoint
	// Cluster 1: 51 minutes (51 intervals × 60s = 3060s)
	for i := 0; i <= 51; i++ {
		points = append(points, model.StreamPoint{Time: base.Add(time.Duration(i) * time.Minute)})
	}
	// 10.4h gap → Cluster 2: 15 minutes (900s)
	gap1 := base.Add(10*time.Hour + 24*time.Minute)
	for i := 0; i <= 15; i++ {
		points = append(points, model.StreamPoint{Time: gap1.Add(time.Duration(i) * time.Minute)})
	}
	// 5.1h gap → Cluster 3: 37 minutes (2220s)
	gap2 := gap1.Add(5*time.Hour + 45*time.Minute)
	for i := 0; i <= 37; i++ {
		points = append(points, model.StreamPoint{Time: gap2.Add(time.Duration(i) * time.Minute)})
	}
	got := CalcRecordingTime(points)
	// 3060 + 900 + 2220 = 6180s
	if got != 6180 {
		t.Errorf("want 6180s, got %d", got)
	}
}

// TestCalcRecordingTime_NoGaps — all intervals < threshold → full elapsed
func TestCalcRecordingTime_NoGaps(t *testing.T) {
	base := time.Now()
	points := []model.StreamPoint{
		{Time: base},
		{Time: base.Add(2 * time.Minute)},
		{Time: base.Add(4 * time.Minute)},
		{Time: base.Add(6 * time.Minute)},
	}
	got := CalcRecordingTime(points)
	if got != 360 { // 6 min
		t.Errorf("want 360s, got %d", got)
	}
}

// TestCalcRecordingTime_TooFew — <2 points → 0
func TestCalcRecordingTime_TooFew(t *testing.T) {
	got := CalcRecordingTime([]model.StreamPoint{{Time: time.Now()}})
	if got != 0 {
		t.Errorf("want 0, got %d", got)
	}
}

func TestContiguousRecordingEnd(t *testing.T) {
	base := time.Date(2025, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	points := func(secs ...int) []model.StreamPoint {
		out := make([]model.StreamPoint, 0, len(secs))
		for _, s := range secs {
			out = append(out, model.StreamPoint{Time: at(s)})
		}
		return out
	}

	tests := []struct {
		name   string
		points []model.StreamPoint
		from   time.Time
		limit  time.Time
		want   time.Time
	}{
		{"walks contiguous points", points(0, 100, 200, 400, 700), at(100), time.Time{}, at(700)},
		{"stops at a gap above the threshold", points(0, 100, 200, 501, 600), at(100), time.Time{}, at(200)},
		{"isolated far point", points(0, 60, 259200), at(60), time.Time{}, at(60)},
		{"unsorted points", points(400, 0, 200, 100), at(0), time.Time{}, at(400)},
		{"limit bounds the walk", points(0, 100, 200, 300), at(0), at(150), at(100)},
		{"limit before from", points(0, 100, 200), at(100), at(50), at(100)},
		{"no point after from", points(0, 50), at(100), time.Time{}, at(100)},
		{"ignores points without time", append(points(0, 100), model.StreamPoint{}), at(0), time.Time{}, at(100)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ContiguousRecordingEnd(tc.points, tc.from, tc.limit, 0); !got.Equal(tc.want) {
				t.Errorf("ContiguousRecordingEnd = %v, want %v", got, tc.want)
			}
		})
	}
}

// A gap above the recording-gap threshold is a pause, not the end, when the
// cumulative distance resumes where it stopped and the total distance is not
// yet reached. Otherwise the gap ends the walk as before. The "helper:" cases
// pin the distance checks on raw points; the FIT import passes streams after
// FixDistanceResets and FillMissingDistanceAndSpeed, where resets and missing
// distances do not reach the helper (see the parser tests).
func TestContiguousRecordingEnd_PauseWithContinuingDistance(t *testing.T) {
	base := time.Date(2025, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	type pt struct {
		sec  int
		dist float64 // < 0 = no distance
	}
	points := func(ps ...pt) []model.StreamPoint {
		out := make([]model.StreamPoint, 0, len(ps))
		for _, p := range ps {
			sp := model.StreamPoint{Time: at(p.sec)}
			if p.dist >= 0 {
				d := p.dist
				sp.DistanceM = &d
			}
			out = append(out, sp)
		}
		return out
	}
	const noDist = -1.0
	// Records up to 600 s at 4000 m, a 20-minute pause, then 600 s more.
	pause := points(pt{0, 0}, pt{300, 2000}, pt{600, 4000}, pt{1800, 4006}, pt{2100, 6000}, pt{2400, 8000})

	tests := []struct {
		name   string
		points []model.StreamPoint
		from   time.Time
		limit  time.Time
		total  float64
		want   time.Time
	}{
		{"pause below the total extends", pause, at(600), time.Time{}, 8000, at(2400)},
		{"pause right after from extends", pause, at(700), time.Time{}, 8000, at(2400)},
		{"unknown total keeps the gap rule", pause, at(600), time.Time{}, 0, at(600)},
		{"total reached before the gap", pause, at(600), time.Time{}, 4000, at(600)},
		{"within the total tolerance", pause, at(600), time.Time{}, 4040, at(600)},
		{"just outside the total tolerance", pause, at(600), time.Time{}, 4060, at(2400)},
		{"limit bounds the walk after a pause", pause, at(600), at(2000), 8000, at(1800)},
		{"limit inside the pause", pause, at(600), at(1500), 8000, at(600)},
		{"helper: distance decrease after the gap", points(pt{0, 0}, pt{600, 4000}, pt{1800, 0}, pt{2100, 2000}), at(600), time.Time{}, 8000, at(600)},
		// 1200 s gap: allowance 1200 s × 0.5 m/s = 600 m.
		{"distance jump across the gap", points(pt{0, 0}, pt{600, 4000}, pt{1800, 4601}, pt{2100, 6000}), at(600), time.Time{}, 8000, at(600)},
		{"advance at the speed allowance", points(pt{0, 0}, pt{600, 4000}, pt{1800, 4600}, pt{2100, 6000}), at(600), time.Time{}, 8000, at(2100)},
		{"slow drift over a 45 min pause", points(pt{0, 0}, pt{600, 4000}, pt{600 + 2700, 4273}, pt{3600, 6000}), at(600), time.Time{}, 8000, at(3600)},
		{"fast advance over a 45 min pause", points(pt{0, 0}, pt{600, 4000}, pt{600 + 2700, 5400}, pt{3600, 6000}), at(600), time.Time{}, 8000, at(600)},
		// 30 min pause: 1800 s × 0.5 m/s = 900 m, below the cap.
		{"advance at the speed limit of a 30 min pause", points(pt{0, 0}, pt{600, 4000}, pt{600 + 1800, 4900}, pt{2500, 4950}), at(600), time.Time{}, 8000, at(2500)},
		{"advance beyond the speed limit of a 30 min pause", points(pt{0, 0}, pt{600, 4000}, pt{600 + 1800, 4901}, pt{2500, 4950}), at(600), time.Time{}, 8000, at(600)},
		{"3.6 h rest with slight drift", points(pt{0, 0}, pt{600, 4000}, pt{600 + 12960, 4120}, pt{13860, 6000}), at(600), time.Time{}, 8000, at(13860)},
		// 3 h rest: 10800 s × 0.5 m/s exceeds the 1000 m cap.
		{"advance at the cap of a long rest", points(pt{0, 0}, pt{600, 4000}, pt{600 + 10800, 5000}, pt{11700, 6000}), at(600), time.Time{}, 8000, at(11700)},
		{"advance beyond the cap of a long rest", points(pt{0, 0}, pt{600, 4000}, pt{600 + 10800, 5001}, pt{11700, 6000}), at(600), time.Time{}, 8000, at(600)},
		// Total 8000 m, tolerance 80 m: the point after the gap may not pass 8080 m.
		{"point after the gap within the total", points(pt{0, 0}, pt{600, 7500}, pt{3000, 8050}), at(600), time.Time{}, 8000, at(3000)},
		{"point after the gap beyond the total", points(pt{0, 0}, pt{600, 7500}, pt{3000, 8100}), at(600), time.Time{}, 8000, at(600)},
		{"helper: no distance after the gap", points(pt{0, 0}, pt{600, 4000}, pt{1800, noDist}, pt{2100, 6000}), at(600), time.Time{}, 8000, at(600)},
		// The distance after the gap (50 m) would pass every other check, so
		// only the missing distance before the gap stops the walk.
		{"helper: no distance before the gap", points(pt{0, noDist}, pt{600, noDist}, pt{1800, 50}, pt{2100, 2000}), at(600), time.Time{}, 8000, at(600)},
		{"pause longer than the bound", points(pt{0, 0}, pt{600, 4000}, pt{600 + 6*3600 + 1, 4000}), at(600), time.Time{}, 8000, at(600)},
		{"pause at the bound", points(pt{0, 0}, pt{600, 4000}, pt{600 + 6*3600, 4000}), at(600), time.Time{}, 8000, at(600 + 6*3600)},
		{"far-future point beyond the pause bound", points(pt{0, 0}, pt{600, 7980}, pt{259200, 7980}), at(600), time.Time{}, 8000, at(600)},
		// Within the pause bound only the reached total stops the walk.
		{"point within the pause bound after the total", points(pt{0, 0}, pt{600, 7980}, pt{4200, 7980}), at(600), time.Time{}, 8000, at(600)},
		// Total 10 km: the 1 % tolerance (100 m) exceeds the 50 m minimum.
		{"percent tolerance reached", points(pt{0, 0}, pt{600, 9905}, pt{1800, 9905}, pt{2100, 9990}), at(600), time.Time{}, 10000, at(600)},
		{"percent tolerance not reached", points(pt{0, 0}, pt{600, 9895}, pt{1800, 9895}, pt{2100, 9990}), at(600), time.Time{}, 10000, at(2100)},
		{"distance reached is the highest before from", points(pt{0, 0}, pt{300, 4000}, pt{600, 3000}, pt{1800, 3500}), at(600), time.Time{}, 8000, at(600)},
		{"several pauses", points(pt{0, 0}, pt{600, 2000}, pt{1500, 2000}, pt{1800, 4000}, pt{3600, 4010}, pt{3900, 6000}), at(600), time.Time{}, 8000, at(3900)},
		{"second gap after the total is reached", points(pt{0, 0}, pt{600, 2000}, pt{1500, 2000}, pt{1800, 7990}, pt{3600, 7990}), at(600), time.Time{}, 8000, at(1800)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ContiguousRecordingEnd(tc.points, tc.from, tc.limit, tc.total); !got.Equal(tc.want) {
				t.Errorf("ContiguousRecordingEnd = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestCalcRecordingTime_SubSecondSamplesRound: ten 200 ms steps sum to a
// float just below 2 s; the result must round, not truncate to 1 s.
func TestCalcRecordingTime_SubSecondSamplesRound(t *testing.T) {
	base := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	var points []model.StreamPoint
	for i := 0; i <= 10; i++ {
		points = append(points, model.StreamPoint{Time: base.Add(time.Duration(i) * 200 * time.Millisecond)})
	}
	if got := CalcRecordingTime(points); got != 2 {
		t.Errorf("want 2s, got %d", got)
	}
}

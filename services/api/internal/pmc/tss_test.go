package pmc

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// --- NP Tests ---

func TestCalcNP_ConstantPower(t *testing.T) {
	stream := make([]float64, 60)
	for i := range stream {
		stream[i] = 200
	}
	np := CalcNP(stream)
	if math.Abs(np-200) > 0.1 {
		t.Errorf("CalcNP constant 200W = %f, want 200", np)
	}
}

func TestCalcNP_VariablePower(t *testing.T) {
	// Blocks of 60s at 300W then 60s at 100W: variation is coarser than the
	// 30s SMA window, so NP > average power (200W) due to the 4th-power weighting.
	stream := make([]float64, 120)
	for i := range 60 {
		stream[i] = 300
	}
	for i := 60; i < 120; i++ {
		stream[i] = 100
	}
	np := CalcNP(stream)
	if np <= 200 {
		t.Errorf("CalcNP variable power = %f, want > 200", np)
	}
}

func TestCalcNP_TooShort(t *testing.T) {
	stream := make([]float64, 20)
	for i := range stream {
		stream[i] = 200
	}
	if np := CalcNP(stream); np != 0 {
		t.Errorf("CalcNP short stream = %f, want 0", np)
	}
}

func TestCalcNP_WithZeros(t *testing.T) {
	stream := make([]float64, 60)
	for i := range 30 {
		stream[i] = 200
	}
	np := CalcNP(stream)
	if np >= 200 {
		t.Errorf("CalcNP with zeros = %f, want < 200", np)
	}
}

func TestRepairDropouts(t *testing.T) {
	stream := []float64{200, 200, 0, 0, 200, 200}
	repaired := repairDropouts(stream)
	if repaired[2] == 0 || repaired[3] == 0 {
		t.Error("repairDropouts should interpolate short gaps")
	}
}

func TestRepairDropouts_LongGap(t *testing.T) {
	stream := make([]float64, 20)
	stream[0] = 200
	stream[1] = 200
	// Gap of 10 zeros
	stream[12] = 200
	stream[13] = 200
	repaired := repairDropouts(stream)
	if repaired[5] != 0 {
		t.Error("repairDropouts should NOT interpolate gaps > 5 samples")
	}
}

// --- hrTSS Tests ---

func TestCalcHrTSS_OneHourAtLTHR(t *testing.T) {
	stream := make([]int, 3600)
	for i := range stream {
		stream[i] = 170
	}
	tss := CalcHrTSS(stream, 170, 60, 190)
	if math.Abs(tss-100) > 1.0 {
		t.Errorf("CalcHrTSS 1h at LTHR = %f, want ~100", tss)
	}
}

func TestCalcHrTSS_BelowRestingHR(t *testing.T) {
	stream := make([]int, 60)
	for i := range stream {
		stream[i] = 50
	}
	tss := CalcHrTSS(stream, 170, 60, 190)
	if tss != 0 {
		t.Errorf("CalcHrTSS below resting = %f, want 0", tss)
	}
}

func TestCalcHrTSS_InvalidLTHR(t *testing.T) {
	stream := make([]int, 60)
	for i := range stream {
		stream[i] = 120
	}
	tss := CalcHrTSS(stream, 50, 60, 190)
	if tss != 0 {
		t.Errorf("CalcHrTSS invalid LTHR = %f, want 0", tss)
	}
}

func TestCalcHrTSSAvg_OneHourAtLTHR(t *testing.T) {
	tss := CalcHrTSSAvg(170, 170, 60, 3600)
	if math.Abs(tss-100) > 1.0 {
		t.Errorf("CalcHrTSSAvg 1h at LTHR = %f, want ~100", tss)
	}
}

// --- Edwards TRIMP Tests ---

func TestCalcEdwardsTRIMP_AllZone1(t *testing.T) {
	maxHR, restHR := 200, 60
	targetHR := restHR + int(0.55*float64(maxHR-restHR))
	stream := make([]int, 60)
	for i := range stream {
		stream[i] = targetHR
	}
	trimp := CalcEdwardsTRIMP(stream, restHR, maxHR)
	if math.Abs(trimp-1.0) > 0.1 {
		t.Errorf("Edwards TRIMP 60s zone1 = %f, want ~1.0", trimp)
	}
}

func TestCalcEdwardsTRIMP_AllZone5(t *testing.T) {
	maxHR, restHR := 200, 60
	targetHR := restHR + int(0.95*float64(maxHR-restHR))
	stream := make([]int, 60)
	for i := range stream {
		stream[i] = targetHR
	}
	trimp := CalcEdwardsTRIMP(stream, restHR, maxHR)
	if math.Abs(trimp-5.0) > 0.1 {
		t.Errorf("Edwards TRIMP 60s zone5 = %f, want ~5.0", trimp)
	}
}

func TestCalcEdwardsTRIMP_InvalidHRRange(t *testing.T) {
	// restingHR=200 > maxHR=60 → hrRange negative → 0
	trimp := CalcEdwardsTRIMP([]int{120}, 200, 60)
	if trimp != 0 {
		t.Errorf("Edwards TRIMP invalid range = %f, want 0", trimp)
	}
}

// --- Minetti / NGP Tests ---

func TestMinettiCr_Flat(t *testing.T) {
	cr := minettiCr(0)
	if math.Abs(cr-3.6) > 0.01 {
		t.Errorf("minettiCr(0) = %f, want 3.6", cr)
	}
}

func TestMinettiCr_Uphill10(t *testing.T) {
	cr := minettiCr(0.10)
	if cr < 5.0 || cr > 6.5 {
		t.Errorf("minettiCr(0.10) = %f, want ~5.77", cr)
	}
}

func TestCalcNGP_FlatTerrain(t *testing.T) {
	speeds := make([]float64, 60)
	grades := make([]float64, 60)
	for i := range speeds {
		speeds[i] = 3.0
	}
	ngp := CalcNGP(speeds, grades, nil)
	if math.Abs(ngp-3.0) > 0.1 {
		t.Errorf("CalcNGP flat = %f, want ~3.0", ngp)
	}
}

// --- sTSS Tests ---

func TestCalcSwimTSS(t *testing.T) {
	// 3000m in 3300s, CSS = 1.0 m/s → IF=0.909 → sTSS≈75.7
	tss := CalcSwimTSS(3000, 3300, 1.0)
	if math.Abs(tss-75.7) > 1.0 {
		t.Errorf("CalcSwimTSS = %f, want ~75.7", tss)
	}
}

func TestCalcSwimTSS_ZeroInputs(t *testing.T) {
	if CalcSwimTSS(0, 3300, 1.0) != 0 {
		t.Error("zero distance")
	}
	if CalcSwimTSS(3000, 0, 1.0) != 0 {
		t.Error("zero time")
	}
	if CalcSwimTSS(3000, 3300, 0) != 0 {
		t.Error("zero CSS")
	}
}

// --- ComputeTSS Orchestrator Tests ---

func TestComputeTSS_PowerPreferred(t *testing.T) {
	th := &Thresholds{FTP: 200, LTHR: 170, RestingHR: 60, MaxHR: 190,
		Sources: map[string]string{}}
	power := make([]float64, 60)
	hr := make([]int, 60)
	for i := range power {
		power[i] = 200
		hr[i] = 150
	}
	r := ComputeTSS(2, 0, 3600, nil, nil, nil, power, hr, nil, nil, nil, th)
	if r.TSSMethod != "power_np" {
		t.Errorf("method = %s, want power_np", r.TSSMethod)
	}
	if r.TRIMP == nil {
		t.Error("TRIMP should be computed even when power is primary")
	}
	if r.ComputedNPW == nil {
		t.Error("computed NP should be set")
	}
	if r.ComputedIF == nil {
		t.Error("computed IF should be set")
	}
}

func TestComputeTSS_FallbackToHrTSS(t *testing.T) {
	th := &Thresholds{FTP: 200, LTHR: 170, RestingHR: 60, MaxHR: 190,
		Sources: map[string]string{}}
	hr := make([]int, 3600)
	for i := range hr {
		hr[i] = 150
	}
	r := ComputeTSS(2, 0, 3600, nil, nil, nil, nil, hr, nil, nil, nil, th)
	if r.TSSMethod != "hr_stream" {
		t.Errorf("method = %s, want hr_stream", r.TSSMethod)
	}
	if r.ComputedIF != nil {
		t.Error("hrTSS should have nil IF")
	}
}

func TestComputeTSS_NoData(t *testing.T) {
	th := &Thresholds{FTP: 200, LTHR: 170, RestingHR: 60, MaxHR: 190,
		Sources: map[string]string{}}
	r := ComputeTSS(2, 0, 3600, nil, nil, nil, nil, nil, nil, nil, nil, th)
	if r.TSSMethod != "none" {
		t.Errorf("method = %s, want none", r.TSSMethod)
	}
	if r.ComputedTSS != nil {
		t.Error("no-data should have nil TSS")
	}
}

func TestComputeTSS_PowerAvgFallback(t *testing.T) {
	th := &Thresholds{FTP: 200, LTHR: 170, RestingHR: 60, MaxHR: 190,
		Sources: map[string]string{}}
	avgP := 180.0
	// Short power stream (<30) + avgPower → power_avg
	r := ComputeTSS(2, 0, 3600, &avgP, nil, nil, make([]float64, 10), nil, nil, nil, nil, th)
	if r.TSSMethod != "power_avg" {
		t.Errorf("method = %s, want power_avg", r.TSSMethod)
	}
}

func TestComputeTSS_StrengthTraining(t *testing.T) {
	th := &Thresholds{FTP: 200, LTHR: 170, RestingHR: 60, MaxHR: 190,
		Sources: map[string]string{}}
	hr := make([]int, 1800)
	for i := range hr {
		hr[i] = 140
	}
	r := ComputeTSS(10, 0, 1800, nil, nil, nil, nil, hr, nil, nil, nil, th)
	if r.TSSMethod != "hr_stream" {
		t.Errorf("strength training method = %s, want hr_stream", r.TSSMethod)
	}
}

func TestComputeTSS_SwimmingWithCSS(t *testing.T) {
	css := 1.0
	th := &Thresholds{FTP: 200, LTHR: 170, RestingHR: 60, MaxHR: 190,
		SpeedThreshold: &css, Sources: map[string]string{}}
	dist := 3000.0
	r := ComputeTSS(5, 0, 3300, nil, nil, &dist, nil, nil, nil, nil, nil, th)
	if r.TSSMethod != "pace_swim" {
		t.Errorf("swim method = %s, want pace_swim", r.TSSMethod)
	}
	if r.ComputedIF == nil {
		t.Error("swim should have IF")
	}
}

func TestComputeTSS_HrAvgFallback(t *testing.T) {
	th := &Thresholds{FTP: 200, LTHR: 170, RestingHR: 60, MaxHR: 190,
		Sources: map[string]string{}}
	avgHR := 150.0
	// No streams at all, only avgHR
	r := ComputeTSS(2, 0, 3600, nil, &avgHR, nil, nil, nil, nil, nil, nil, th)
	if r.TSSMethod != "hr_avg" {
		t.Errorf("method = %s, want hr_avg", r.TSSMethod)
	}
}

// --- RE3 Model Tests ---

func TestRE3MetabolicRate_Level(t *testing.T) {
	// RE3 level: 4.43 + 1.51*S + 0.37*S²
	// S=3.33: 4.43 + 5.028 + 4.105 = 13.563
	m := re3MetabolicRate(3.33, 0)
	if math.Abs(m-13.563) > 0.1 {
		t.Errorf("RE3 level at 3.33 m/s = %.3f, want ~13.563", m)
	}
}

func TestRE3MetabolicRate_Uphill(t *testing.T) {
	mFlat := re3MetabolicRate(3.33, 0)
	mUp := re3MetabolicRate(3.33, 0.10)
	if mUp <= mFlat {
		t.Errorf("uphill (%.2f) should be > flat (%.2f)", mUp, mFlat)
	}
	ratio := mUp / mFlat
	// RE3 at +10%: ~1.66 (steeper than Minetti, matches empirical 2025 data)
	if ratio < 1.5 || ratio > 2.0 {
		t.Errorf("uphill/flat ratio = %.2f, want 1.5-2.0", ratio)
	}
}

func TestRE3MetabolicRate_Downhill(t *testing.T) {
	mFlat := re3MetabolicRate(3.33, 0)
	mDown := re3MetabolicRate(3.33, -0.10)
	ratio := mDown / mFlat
	// RE3 at -10%: ~0.65 (less metabolic demand downhill, matches empirical 2025 data)
	if ratio < 0.50 || ratio > 0.85 {
		t.Errorf("downhill/flat ratio = %.2f, want 0.50-0.85", ratio)
	}
}

func TestRE3MetabolicRate_Clamp(t *testing.T) {
	mClamped := re3MetabolicRate(3.33, -0.60)
	mEdge := re3MetabolicRate(3.33, -0.45)
	if math.Abs(mClamped-mEdge) > 0.001 {
		t.Errorf("grade -0.60 should clamp to -0.45: %.3f vs %.3f", mClamped, mEdge)
	}
	mUpClamped := re3MetabolicRate(3.33, 1.0)
	mUpEdge := re3MetabolicRate(3.33, 0.82)
	if math.Abs(mUpClamped-mUpEdge) > 0.001 {
		t.Errorf("grade 1.0 should clamp to 0.82: %.3f vs %.3f", mUpClamped, mUpEdge)
	}
}

func TestRE3MetabolicRate_SpeedClamp(t *testing.T) {
	m := re3MetabolicRate(0.5, 0.10)
	mClamp := re3MetabolicRate(1.0, 0.10)
	if math.Abs(m-mClamp) > 0.001 {
		t.Errorf("speed 0.5 should clamp to 1.0: %.3f vs %.3f", m, mClamp)
	}
}

func TestRE3MetabolicRate_AlwaysPositive(t *testing.T) {
	cases := [][2]float64{
		{1.78, -0.45}, {5.70, -0.45}, {3.0, -0.30},
		{1.78, 0.82}, {5.70, 0.82}, {5.70, 0},
	}
	for _, c := range cases {
		m := re3MetabolicRate(c[0], c[1])
		if m <= 0 {
			t.Errorf("re3MetabolicRate(%.1f, %.2f) = %.3f, must be > 0", c[0], c[1], m)
		}
	}
}

func TestRE3InvertLevel(t *testing.T) {
	for _, speed := range []float64{2.0, 3.33, 4.5, 5.7} {
		mdot := re3MetabolicRate(speed, 0)
		recovered := re3InvertLevel(mdot)
		if math.Abs(recovered-speed) > 0.01 {
			t.Errorf("invert round-trip: speed=%.2f -> mdot=%.2f -> %.2f", speed, mdot, recovered)
		}
	}
}

func TestRE3GradeAdjustedSpeed(t *testing.T) {
	gas := re3GradeAdjustedSpeed(3.33, 0)
	if math.Abs(gas-3.33) > 0.01 {
		t.Errorf("GAS at 0%% = %.3f, want 3.33", gas)
	}
	gasUp := re3GradeAdjustedSpeed(3.33, 0.10)
	if gasUp <= 3.33 {
		t.Errorf("GAS uphill (%.3f) should be > 3.33", gasUp)
	}
	gasDown := re3GradeAdjustedSpeed(3.33, -0.10)
	if gasDown >= 3.33 {
		t.Errorf("GAS downhill (%.3f) should be < 3.33", gasDown)
	}
	if re3GradeAdjustedSpeed(0, 0.10) != 0 {
		t.Error("GAS at speed=0 should be 0")
	}
}

func TestExtractGAPStream_Nil(t *testing.T) {
	pts := []model.StreamPoint{{}, {}, {}}
	if ExtractGAPStream(pts) != nil {
		t.Error("all-nil should return nil")
	}
}

func TestExtractGAPStream_WithData(t *testing.T) {
	v := 3.5
	pts := []model.StreamPoint{{}, {GapSpeedMS: &v}, {}}
	result := ExtractGAPStream(pts)
	if result == nil {
		t.Fatal("should return non-nil")
	}
	if result[1] != 3.5 || result[0] != 0 {
		t.Errorf("unexpected: %v", result)
	}
}

func TestExtractPowerStream(t *testing.T) {
	const cycling, running = 2, 1
	type row struct {
		at        int
		device    any
		developer any
	}
	cases := map[string]struct {
		rows  []row
		sport int16
		want  []float64
	}{
		"rows of one second are one sample": {
			rows: []row{{0, nil, nil}, {0, 200, nil}, {1, 0, nil}, {1, 210, nil}},
			want: []float64{200, 210},
		},
		"freewheeling counts, a pause does not": {
			rows: []row{{0, 200, nil}, {1, 0, nil}, {100, 100, nil}},
			want: []float64{200, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 100},
		},
		"nothing but zeros is no measurement": {
			rows: []row{{0, nil, 0.0}, {1, nil, 0.0}},
		},
		"foot sport prefers the developer field": {
			rows:  []row{{0, 300, 250.0}, {1, 300, 0.0}, {2, 300, 260.0}},
			sport: running,
			want:  []float64{250, 0, 260},
		},
		"other sports prefer the device": {
			rows:  []row{{0, 300, 250.0}, {1, 310, 260.0}},
			sport: cycling,
			want:  []float64{300, 310},
		},
		"developer field fills in without a device value": {
			rows:  []row{{0, nil, 250.0}, {1, nil, 260.0}},
			sport: cycling,
			want:  []float64{250, 260},
		},
		"developer field with only zeros gives way": {
			rows:  []row{{0, 300, 0.0}, {1, 310, 0.0}},
			sport: running,
			want:  []float64{300, 310},
		},
		"developer placeholder is no measurement": {
			rows:  []row{{0, 300, 65535.0}, {1, 310, 65535.0}},
			sport: running,
			want:  []float64{300, 310},
		},
	}
	start := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			points := make([]model.StreamPoint, len(c.rows))
			for i, r := range c.rows {
				points[i].Time = start.Add(time.Duration(r.at) * time.Second)
				if w, ok := r.device.(int); ok {
					points[i].PowerW = new(int16(w))
				}
				if r.developer != nil {
					points[i].DeveloperFields = map[string]any{"Power": r.developer}
				}
			}
			activityutil.FillStreamPower(points, model.RecordingKind{OnFoot: c.sport == running})
			if got, _ := ExtractPowerStream(points, 0); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// A sensor that covers less than half of the recording does not stand for the
// whole activity.
func TestExtractPowerStream_SensorFails(t *testing.T) {
	const cycling, running = 2, 1
	start := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	recording := func(device, developer func(s int) bool) []model.StreamPoint {
		points := make([]model.StreamPoint, 3600)
		for s := range points {
			points[s].Time = start.Add(time.Duration(s) * time.Second)
			if device(s) {
				// The recorded zeros mark missing samples as dropouts.
				points[s].PowerW = new(int16(s % 2 * 300))
			}
			if developer(s) {
				points[s].DeveloperFields = map[string]any{"Power": 150.0}
			}
		}
		return points
	}
	until := func(end int) func(int) bool { return func(s int) bool { return s < end } }
	for name, c := range map[string]struct {
		device, developer int
		sport             int16
		moving            int
		seconds           int
		covers            bool
	}{
		"foot pod fails, watch takes over":    {3600, 300, running, 3600, 3600, true},
		"foot pod covers most of the time":    {3600, 2700, running, 3600, 2700, true},
		"power meter fails after 5 minutes":   {300, 0, cycling, 3600, 300, false},
		"power meter fails after 40 minutes":  {2400, 0, cycling, 3600, 2400, true},
		"power meter sleeps during a stop":    {1200, 0, cycling, 1200, 1200, true},
		"unknown moving time":                 {1200, 0, cycling, 0, 1200, false},
		"neither covers enough":               {600, 300, running, 3600, 600, false},
		"developer field for a failed device": {300, 3600, cycling, 3600, 3600, true},
	} {
		points := recording(until(c.device), until(c.developer))
		activityutil.FillStreamPower(points, model.RecordingKind{OnFoot: c.sport == running})
		power, covers := ExtractPowerStream(points, c.moving)
		// The last sample holds for up to 10 s.
		if got := len(power); got < c.seconds || got > c.seconds+10 || covers != c.covers {
			t.Errorf("%s: %d seconds of power, covers %v, want %d, %v", name, got, covers, c.seconds, c.covers)
		}
	}
}

// A recording without a usable power measurement does not fall back to the
// average power of the session, only an activity without a recording does.
func TestComputeTSS_AveragePowerOnlyWithoutRecording(t *testing.T) {
	th := &Thresholds{FTP: 200, LTHR: 170, RestingHR: 50, MaxHR: 190}
	avg := 180.0
	hr := make([]int, 3600)
	for i := range hr {
		hr[i] = 150
	}
	if r := ComputeTSS(2, 0, 3600, &avg, nil, nil, nil, hr, nil, nil, nil, th); r.TSSMethod != "hr_stream" {
		t.Errorf("with a recording: method = %s, want hr_stream", r.TSSMethod)
	}
	if r := ComputeTSS(2, 0, 3600, &avg, nil, nil, nil, nil, nil, nil, nil, th); r.TSSMethod != "power_avg" {
		t.Errorf("without a recording: method = %s, want power_avg", r.TSSMethod)
	}
}

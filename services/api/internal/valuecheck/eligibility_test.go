package valuecheck

import (
	"math"
	"testing"
)

func TestEligible(t *testing.T) {
	const (
		C = EligibilityChecked
		H = EligibilityHintOnly
		U = EligibilityUnknown
	)
	outdoor := EligibilityInput{HasStreams: true, GPSCoverage: 1, HasAltitude: true, HasDeviceSpeed: true}
	with := func(f func(*EligibilityInput)) EligibilityInput {
		e := outdoor
		f(&e)
		return e
	}
	tests := []struct {
		name               string
		in                 EligibilityInput
		dist, elev, moving EligibilityStatus
		distReason         string
	}{
		{"outdoor with GPS and altitude", outdoor, C, C, C, ""},
		{"no stream", EligibilityInput{}, U, U, U, EligReasonNoStreams},
		{"manual activity", with(func(e *EligibilityInput) { e.IsManual = true }), U, U, U, EligReasonManual},
		{"virtual with speed", with(func(e *EligibilityInput) { e.IsVirtual = true }), U, U, C, EligReasonVirtualOrIndoor},
		{"indoor without speed", with(func(e *EligibilityInput) { e.IsIndoor = true; e.HasDeviceSpeed = false }), U, U, U, EligReasonVirtualOrIndoor},
		{"no GPS with altitude", with(func(e *EligibilityInput) { e.GPSCoverage = 0.19 }), U, C, U, EligReasonNoGPS},
		{"no GPS without altitude", with(func(e *EligibilityInput) { e.GPSCoverage = 0; e.HasAltitude = false }), U, U, U, EligReasonNoGPS},
		{"GPS coverage at the threshold", with(func(e *EligibilityInput) { e.GPSCoverage = minGPSCoverage }), C, C, C, ""},
		{"water sport without GPS", with(func(e *EligibilityInput) { e.WaterSport = true; e.GPSCoverage = 0 }), U, U, U, EligReasonWaterNoGPS},
		{"open-water swim", with(func(e *EligibilityInput) { e.WaterSport = true; e.Swim = true; e.OpenWater = true }), H, U, H, EligReasonOpenWater},
		{"water sport with GPS (paddling)", with(func(e *EligibilityInput) { e.WaterSport = true }), C, C, C, ""},
		{"swim with GPS without a sub type", with(func(e *EligibilityInput) { e.WaterSport = true; e.Swim = true; e.SwimUntyped = true }), H, U, H, EligReasonOpenWater},
		{"swim with GPS and another sub type", with(func(e *EligibilityInput) { e.WaterSport = true; e.Swim = true }), C, U, C, ""},
		{"pool swim with GPS", with(func(e *EligibilityInput) { e.WaterSport = true; e.Swim = true; e.PoolSwim = true }), U, U, U, EligReasonSwim},
		{"pool swim without GPS", with(func(e *EligibilityInput) { e.WaterSport = true; e.Swim = true; e.PoolSwim = true; e.GPSCoverage = 0 }), U, U, U, EligReasonWaterNoGPS},
		{"multisport parent", with(func(e *EligibilityInput) { e.MultisportParent = true }), U, U, U, EligReasonMultisportParent},
		{"distance from a sensor", with(func(e *EligibilityInput) { e.DistanceFromSensor = true }), H, C, C, EligReasonDistanceSensor},
		{"no altitude", with(func(e *EligibilityInput) { e.HasAltitude = false }), C, U, C, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Eligible(tc.in)
			if got.Distance.Status != tc.dist || got.Elevation.Status != tc.elev || got.MovingTime.Status != tc.moving {
				t.Fatalf("eligibility = %s/%s/%s, want %s/%s/%s",
					got.Distance.Status, got.Elevation.Status, got.MovingTime.Status, tc.dist, tc.elev, tc.moving)
			}
			if got.Distance.Reason != tc.distReason {
				t.Fatalf("distance reason = %q, want %q", got.Distance.Reason, tc.distReason)
			}
			// Elevation is never checked on a swim.
			if tc.in.Swim && got.Elevation.Reason != EligReasonSwim && got.Elevation.Reason != EligReasonWaterNoGPS {
				t.Fatalf("elevation reason = %q, want %q", got.Elevation.Reason, EligReasonSwim)
			}
		})
	}
}

// TestCheckPoolSwimWithGPS: fixes of a pool swim scatter around the pool.
// The scatter adds up to far more than the lengths swum, but no metric is
// checked against it, so it never gives impossible.
func TestCheckPoolSwimWithGPS(t *testing.T) {
	// One hour of fixes jumping up to ±15 m around the pool.
	ps := make([]genPos, 3600)
	for i := range ps {
		ps[i] = genPos{sec: float64(i), east: 15 * math.Sin(float64(i)*1.7), north: 15 * math.Cos(float64(i)*2.3)}
	}
	file := 2000.0
	check := func(pool bool) Result {
		return checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{DistanceM: new(file), MovingTimeS: new(2400.0)}
			ci.Flags = ActivityFlags{WaterSport: true, Swim: true, PoolSwim: pool}
		})
	}
	if res := check(false); res.Distance.Eligibility.Status != EligibilityChecked || res.GPS.TotalM <= file {
		t.Fatalf("control: distance %+v, gps %.0f, want checked with the scatter above the file distance %.0f", res.Distance.Eligibility, res.GPS.TotalM, file)
	}
	res := check(true)
	for _, m := range []MetricResult{res.Distance, res.Elevation, res.MovingTime} {
		if m.Verdict != VerdictUnknown || m.Eligibility.Reason != EligReasonSwim || len(m.Candidates) != 0 {
			t.Fatalf("%s: %s (%+v) candidates %+v, want unknown (%s) without candidates", m.Metric, m.Verdict, m.Eligibility, m.Candidates, EligReasonSwim)
		}
	}
}

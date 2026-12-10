package valuecheck

import "testing"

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
		{"open-water swim", with(func(e *EligibilityInput) { e.WaterSport = true; e.OpenWater = true }), H, U, H, EligReasonOpenWater},
		{"water sport with GPS (paddling)", with(func(e *EligibilityInput) { e.WaterSport = true }), C, C, C, ""},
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
		})
	}
}

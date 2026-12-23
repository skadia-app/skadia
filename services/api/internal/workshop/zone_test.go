package workshop

import (
	"errors"
	"testing"
)

func TestDeriveZone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		recent  []string
		profile string
		zone    string
		source  string
	}{
		{"chosen profile zone", []string{"Europe/Berlin", "Europe/Berlin"}, "America/Chicago", "America/Chicago", ZoneFromProfile},
		{"most frequent", []string{"Europe/Vienna", "Europe/Berlin", "Europe/Berlin"}, "UTC", "Europe/Berlin", ZoneFromActivities},
		{"tie keeps newest", []string{"Asia/Tokyo", "Europe/Berlin", "Europe/Berlin", "Asia/Tokyo"}, "", "Asia/Tokyo", ZoneFromActivities},
		{"fixed offsets are no zones", []string{"+01:00", "+01:00", "Europe/Paris"}, "", "Europe/Paris", ZoneFromActivities},
		{"invalid entries ignored", []string{"", "Local", "Mars/Olympus", "+02:00"}, "Europe/Madrid", "Europe/Madrid", ZoneFromProfile},
		{"profile fallback", nil, "America/Denver", "America/Denver", ZoneFromProfile},
		{"profile default", nil, "UTC", "UTC", ZoneFromProfile},
		{"invalid profile", nil, "UTC+02:00", "UTC", ZoneDefault},
		{"local profile", nil, "Local", "UTC", ZoneDefault},
		{"empty", nil, "", "UTC", ZoneDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zone, source := DeriveZone(tc.recent, tc.profile)
			if zone != tc.zone || source != tc.source {
				t.Fatalf("DeriveZone(%q, %q) = %q, %q; want %q, %q", tc.recent, tc.profile, zone, source, tc.zone, tc.source)
			}
		})
	}
}

func TestLegacyReconcileErrorsMatchUnbalanced(t *testing.T) {
	items := []LegacyItem{{Target: Target{GearTarget, "g"}}, {Target: Target{GearTarget, "g"}}}
	_, err := ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: items}, nil)
	assertUnbalanced(t, err, LegacyInvalidIdentity)
	_, err = ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: items[:1]}, []Assignment{{ActivityID: "a", GearID: "missing", StartedAt: legacyAt(10)}})
	assertUnbalanced(t, err, LegacyUnresolvedAssignment)
	huge := 1e308
	_, err = ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: []LegacyItem{
		{Target: Target{PartTarget, "p"}, Values: map[Metric]*float64{DistanceM: &huge}},
		{Target: Target{PartTarget, "q"}, Values: map[Metric]*float64{DistanceM: &huge}},
	}}, nil)
	assertUnbalanced(t, err, LegacyBalanceLoss)
	if _, err = ReconcileLegacy(legacyAt(10), LegacyEvidence{}, nil); err != nil {
		t.Fatalf("empty account: %v", err)
	}
	if _, err = ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: items[:1]}, nil); err != nil {
		t.Fatalf("balanced account: %v", err)
	}
}

func assertUnbalanced(t *testing.T, err error, code string) {
	t.Helper()
	var reconcile *LegacyReconcileError
	if !errors.Is(err, ErrLegacyUnbalanced) || !errors.As(err, &reconcile) || reconcile.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

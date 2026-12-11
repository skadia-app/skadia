package database

import (
	"testing"
)

// TestEnrichmentSettings_ValueAutoCorrectionDefaultAndRoundTrip checks the
// column default for a fresh user and that Update/Get round-trip the flag.
func TestEnrichmentSettings_ValueAutoCorrectionDefaultAndRoundTrip(t *testing.T) {
	e := newVTEnv(t)

	s, err := e.db.GetEnrichmentSettings(e.ctx, e.user)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !s.EnableValueAutoCorrection {
		t.Fatal("default EnableValueAutoCorrection = false, want true")
	}

	s.EnableValueAutoCorrection = false
	if err := e.db.UpdateEnrichmentSettings(e.ctx, e.user, s); err != nil {
		t.Fatalf("update: %v", err)
	}
	s2, err := e.db.GetEnrichmentSettings(e.ctx, e.user)
	if err != nil {
		t.Fatalf("get after update: %v", err)
	}
	if s2.EnableValueAutoCorrection {
		t.Error("EnableValueAutoCorrection = true after storing false")
	}
}

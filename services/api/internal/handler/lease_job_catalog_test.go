package handler

import (
	"maps"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func TestLeaseJobCatalogMetadata(t *testing.T) {
	// Verify the existing dispatch and scheduling declarations without running
	// any job. Adding a new job must make its scheduling class explicit here.
	want := map[string]bool{
		database.JobTypeLoadRecompute:        true,
		database.JobTypeValueCheck:           true,
		database.JobTypeStreamRecompute:      false,
		database.JobTypeCountingRefresh:      false,
		database.JobTypeValueTransition:      false,
		database.JobTypeValueBulk:            true,
		database.JobTypeSegmentEffortZones:   false,
		database.JobTypeRecordingGroupSports: false,
		database.JobTypeSportChanges:         false,
		database.JobTypePrivacyTracks:        true,
		database.JobTypeWorkshopTakeover:     true,
	}
	got := make(map[string]bool, len(leaseJobCatalog))
	var short []string
	for kind, definition := range leaseJobCatalog {
		got[kind] = definition.long
		if definition.run == nil || leaseJobHandlers[kind] == nil {
			t.Errorf("job %q has no handler", kind)
		}
		if !definition.long {
			short = append(short, kind)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("catalog classes = %v, want %v", got, want)
	}
	if len(leaseJobHandlers) != len(want) {
		t.Errorf("handler count = %d, want %d", len(leaseJobHandlers), len(want))
	}
	if all := leaseJobTypes(); !slices.Equal(slices.Sorted(slices.Values(all)), slices.Sorted(maps.Keys(want))) {
		t.Errorf("claimable jobs = %v, want catalog keys", all)
	}
	if eligible := leaseJobShortTypes(); !slices.Equal(slices.Sorted(slices.Values(eligible)), slices.Sorted(slices.Values(short))) {
		t.Errorf("short jobs = %v, want %v", eligible, short)
	}
}

func TestResumableJobOrigins(t *testing.T) {
	for kind := range leaseJobCatalog {
		if database.JobOrigin(kind).Source != dbaccount.JobRow {
			t.Errorf("lease %q must use the job owner", kind)
		}
	}
	for kind := range legacyResumeCatalog {
		if database.JobOrigin(kind).Source == 0 {
			t.Errorf("no origin for %q", kind)
		}
	}
}

package importer

import (
	"context"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMultisportPreflightValidatesBeforeStorage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sessions []*model.ActivityData
		hash     string
		legs     []RecordingLeg
		want     string
	}{
		{"leg count", []*model.ActivityData{{SportType: "cycling"}, {SportType: "running"}}, "recording", []RecordingLeg{{}}, "multisport import describes 1 legs for 2 sessions"},
		{"leg count before missing hash or sport", []*model.ActivityData{{}, nil}, "", []RecordingLeg{{}}, "multisport import describes 1 legs for 2 sessions"},
		{"missing hash before missing sport", []*model.ActivityData{{}, nil}, "", nil, "multisport import requires a file hash and at least two sessions"},
		{"one session", []*model.ActivityData{{SportType: "cycling"}}, "recording", nil, "multisport import requires a file hash and at least two sessions"},
		{"missing hash", []*model.ActivityData{{SportType: "cycling"}, {SportType: "running"}}, "", nil, "multisport import requires a file hash and at least two sessions"},
		{"missing session", []*model.ActivityData{{SportType: "cycling"}, nil}, "recording", nil, "invalid multisport session 2"},
		{"nested recording", []*model.ActivityData{{SportType: "cycling"}, {SportType: "multisport"}}, "recording", nil, "invalid multisport session 2"},
		{"missing sport", []*model.ActivityData{{SportType: "cycling"}, {}}, "recording", nil, "multisport session 2: sport_type is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// With no storage dependencies, reaching persistence would panic.
			got, err := (&Service{}).ProcessMultisport(context.Background(), "synthetic-owner", tc.sessions, nil, tc.hash, "fit", "multisport.fit", ImportMetadata{Legs: tc.legs})
			if got != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("result = %+v, error = %v; want nil, %q", got, err, tc.want)
			}
		})
	}
}

func TestRecordingGearPreservesSourceOrderAndDeduplicates(t *testing.T) {
	meta := ImportMetadata{ImportGearIDs: []string{"bike", "shoes"}, ImportGearCandidates: []string{"watch"}, ImportGearUnavailable: true}
	sessions := []*model.ActivityData{
		{ImportGearIDs: []string{"shoes", "helmet"}, ImportGearCandidates: []string{"watch", "sensor"}},
		{ImportGearIDs: []string{"bike"}, ImportGearUnavailable: true},
	}
	got := recordingGear(meta, sessions)
	if !slices.Equal(got.ImportGearIDs, []string{"bike", "shoes", "helmet"}) || !slices.Equal(got.ImportGearCandidates, []string{"watch", "sensor"}) || got.ImportGearUnavailable {
		t.Fatalf("combined recording gear = %+v", got)
	}
	if !slices.Equal(meta.ImportGearIDs, []string{"bike", "shoes"}) || !slices.Equal(sessions[0].ImportGearIDs, []string{"shoes", "helmet"}) {
		t.Fatal("combining recording gear mutated the input lists")
	}
	missing := recordingGear(ImportMetadata{}, []*model.ActivityData{{ImportGearUnavailable: true}})
	if !missing.ImportGearUnavailable {
		t.Fatal("unavailable gear without resolved items was lost")
	}
}

func TestMultisportPreflightNormalizesSessionsAndCopiesLegMetadata(t *testing.T) {
	sessions := []*model.ActivityData{{SportType: "e_mountain_biking"}, {SportType: "running"}}
	meta := ImportMetadata{Legs: []RecordingLeg{{StravaActivityID: 18}, {}}}
	legs, ids, err := prepareMultisportSessions(sessions, "recording", meta.Legs)
	if err != nil {
		t.Fatal(err)
	}
	if sessions[0].SportType != "cycling" || sessions[0].SubType != "mountain" || !sessions[0].IsElectric {
		t.Fatalf("first normalized session = %+v", sessions[0])
	}
	if !slices.Equal(ids, []int64{18}) || len(legs) != 2 || legs[0].StravaActivityID != 18 || legs[1].StravaActivityID != 0 {
		t.Fatalf("legs = %+v, recording IDs = %v", legs, ids)
	}
	legs[0].StravaActivityID = 19
	if meta.Legs[0].StravaActivityID != 18 {
		t.Fatal("preflight aliased the supplied leg metadata slice")
	}
}

func TestMultisportPreflightPreservesOptionalLegPositions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		provided   []RecordingLeg
		wantIDs    []int64
		wantLegIDs []int64
	}{
		{"no metadata", nil, nil, []int64{0, 0, 0, 0}},
		{"empty metadata", []RecordingLeg{}, nil, []int64{0, 0, 0, 0}},
		{"ordered IDs", []RecordingLeg{{StravaActivityID: 18}, {}, {StravaActivityID: 18}, {StravaActivityID: 7}}, []int64{18, 18, 7}, []int64{18, 0, 18, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := []*model.ActivityData{{SportType: "cycling"}, {SportType: "running"}, {SportType: "cycling"}, {SportType: "running"}}
			legs, ids, err := prepareMultisportSessions(sessions, "recording", tc.provided)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(ids, tc.wantIDs) || (ids == nil) != (tc.wantIDs == nil) || len(legs) != len(tc.wantLegIDs) {
				t.Fatalf("legs = %+v, recording IDs = %v", legs, ids)
			}
			for i, want := range tc.wantLegIDs {
				if legs[i].StravaActivityID != want {
					t.Errorf("leg %d: ID = %d, want %d", i, legs[i].StravaActivityID, want)
				}
			}
		})
	}
}

func TestMultisportCompletedLegsKeepOrderAndCollectGear(t *testing.T) {
	for _, status := range []string{"skipped", "enriched"} {
		t.Run(status, func(t *testing.T) {
			// Completed legs without new details need no storage access.
			m := &multisportImport{
				parent: &model.Activity{ID: "recording"}, resuming: true,
				meta: ImportMetadata{ConflictStrategy: StrategySkip}, legs: make([]RecordingLeg, 2),
				result: &MultisportResult{Status: status},
				sessions: []*model.ActivityData{
					{SportType: "cycling", ImportGearOutcome: model.GearOutcome{Linked: true}},
					{SportType: "running", ImportGearOutcome: model.GearOutcome{Proposed: true}},
				},
			}
			hashes := []string{MultisportSessionHash("recording", 0), MultisportSessionHash("recording", 1)}
			existing := map[string]*model.Activity{hashes[1]: {ID: "run"}, hashes[0]: {ID: "ride"}}
			if err := m.processLegs(context.Background(), existing, hashes, false, false, nil); err != nil {
				t.Fatal(err)
			}
			if m.result.Status != status || len(m.result.Children) != 2 || !m.result.Gear.Linked || !m.result.Gear.Proposed {
				t.Fatalf("recording result = %+v", m.result)
			}
			for i, want := range []string{"ride", "run"} {
				child := m.result.Children[i]
				if child.ActivityID != want || child.Status != "skipped" || child.Stored != existing[hashes[i]] || m.sessions[i].FileHash != hashes[i] {
					t.Errorf("leg %d = %+v, session hash = %q", i, child, m.sessions[i].FileHash)
				}
			}
		})
	}
}

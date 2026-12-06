package handler

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSegmentMatchSportTupleForReprocessUsesCurrentActivityTuple(t *testing.T) {
	mountain := "mountain"
	sportType, subType := segmentMatchSportTupleForReprocess(
		&model.ActivityData{SportType: "unknown", SubType: ""},
		&model.Activity{SportType: "cycling", SubType: &mountain},
	)
	if sportType != "cycling" || subType != "mountain" {
		t.Fatalf("match tuple = (%q, %q), want (cycling, mountain)", sportType, subType)
	}
}

func TestMovingTimeSportTupleForReprocess(t *testing.T) {
	mountain := "mountain"
	parsed := &model.ActivityData{SportType: "unknown"}
	stored := &model.Activity{SportType: "cycling", SubType: &mountain}

	// Sport columns stay as stored: moving time follows the stored tuple.
	if st, sub := movingTimeSportTupleForReprocess(parsed, stored, false); st != "cycling" || sub != "mountain" {
		t.Fatalf("kept sport tuple = (%q, %q), want (cycling, mountain)", st, sub)
	}
	// Sport columns are rewritten from the file: moving time follows the parsed tuple.
	if st, sub := movingTimeSportTupleForReprocess(parsed, stored, true); st != "unknown" || sub != "" {
		t.Fatalf("rewritten sport tuple = (%q, %q), want (unknown, \"\")", st, sub)
	}
	// Stored activity unavailable: fall back to the parsed tuple.
	if st, _ := movingTimeSportTupleForReprocess(parsed, nil, false); st != "unknown" {
		t.Fatalf("fallback sport = %q, want unknown", st)
	}
}

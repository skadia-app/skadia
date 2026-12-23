package garmin

import (
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

func TestFITResult(t *testing.T) {
	db, userID := garminCoursesTestDB(t)
	at := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	encode := func(messages ...proto.Message) []byte {
		t.Helper()
		raw, err := encodeSyntheticFIT(messages)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	climb := [][2]float64{{10, 20}, {10.01, 20}}
	disabled := encode(syntheticFileID(typedef.FileSegment, at),
		mesgdef.NewSegmentId(nil).SetName("Test climb").SetSport(typedef.SportCycling).SetEnabled(typedef.BoolFalse).ToMesg(nil))
	for _, tc := range []struct {
		name string
		kind uint8
		raw  []byte
		want FITResult
	}{
		{"segment", fitFileTypeSegment, syntheticSegmentFIT(t, typedef.SportCycling, climb...), FITResult{Handled: true, ImportType: "segment"}},
		{"segment again", fitFileTypeSegment, syntheticSegmentFIT(t, typedef.SportCycling, climb...), FITResult{Handled: true, ImportType: "segment", Skipped: "duplicate"}},
		{"disabled segment", fitFileTypeSegment, disabled, FITResult{Handled: true, ImportType: "segment", Skipped: "disabled"}},
		{"segment without a track", fitFileTypeSegment, syntheticSegmentFIT(t, typedef.SportCycling), FITResult{Handled: true, ImportType: "segment", Skipped: "no_geometry"}},
		{"empty workout", fitFileTypeWorkout, encode(syntheticFileID(typedef.FileWorkout, at)), FITResult{Handled: true, ImportType: "workout", Skipped: "no_data"}},
		{"sensor file without measurements", fitFileTypeMonitoringB, encode(syntheticFileID(typedef.FileMonitoringB, at)), FITResult{Handled: true, ImportType: "monitoring", Skipped: "no_data"}},
		{"activity", fitFileTypeActivity, nil, FITResult{ImportType: "activity"}},
		{"unknown type", 200, nil, FITResult{}},
	} {
		tc.want.Type = tc.kind
		archive := &archiveOnly{}
		got, err := RouteFITByType(t.Context(), db, archive, tc.raw, userID, tc.kind)
		if err != nil || got != tc.want {
			t.Errorf("%s: %+v, %v, want %+v", tc.name, got, err, tc.want)
		}
		if archived := len(archive.files) == 1; archived != tc.want.Handled {
			t.Errorf("%s: archived %d files", tc.name, len(archive.files))
		}
	}

	// Without an archive nothing counts as imported or skipped.
	for kind, raw := range map[uint8][]byte{fitFileTypeSegment: disabled, fitFileTypeWorkout: encode(syntheticFileID(typedef.FileWorkout, at))} {
		if got, err := RouteFITByType(t.Context(), db, nil, raw, userID, kind); err == nil || got.Skipped != "" || got.ImportType == "" {
			t.Errorf("type %d without an archive: %+v, %v", kind, got, err)
		}
	}
}

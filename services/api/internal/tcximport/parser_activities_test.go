package tcximport

import (
	"strings"
	"testing"
)

func TestParseTCXTellsOfFurtherActivities(t *testing.T) {
	const activity = `<Activity Sport="Biking"><Id>2026-05-01T08:00:00Z</Id><Lap StartTime="2026-05-01T08:00:00Z"><TotalTimeSeconds>60</TotalTimeSeconds></Lap></Activity>`
	for n := 1; n <= 2; n++ {
		data, err := ParseTCX(strings.NewReader(`<TrainingCenterDatabase><Activities>`+strings.Repeat(activity, n)+`</Activities></TrainingCenterDatabase>`), "ride.tcx")
		if err != nil || data.MoreRecordings != (n > 1) {
			t.Errorf("%d activities: %+v, %v", n, data, err)
		}
	}
}

package database

import (
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Of two different sleeps that the platform names for one day the one of the
// newer state counts in every order, within one state the longer one.
func TestHealthSleepStates(t *testing.T) {
	seed, db := &DB{Pool: testdb.Open(t)}, strictDB(t)
	type stated struct {
		testSleep
		state string
	}
	wrong := testSleep{"garmin", "2026-03-02", 8, 18, 600, 20}
	night := testSleep{"garmin", "2026-03-02", -1, 5, 4000, 80}
	nap := testSleep{"garmin", "2026-03-02", 20, 21, 300, 10}
	const kept = "2026-03-02 01T23:00-02T05:00 deep 4000 score 80 garmin"
	for name, tc := range map[string]struct {
		in   []stated
		want []string
	}{
		"corrected to a shorter night":   {[]stated{{wrong, "2026-03-02T19:00:00"}, {night, "2026-03-03T08:00:00"}}, []string{kept}},
		"fetch on the day of an archive": {[]stated{{wrong, "2026-03-03"}, {night, "2026-03-03T08:00:00"}}, []string{kept}},
		"between two archives":           {[]stated{{wrong, "2026-03-03"}, {night, "2026-03-04"}}, []string{kept}},
		"older night is longer":          {[]stated{{night, "2026-03-04T08:00:00"}, {nap, "2026-03-03"}, {wrong, "2026-03-03T08:00:00"}}, []string{kept}},
		"nap of the same archive":        {[]stated{{night, "2026-03-04"}, {nap, "2026-03-04"}, {wrong, "2026-03-03"}}, []string{kept}},
		"without a state":                {[]stated{{wrong, ""}, {night, "2026-03-03"}}, []string{kept}},
		"device file of the wrong night": {[]stated{{wrong, "2026-03-03"}, {night, "2026-03-04"},
			{testSleep{"garmin_fit", "2026-03-02", 8, 18, 0, 0}, ""}}, []string{kept}},
		"confirmed by a person": {[]stated{{testSleep{"manual_override", "2026-03-02", 8, 18, 500, 30}, ""}, {night, "2026-03-04"}},
			[]string{"2026-03-02 02T08:00-02T18:00 deep 500 score 30 manual_override"}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, order := range permutations(len(tc.in)) {
				uid := insertHealthTestUser(t, seed, "UTC")
				ctx := dbaccount.As(t.Context(), uid)
				for pass := range 2 {
					for _, i := range order {
						s := tc.in[i].record(uid)
						s.Origin = model.HealthOrigin{ExportState: tc.in[i].state}
						if err := db.UpsertHealthSleep(ctx, s); err != nil {
							t.Fatalf("order %v, record %d: %v", order, i, err)
						}
					}
					if got := sleepRows(t, seed, uid); !reflect.DeepEqual(got, tc.want) {
						t.Fatalf("order %v, pass %d:\n got %q\nwant %q", order, pass+1, got, tc.want)
					}
				}
			}
		})
	}
}

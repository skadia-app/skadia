package importer

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Exercise the real duplicate enrichment writer after its PreserveExistingSport
// decision, not just the Garmin metadata helper that prepares the incoming tuple.
func TestDuplicateEnrichmentMovingTimeUsesFinalSubtype(t *testing.T) {
	for _, preserve := range []bool{false, true} {
		t.Run(map[bool]string{false: "accept subtype", true: "retain stored subtype"}[preserve], func(t *testing.T) {
			e := newIVEnv(t)
			stored, err := e.db.InsertActivity(e.ctx, e.user, &model.ActivityData{SportType: "wheelchair_push", FileFormat: "gpx", StartedAt: ivStart, EndedAt: ivStart.Add(30 * time.Second), ElapsedTimeS: 30})
			if err != nil {
				t.Fatal(err)
			}
			incoming := &model.ActivityData{SportType: "wheelchair_push", SubType: "run_speed", FileFormat: "gpx", StartedAt: ivStart, EndedAt: ivStart.Add(30 * time.Second), ElapsedTimeS: 30, MovingTimeS: 30,
				Streams: []model.StreamPoint{{Time: ivStart, SpeedMS: new(0.3)}, {Time: ivStart.Add(30 * time.Second), SpeedMS: new(0.3)}},
			}
			activityutil.RecomputeMovingTimeForSport(incoming, incoming.SportType, incoming.SubType)
			if incoming.MovingTimeS != 0 {
				t.Fatalf("incoming moving=%d", incoming.MovingTimeS)
			}
			if _, err := enrichActivity(e.ctx, e.db, stored.ID, stored, incoming, preserve); err != nil {
				t.Fatal(err)
			}
			got, err := e.db.GetActivity(e.ctx, stored.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantMoving, wantSub := 0, "run_speed"
			if preserve {
				wantMoving, wantSub = 30, ""
			}
			subtype := ""
			if got.SubType != nil {
				subtype = *got.SubType
			}
			if incoming.MovingTimeS != wantMoving || subtype != wantSub || got.SportType != "wheelchair_push" {
				t.Fatalf("moving=%d subtype=%s sport=%s", incoming.MovingTimeS, subtype, got.SportType)
			}
		})
	}
}

package importer

import (
	"context"
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// A failed lookup by platform ID must not read as "not there": the import would
// add the activity a second time.
func TestPlatformLookupFailureStopsTheImport(t *testing.T) {
	for _, tt := range []struct {
		column string
		meta   ImportMetadata
	}{
		{"garmin_activity_id", ImportMetadata{GarminActivityID: 901}},
		{"strava_activity_id", ImportMetadata{StravaActivityID: 901}},
		{"komoot_tour_id", ImportMetadata{KomootTourID: 901}},
	} {
		t.Run(tt.column, func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			e.exec(`INSERT INTO activities(user_id,file_hash,sport_type,started_at,`+tt.column+`)
				VALUES($1,'another','running',now(),901)`, e.user)
			pool, sw := strict.Open(t, testdb.FailQueries("AND "+tt.column+" = $2"))
			e.svc.DB = &database.DB{Pool: pool, Accounts: sw}

			_, err := e.svc.ProcessActivity(dbaccount.As(t.Context(), e.user), e.user, retryLeg(ivStart), []byte("new file"), tt.meta)

			if !errors.Is(err, context.Canceled) {
				t.Errorf("import error = %v, want the failed lookup", err)
			}
			var count int
			if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM activities WHERE user_id = $1`, e.user).Scan(&count); err != nil || count != 1 {
				t.Fatalf("activities = %d, %v, want only the one already there", count, err)
			}
		})
	}
}

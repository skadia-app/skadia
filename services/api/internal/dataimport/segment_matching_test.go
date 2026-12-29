package dataimport_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/handler"
)

func TestImportSegmentVersionEligibility(t *testing.T) {
	db, user, segment := dataimport.ImportSegmentVersionFixture(t, []any{map[string]any{"sport": "cycling"}}, true)
	ctx := t.Context()
	for kind, want := range map[string]int{"cycling": 1, "running": 0} {
		t.Run(kind, func(t *testing.T) {
			activity := uuid.NewString()
			at := time.Now().UTC()
			if _, err := db.Pool.Exec(ctx, `INSERT INTO activities(id,user_id,sport_type,started_at,file_hash,has_gps)
    VALUES($1,$2,$3,$4,$5,true)`, activity, user, kind, at, uuid.NewString()); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_streams(activity_id,time,lat,lng)
    SELECT $1,$2::timestamptz+i*interval '3 seconds',49+i*0.0002,8+i*0.0002 FROM generate_series(0,5) i`, activity, at); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_tracks(activity_id,track_full,point_count)
    VALUES($1,ST_GeomFromText('LINESTRING(8 49,8.001 49.001)',4326),6)`, activity); err != nil {
				t.Fatal(err)
			}
			if err := handler.MatchActivitySegments(ctx, db, activity, user); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM segment_efforts
    WHERE activity_id=$1 AND segment_id=$2 AND user_id=$3 AND superseded_at IS NULL`, activity, segment, user).Scan(&count); err != nil || count != want {
				t.Fatalf("%s: %d stored efforts, want %d: %v", kind, count, want, err)
			}
		})
	}
}

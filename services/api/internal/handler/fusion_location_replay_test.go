package handler

import (
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFusionFITAttachmentRefusesMissingStoredLocations(t *testing.T) {
	for _, tc := range []struct {
		name       string
		start, end bool
	}{
		{name: "neither"},
		{name: "start only", start: true},
		{name: "end only", end: true},
		{name: "both", start: true, end: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEditWindowFixture(t)
			ctx := t.Context()
			id := insertMinimalActivity(t, f.h.DB, f.userID)
			setFusionTestWindows(t, f.h.DB, reprocessFITStart, id)
			// These points came from a session summary, not GPS samples.
			// A single zero coordinate is not a missing point.
			if _, err := f.pool.Exec(ctx, `UPDATE activities SET has_gps=false,
				start_location=CASE WHEN $2 THEN ST_SetSRID(ST_MakePoint(12.5, 0), 4326) END,
				end_location=CASE WHEN $3 THEN ST_SetSRID(ST_MakePoint(0, -19.75), 4326) END
				WHERE id=$1`, id, tc.start, tc.end); err != nil {
				t.Fatal(err)
			}
			insertStreams(t, f.h.DB, id, []model.StreamPoint{
				{Time: reprocessFITStart, HeartRate: new(int16(130))},
				{Time: reprocessFITStart.Add(time.Minute), HeartRate: new(int16(140))},
			})
			act, err := f.h.DB.GetActivity(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.h.fitLevelMerge(ctx, fusionFinalizeParams{userID: f.userID, merged: act})
			if tc.start || tc.end {
				if err == nil || strings.Contains(err.Error(), "start_location") != tc.start || strings.Contains(err.Error(), "end_location") != tc.end {
					t.Fatalf("expected attachment refusal for populated endpoints only: %v", err)
				}
			} else if err != nil {
				t.Fatalf("unexpected attachment refusal with no stored points: %v", err)
			}
			var fileID *string
			var startLat, startLng, endLat, endLng *float64
			var uploaded int
			if err := f.pool.QueryRow(ctx, `SELECT file_id,ST_Y(start_location),ST_X(start_location),
				ST_Y(end_location),ST_X(end_location), (SELECT count(*) FROM user_files WHERE parent_id=$1)
				FROM activities WHERE id=$1`, id).Scan(&fileID, &startLat, &startLng, &endLat, &endLng, &uploaded); err != nil {
				t.Fatal(err)
			}
			if tc.start {
				if startLat == nil || startLng == nil || *startLat != 0 || *startLng != 12.5 {
					t.Fatal("stored start point lost or changed")
				}
			} else if startLat != nil || startLng != nil {
				t.Fatal("attachment invented a start point")
			}
			if tc.end {
				if endLat == nil || endLng == nil || *endLat != -19.75 || *endLng != 0 {
					t.Fatal("stored end point lost or changed")
				}
			} else if endLat != nil || endLng != nil {
				t.Fatal("attachment invented an end point")
			}
			if tc.start || tc.end {
				if fileID != nil || uploaded != 0 {
					t.Fatalf("refusal stored a replacement: file=%v count=%d", fileID, uploaded)
				}
			} else if fileID == nil || uploaded != 1 {
				t.Fatalf("successful attachment missing a replacement: file=%v count=%d", fileID, uploaded)
			}
		})
	}
}

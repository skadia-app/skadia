package handler

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// sidecarActivity stores a JSON source file and an activity row of the given
// original format pointing at it.
func (f sportFlowFixture) sidecarActivity(t *testing.T, format string, blob []byte, extraSQL string) string {
	t.Helper()
	ctx := context.Background()
	fileID := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path,
			 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
		VALUES ($1, $2, 'activity', 'local', $3, 'application/json', 'synthetic.json', $4, false, false, 'active')`,
		fileID, f.userID, "/synthetic/"+fileID, len(blob)); err != nil {
		t.Fatalf("insert user file: %v", err)
	}
	f.fs.mu.Lock()
	f.fs.blobs[fileID] = blob
	f.fs.mu.Unlock()

	activityID := uuid.NewString()
	started := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, parsed_sport_type, started_at, ended_at, elapsed_time_s,
		                        file_id, original_file_format, original_filename, is_manual_entry, tss, workout_feel)
		VALUES ($1, $2, 'cycling', 'cycling', $3, $4, 3600, $5, $6, 'synthetic.json', false, 40, 2)`,
		activityID, f.userID, started, started.Add(time.Hour), fileID, format); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if extraSQL != "" {
		if _, err := f.pool.Exec(ctx, "UPDATE activities SET "+extraSQL+" WHERE id = $1", activityID); err != nil {
			t.Fatalf("extra update: %v", err)
		}
	}
	return activityID
}

type sidecarRow struct {
	ended         *time.Time
	elapsed       *int
	moving        *int
	manual        bool
	tss           *float64
	feel          *int
	avgHR         *float64
	elevationLoss *float64
}

func (f sportFlowFixture) sidecarRow(t *testing.T, id string) sidecarRow {
	t.Helper()
	var r sidecarRow
	if err := f.pool.QueryRow(context.Background(), `SELECT ended_at, elapsed_time_s, moving_time_s, is_manual_entry,
		tss, workout_feel, avg_heart_rate, elevation_loss_m FROM activities WHERE id = $1`, id).
		Scan(&r.ended, &r.elapsed, &r.moving, &r.manual, &r.tss, &r.feel, &r.avgHR, &r.elevationLoss); err != nil {
		t.Fatal(err)
	}
	return r
}

const manualSidecarJSON = `{"schema_version":1,"file_format":"manual","sport_type":"cycling","started_at":"2021-06-13T07:00:00Z","distance_m":5000,"is_manual_entry":true,"source":"manual","created_at":"2021-06-13T07:00:00Z"}`

const csvSidecarOldJSON = `{"schema_version":1,"file_format":"strava_csv","sport_type":"cycling","started_at":"2021-06-13T07:00:00Z","elapsed_time_s":3600,"distance_m":5000,"source":"Strava","source_fields":{"Bewegungszeit":"3500","Durchschnittliche Herzfrequenz":"140","Max. Herzfrequenz":"190"},"created_at":"2021-06-13T07:00:00Z"}`

func TestReprocessManualSidecarKeepsStoredValues(t *testing.T) {
	for _, scope := range [][]string{{"metrics", "sport_type"}, {"metrics"}} {
		f := newSportFlowFixture(t)
		id := f.sidecarActivity(t, "manual", []byte(manualSidecarJSON), "")
		f.reprocess(t, id, scope...)
		r := f.sidecarRow(t, id)
		if r.ended == nil || r.elapsed == nil || *r.elapsed != 3600 {
			t.Fatalf("scope %v: ended_at/elapsed lost: %+v", scope, r)
		}
		if !r.manual {
			t.Fatalf("scope %v: is_manual_entry not restored", scope)
		}
		if r.tss == nil || *r.tss != 40 || r.feel == nil || *r.feel != 2 {
			t.Fatalf("scope %v: tss/workout_feel lost: %+v", scope, r)
		}
	}
}

func TestReprocessOldCSVSidecarRecoversAndKeeps(t *testing.T) {
	for _, scope := range [][]string{{"metrics", "sport_type"}, {"metrics"}} {
		f := newSportFlowFixture(t)
		id := f.sidecarActivity(t, "strava_csv", []byte(csvSidecarOldJSON), "elevation_loss_m = 40")
		f.reprocess(t, id, scope...)
		r := f.sidecarRow(t, id)
		if r.moving == nil || *r.moving != 3500 || r.avgHR == nil || *r.avgHR != 140 {
			t.Fatalf("scope %v: source fields not recovered: %+v", scope, r)
		}
		if r.elevationLoss == nil || *r.elevationLoss != 40 {
			t.Fatalf("scope %v: stored elevation loss lost", scope)
		}
		if r.ended == nil || r.manual || r.tss == nil || *r.tss != 40 || r.feel == nil || *r.feel != 2 {
			t.Fatalf("scope %v: columns outside the sidecar changed: %+v", scope, r)
		}
	}
}

func TestReprocessSidecarStreamScopesKeepChildRows(t *testing.T) {
	f := newSportFlowFixture(t)
	id := f.sidecarActivity(t, "strava_csv", []byte(csvSidecarOldJSON), "")
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO activity_sensors (activity_id, device_index, source_type) VALUES ($1, 0, 'heart_rate')`, id); err != nil {
		t.Fatalf("seed sensor row: %v", err)
	}
	f.reprocess(t, id, "sensors", "details")
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM activity_sensors WHERE activity_id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("sensor rows = %d, want 1 kept", n)
	}
}

func TestReprocessSidecarSelectiveRuleSources(t *testing.T) {
	original := []byte(`{"file_format":"manual","sport_type":"cycling","started_at":"2021-06-13T07:00:00Z","title":"from original"}`)
	for _, tc := range []struct {
		name               string
		initial, remaining []string
	}{
		{"sensors and totals ready", []string{"light", "stage1"}, nil},
		{"sensors and totals pending", []string{"light", "sensors", "stage1", "totals"}, []string{"sensors", "totals"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSportFlowFixture(t)
			id := f.sidecarActivity(t, "manual", original, "title = 'stored'")
			if err := f.h.DB.SetRuleSourcesUnavailable(t.Context(), f.userID, id, true, tc.initial...); err != nil {
				t.Fatal(err)
			}

			check := func(wantTitle string, wantPending []string) {
				t.Helper()
				var title string
				var pending []string
				err := f.pool.QueryRow(t.Context(), `
					SELECT title, rule_unavailable_sources
					  FROM activities WHERE id = $1`, id).Scan(&title, &pending)
				if err != nil {
					t.Fatal(err)
				}
				slices.Sort(pending)
				if title != wantTitle || !slices.Equal(pending, wantPending) {
					t.Fatalf("title = %q, pending = %v, want %q and %v", title, pending, wantTitle, wantPending)
				}
			}

			f.reprocess(t, id, "tags")
			check("stored", tc.initial)
			// A sidecar can refresh scalar fields but cannot supply sensor or stream rows.
			f.reprocess(t, id, "sensors", "details")
			check("from original", tc.remaining)
		})
	}
}

// A description that was changed or cleared stays. Only an activity that never
// had one gets the text of the original.
func TestReprocessSidecarKeepsDescription(t *testing.T) {
	original := []byte(`{"file_format":"manual","sport_type":"cycling","started_at":"2021-06-13T07:00:00Z","description":"from original"}`)
	for stored, want := range map[string]string{"'changed'": "changed", "''": "", "NULL": "from original"} {
		f := newSportFlowFixture(t)
		id := f.sidecarActivity(t, "manual", original, "description = "+stored)
		f.reprocess(t, id, "sensors", "details")
		var got string
		if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE(description, 'missing') FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("stored %s: description = %q, want %q", stored, got, want)
		}
	}
}

func TestReprocessSidecarAfterStreamEnrichment(t *testing.T) {
	for format, original := range map[string]string{"manual": manualSidecarJSON, "strava_csv": csvSidecarOldJSON} {
		t.Run(format, func(t *testing.T) {
			f := newSportFlowFixture(t)
			id := f.sidecarActivity(t, format, []byte(original), "garmin_activity_id = 123456")
			svc := importer.NewService(f.h.DB, nil, nil)
			defer svc.Close()
			ctx := t.Context()
			start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)
			data := &model.ActivityData{
				FileHash: "track-export", FileFormat: "fit", SportType: "cycling", StartedAt: start,
				ElapsedTimeS: 3600, DistanceM: 6000,
				Streams: []model.StreamPoint{{Time: start, HeartRate: new(int16(130))}, {Time: start.Add(time.Minute), HeartRate: new(int16(150))}},
			}
			got, err := svc.ProcessActivity(ctx, f.userID, data, nil, importer.ImportMetadata{GarminActivityID: 123456, ConflictStrategy: importer.StrategyEnrichMissing})
			if err != nil || got.ActivityID != id || !got.ShouldPostProcess() {
				t.Fatalf("enrichment = %+v, %v", got, err)
			}
			if err := svc.PostProcess(ctx, f.userID, id, data, "", "fit", "track.fit"); err != nil {
				t.Fatal(err)
			}
			f.reprocess(t, id, "metrics", "streams", "sensors", "details")
			a, err := f.h.DB.GetActivity(ctx, id)
			if err != nil || a.OriginalFileFormat == nil || *a.OriginalFileFormat != format || a.DistanceM == nil || *a.DistanceM != 5000 {
				t.Fatalf("lost original or sidecar totals: %v", err)
			}
			points, err := f.h.DB.GetStreams(ctx, id)
			if err != nil || len(points) != 2 || points[1].HeartRate == nil || *points[1].HeartRate != 150 {
				t.Fatalf("enriched streams changed: %d points, %v", len(points), err)
			}
		})
	}
}

func TestReprocessManualSidecarRecoversWindow(t *testing.T) {
	f := newSportFlowFixture(t)
	for _, stale := range []string{"elapsed_time_s=44", "ended_at=NULL", "ended_at=started_at - interval '1 minute'"} {
		id := f.sidecarActivity(t, "manual", []byte(manualSidecarJSON), stale)
		f.reprocess(t, id, "metrics")
		got := f.sidecarRow(t, id)
		if got.ended == nil || !got.ended.Equal(time.Date(2021, 6, 13, 8, 0, 0, 0, time.UTC)) || got.elapsed == nil || *got.elapsed != 3600 {
			t.Errorf("%s: wrong duration or end after replay: %+v", stale, got)
		}
	}
}

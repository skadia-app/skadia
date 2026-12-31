package importer

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func detailImportData(virtual bool) *model.ActivityData {
	points := make([]model.StreamPoint, 0, 61)
	for i := range 61 {
		points = append(points, model.StreamPoint{Time: ivStart.Add(time.Duration(i*10) * time.Second), Lat: new(ivLat0 + 50*float64(i)/geo.MetersPerDegreeLat), Lng: new(ivLng0)})
	}
	return &model.ActivityData{FileFormat: "gpx", FileHash: "synthetic-detail-original", SportType: "cycling", IsVirtual: virtual, HasGPS: true,
		StartedAt: ivStart, EndedAt: ivStart.Add(10 * time.Minute), ElapsedTimeS: 600, Streams: points,
		TrackPoints: []model.TrackPoint{{Lat: ivLat0, Lng: ivLng0}, {Lat: ivLat0 + .001, Lng: ivLng0}}}
}

// A real SQL failure after the sport update must roll back the entire replacement.
func TestReplacementSportDetailsRollbackWithFileIdentity(t *testing.T) {
	e := newIVEnv(t)
	meta := ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyEnrichMissing, PreserveExistingSport: true}
	original := detailImportData(false)
	first, err := e.svc.ProcessActivity(e.ctx, e.user, original, nil, meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.PostProcess(e.ctx, e.user, first.ActivityID, original, "", "gpx", "synthetic.gpx"); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var state string
		err := e.db.Pool.QueryRow(e.ctx, `SELECT jsonb_build_array(a.sport_type,a.sub_type,a.parsed_sport_type,a.parsed_sub_type,
            a.is_indoor,a.is_electric,a.is_virtual,a.exclude_from_heatmap,a.file_hash,a.file_id,a.import_pending_hash,
            a.distance_m,a.moving_time_s,
            (SELECT jsonb_agg(to_jsonb(h) ORDER BY to_jsonb(h)::text) FROM heatmap_lines h WHERE h.activity_id=a.id))::text
            FROM activities a WHERE a.id=$1`, first.ActivityID).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := snapshot()
	// The map draws the lines. The former point table stays empty.
	var heatmap, points int
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT (SELECT count(*) FROM heatmap_lines WHERE activity_id=$1),
		(SELECT count(*) FROM heatmap_points WHERE activity_id=$1)`, first.ActivityID).Scan(&heatmap, &points); err != nil || heatmap == 0 || points != 0 {
		t.Fatalf("normal outdoor fixture: %d heatmap lines, %d points, %v; want lines only", heatmap, points, err)
	}
	fn := "synthetic_replacement_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
        IF NEW.id='` + first.ActivityID + `'::uuid AND NEW.import_pending_hash='synthetic-detail-replacement'
        THEN RAISE EXCEPTION 'synthetic replacement failure'; END IF; RETURN NEW; END $$;
        CREATE TRIGGER ` + fn + ` BEFORE UPDATE OF import_pending_hash ON activities FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
	t.Cleanup(func() {
		_, _ = e.db.Pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+fn+` ON activities; DROP FUNCTION IF EXISTS `+fn+`()`)
	})
	incoming := detailImportData(true)
	incoming.FileHash = "synthetic-detail-replacement"
	incoming.SubType = "mountain"
	replace := meta
	replace.ConflictStrategy = StrategyReplaceAll
	if _, err := e.svc.ProcessActivity(e.ctx, e.user, incoming, nil, replace); err == nil || !strings.Contains(err.Error(), "synthetic replacement failure") {
		t.Fatalf("expected replacement SQL failure: %v", err)
	}
	if after := snapshot(); after != before {
		t.Fatal("failed replacement changed sport, flags, file identity, totals or heatmap")
	}
	e.exec(`DROP TRIGGER ` + fn + ` ON activities; DROP FUNCTION ` + fn + `()`)
	result, err := e.svc.ProcessActivity(e.ctx, e.user, incoming, nil, replace)
	if err != nil || result == nil || !result.PostProcessRequired {
		t.Fatalf("successful replacement: %v %v", result, err)
	}
	got, err := e.db.GetActivity(e.ctx, first.ActivityID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SubType == nil || *got.SubType != "mountain" || !got.IsVirtual || !got.Counting.Excluded("heatmap") || got.ImportPendingHash == nil || *got.ImportPendingHash != incoming.FileHash {
		t.Fatal("successful replacement did not commit sport and pending identity together")
	}
}

// The manual edit occurs after the import's initial snapshot, as it can in the UI.
func TestImportedMovingTimeUsesCurrentManualChoice(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "fill missing"
		if replace {
			name = "replace"
		}
		t.Run(name, func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			stale, err := e.db.InsertActivity(e.ctx, e.user, &model.ActivityData{SportType: "wheelchair_push", FileFormat: "gpx", StartedAt: ivStart, EndedAt: ivStart.Add(30 * time.Second), ElapsedTimeS: 30})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.db.UpdateActivity(e.ctx, stale.ID, e.user, &model.ActivityUpdate{SubType: new("walk_speed")}); err != nil {
				t.Fatal(err)
			}
			incoming := &model.ActivityData{SportType: "wheelchair_push", SubType: "run_speed", FileFormat: "gpx", FileHash: "synthetic-manual-import", StartedAt: ivStart, EndedAt: ivStart.Add(30 * time.Second), ElapsedTimeS: 30,
				Streams: []model.StreamPoint{{Time: ivStart, SpeedMS: new(.3)}, {Time: ivStart.Add(30 * time.Second), SpeedMS: new(.3)}}}
			activityutil.RecomputeMovingTimeForSport(incoming, incoming.SportType, incoming.SubType)
			if incoming.MovingTimeS != 0 {
				t.Fatal("run-speed fixture must start with zero moving seconds")
			}
			if replace {
				unlock, err := e.svc.acquirePostProcessLocks(e.ctx, stale.ID)
				if err != nil {
					t.Fatal(err)
				}
				err = e.svc.replaceActivityLocked(e.ctx, stale, incoming, true, nil)
				unlock()
				if err != nil {
					t.Fatal(err)
				}
			} else if _, err := e.db.EnrichImportedActivity(e.ctx, stale.UserID, stale.ID, incoming, true); err != nil {
				t.Fatal(err)
			}
			got, err := e.db.GetActivity(e.ctx, stale.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !got.SportTypeIsManual || got.SubType == nil || *got.SubType != "walk_speed" || got.MovingTimeS == nil || *got.MovingTimeS != 30 || incoming.MovingTimeS != 30 {
				t.Fatal("import did not use the committed manual subtype for moving time")
			}
		})
	}
}

func TestMetadataSidecarFollowsFinalGear(t *testing.T) {
	for _, recording := range []bool{false, true} {
		for _, failGear := range []bool{false, true} {
			name := "single"
			if recording {
				name = "stored recording"
			}
			if failGear {
				name += " gear error"
			}
			t.Run(name, func(t *testing.T) {
				e := newIVEnv(t)
				e.setSwitch(false)
				dir := t.TempDir()
				fs := shadowfs.NewUnifiedShadowFS(e.db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 50<<20, "", "", "")
				e.svc.ShadowFS = fs
				original := detailImportData(false)
				body := []byte("synthetic original recording")
				file, err := fs.Put(e.ctx, shadowfs.FileEntry{UserID: e.user, FileType: "activity", ContentType: "application/gpx+xml", FileName: "synthetic.gpx", SizeBytes: int64(len(body)), FileHash: original.FileHash}, bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				meta := ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyEnrichMissing, PreserveExistingSport: true}
				first, err := e.svc.ProcessActivity(e.ctx, e.user, original, nil, meta)
				if err != nil {
					t.Fatal(err)
				}
				if err := e.svc.PostProcess(e.ctx, e.user, first.ActivityID, original, file.ID, "gpx", "synthetic.gpx"); err != nil {
					t.Fatal(err)
				}
				gear, err := e.db.CreateGear(e.ctx, e.user, &model.GearCreate{Name: "Synthetic road bike", Type: "bike"})
				if err != nil {
					t.Fatal(err)
				}
				if failGear {
					fn := "synthetic_gear_" + strings.ReplaceAll(uuid.NewString(), "-", "")
					e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
                        IF NEW.activity_id='` + first.ActivityID + `'::uuid THEN RAISE EXCEPTION 'synthetic metadata gear failure'; END IF; RETURN NEW; END $$;
                        CREATE TRIGGER ` + fn + ` BEFORE INSERT ON activity_gear_assignments FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
					t.Cleanup(func() {
						_, _ = e.db.Pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+fn+` ON activity_gear_assignments; DROP FUNCTION IF EXISTS `+fn+`()`)
					})
				}
				incoming := detailImportData(true)
				incoming.ImportGearIDs = []string{gear.ID}
				var result *ActivityResult
				if recording {
					result, err = e.svc.enrichRecordingPart(e.ctx, e.user, first.ActivityID, nil, incoming, meta, false)
				} else {
					result, err = e.svc.ProcessActivity(e.ctx, e.user, incoming, nil, meta)
				}
				if failGear {
					if err == nil || !strings.Contains(err.Error(), "synthetic metadata gear failure") {
						t.Fatalf("expected metadata gear failure: %v", err)
					}
				} else if err != nil || result == nil || result.PostProcessRequired {
					t.Fatalf("metadata-only import: %v %v", result, err)
				}
				companion, err := fs.GetCompanion(e.ctx, e.user, file.ID, ".meta")
				if err != nil {
					t.Fatal(err)
				}
				saved, err := sidecar.ReadMeta(companion)
				if err != nil {
					t.Fatal(err)
				}
				if !saved.IsVirtual || !saved.ExcludeFromHeatmap {
					t.Fatal("committed sport details absent from final sidecar")
				}
				if failGear {
					if saved.GearID != "" || saved.GearName != "" {
						t.Fatal("failed gear assignment appeared in sidecar")
					}
				} else if saved.GearID != gear.ID || saved.GearName != "Synthetic road bike" {
					t.Fatal("final gear missing from sidecar")
				}
			})
		}
	}
}

// The lifts of the former recording go with it, also if the new one gets no
// detection: because it is switched off or because there is no GPS.
func TestImportRemovesLiftsOfFormerRecording(t *testing.T) {
	for _, hasGPS := range []bool{true, false} {
		t.Run(fmt.Sprintf("gps=%t", hasGPS), func(t *testing.T) {
			e := newIVEnv(t)
			data := detailImportData(false)
			first, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{})
			if err != nil {
				t.Fatal(err)
			}
			settings, err := e.db.GetEnrichmentSettings(e.ctx, e.user)
			if err != nil {
				t.Fatal(err)
			}
			settings.EnableLiftDetection = false
			if err := e.db.UpdateEnrichmentSettings(e.ctx, e.user, settings); err != nil {
				t.Fatal(err)
			}
			if _, err := e.db.Pool.Exec(e.ctx, `
				INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, distance_m, ascent_m, descent_m, confidence, source, confirmed)
				SELECT id, started_at, started_at + interval '5 minutes', 300, 600, 100, 0, 'high', 'heuristic', true FROM activities WHERE id = $1`, first.ActivityID); err != nil {
				t.Fatal(err)
			}
			if _, err := e.db.Pool.Exec(e.ctx, `UPDATE activities SET has_gps = $2, lift_count = 1, lift_distance_m = 600 WHERE id = $1`, first.ActivityID, hasGPS); err != nil {
				t.Fatal(err)
			}
			if err := e.svc.PostProcess(e.ctx, e.user, first.ActivityID, data, "", "gpx", "synthetic.gpx"); err != nil {
				t.Fatal(err)
			}
			var candidates, lifts int
			if err := e.db.Pool.QueryRow(e.ctx, `
				SELECT (SELECT count(*) FROM activity_lift_candidates WHERE activity_id = a.id), lift_count FROM activities a WHERE id = $1`,
				first.ActivityID).Scan(&candidates, &lifts); err != nil {
				t.Fatal(err)
			}
			if candidates != 0 || lifts != 0 {
				t.Errorf("after the import: %d candidates, %d lifts; want none", candidates, lifts)
			}
		})
	}
}

package garmin

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type identityArchiveEntry struct {
	name string
	raw  []byte
}

func identityArchive(t *testing.T, entries []identityArchiveEntry) *DirSource {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_0-_Part1.zip")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for _, entry := range entries {
		w, err := writer.Create(entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entry.raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return NewDirSource(dir)
}

func newIdentityLinks(start time.Time, id int64) garminActivityLinks {
	return garminActivityLinks{summaries: map[int64]int64{start.Unix(): id}, candidates: map[int64]garminRecordingCandidates{}, claims: map[int64]string{}}
}

func TestGarminRecordingCandidateEvidence(t *testing.T) {
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		offsets []int
		hashes  []string
		want    []bool
	}{
		{"exact then nearby", []int{0, 5}, []string{"first", "second"}, []bool{true, false}},
		{"nearby then exact", []int{5, 0}, []string{"first", "second"}, []bool{false, true}},
		{"two exact recordings", []int{0, 0}, []string{"first", "second"}, []bool{false, false}},
		{"two nearby recordings", []int{5, 30}, []string{"first", "second"}, []bool{false, false}},
		{"one nearby recording", []int{5}, []string{"first"}, []bool{true}},
		{"same original twice", []int{0, 0}, []string{"same", "same"}, []bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			links := newIdentityLinks(start, 980001)
			for i, seconds := range tc.offsets {
				links.observe(start.Add(time.Duration(seconds)*time.Second), tc.hashes[i])
			}
			for i, seconds := range tc.offsets {
				got := links.uniqueCandidate(start.Add(time.Duration(seconds)*time.Second), tc.hashes[i])
				if (got != 0) != tc.want[i] {
					t.Fatalf("file%d identity=%d, want assigned=%t", i, got, tc.want[i])
				}
			}
		})
	}
}

func TestGarminArchiveIdentityIsIndependentOfEntryOrder(t *testing.T) {
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		first, second int
		filtered      bool
		wantLinked    int
	}{
		{"exact and five seconds", 0, 5, false, 1},
		{"exact and thirty seconds", 0, 30, false, 1},
		{"different exact recordings", 0, 0, false, 0},
		{"two approximate recordings", 5, 30, false, 0},
		{"excluded exact still proves identity", 0, 5, true, 0},
	} {
		for _, reverse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reverse_%t", tc.name, reverse), func(t *testing.T) {
				db, user := garminGearTestDB(t)
				a := encodeSyntheticSingleActivityFIT(t, start.Add(time.Duration(tc.first)*time.Second), typedef.SportCycling, typedef.SubSportGeneric)
				bSub := typedef.SubSportGeneric
				if tc.first == tc.second {
					bSub = typedef.SubSportMountain
				}
				b := encodeSyntheticSingleActivityFIT(t, start.Add(time.Duration(tc.second)*time.Second), typedef.SportCycling, bSub)
				entries := []identityArchiveEntry{{"first.fit", a}, {"second.fit", b}}
				if reverse {
					entries[0], entries[1] = entries[1], entries[0]
				}
				src := identityArchive(t, entries)
				writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_summarizedActivities.json"), fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":980001,"startTimeGmt":%d,"activityType":"road_biking"}]}]`, start.UnixMilli()))
				svc := importer.NewService(db, nil, nil)
				svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
				t.Cleanup(svc.Close)
				params := ImportParams{Source: src, DB: db, UserID: user, ImportService: svc}
				if tc.filtered {
					from := start.Add(time.Second)
					params.Options.DateFrom = &from
				}
				result, err := (&ActivitiesImporter{}).Import(t.Context(), params)
				if err != nil || len(result.Errors) != 0 {
					t.Fatalf("import=%+v err=%v", result, err)
				}
				var count, linked, refined int
				if err := db.Pool.QueryRow(t.Context(), `SELECT count(*),count(garmin_activity_id),count(*) FILTER(WHERE sub_type='road') FROM activities WHERE user_id=$1`, user).Scan(&count, &linked, &refined); err != nil {
					t.Fatal(err)
				}
				wantCount := 2
				if tc.filtered {
					wantCount = 1
				}
				if count != wantCount || linked != tc.wantLinked || refined != tc.wantLinked {
					t.Fatalf("rows/linked/refined=%d/%d/%d, want %d/%d/%d", count, linked, refined, wantCount, tc.wantLinked, tc.wantLinked)
				}
				if linked == 1 {
					var at time.Time
					if err := db.Pool.QueryRow(t.Context(), `SELECT started_at FROM activities WHERE user_id=$1 AND garmin_activity_id=980001`, user).Scan(&at); err != nil || !at.Equal(start) {
						t.Fatalf("linked start=%v err=%v", at, err)
					}
				}
			})
		}
	}
}

func TestGarminHeldIdentityRequiresRecordingProof(t *testing.T) {
	db, user := garminGearTestDB(t)
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	raw := encodeSyntheticSingleActivityFIT(t, start, typedef.SportCycling, typedef.SubSportGeneric)
	const id = int64(980001)
	var holder string
	if err := db.Pool.QueryRow(t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,garmin_activity_id,file_hash) VALUES($1,'cycling',$2,$3,$4) RETURNING id`, user, start.Add(5*time.Second), id, recordingHash(raw)).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	links := newIdentityLinks(start, id)
	params := ImportParams{DB: db, UserID: user}
	sessions, _, err := parseGarminActivityFile(raw, "same.fit", nil)
	if err != nil {
		t.Fatal(err)
	}
	links.observe(start, recordingHash(raw))
	got, err := links.resolve(t.Context(), params, raw, sessions)
	if err != nil || got != id {
		t.Fatalf("byte-identical original with stored start discrepancy: id=%d err=%v", got, err)
	}
	for _, seconds := range []int{0, 5, 30} {
		other := encodeSyntheticSingleActivityFIT(t, start.Add(time.Duration(seconds)*time.Second), typedef.SportCycling, typedef.SubSportMountain)
		data, _, err := parseGarminActivityFile(other, "other.fit", nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := links.resolve(t.Context(), params, other, data)
		if err != nil || got != 0 {
			t.Fatalf("different recorder at+%ds borrowed ID: id=%d err=%v", seconds, got, err)
		}
	}
}

func TestGarminHeldMultisportIdentityUsesWholeOriginal(t *testing.T) {
	db, user := garminGearTestDB(t)
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	raw := encodeSyntheticMultisportFIT(t, start)
	var parent string
	if err := db.Pool.QueryRow(t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,file_hash) VALUES($1,'multisport',$2,$3) RETURNING id`, user, start, recordingHash(raw)).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,parent_id,garmin_activity_id) VALUES($1,'cycling',$2,$3,980001)`, user, start, parent); err != nil {
		t.Fatal(err)
	}
	links := newIdentityLinks(start, 980001)
	params := ImportParams{DB: db, UserID: user}
	sessions, _, err := parseGarminActivityFile(raw, "multi.fit", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := links.resolve(t.Context(), params, raw, sessions)
	if err != nil || got != 980001 {
		t.Fatalf("legacy leg ID did not resolve whole original: id=%d err=%v", got, err)
	}
	file, err := decoder.New(bytes.NewReader(raw)).Decode()
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for i, msg := range file.Messages {
		if msg.Num == typedef.MesgNumSession {
			seen++
			if seen == 2 {
				s := mesgdef.NewSession(&msg)
				s.Sport = typedef.SportWalking
				file.Messages[i] = s.ToMesg(nil)
			}
		}
	}
	var changed bytes.Buffer
	if err := encoder.New(&changed).Encode(file); err != nil {
		t.Fatal(err)
	}
	other, _, err := parseGarminActivityFile(changed.Bytes(), "other-multi.fit", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err = links.resolve(t.Context(), params, changed.Bytes(), other)
	if err != nil || got != 0 {
		t.Fatalf("same first leg proved a different whole recording: id=%d err=%v", got, err)
	}
}

func TestGarminActivityPreviewCountsFilesAndKeepsProvenMatches(t *testing.T) {
	db, user := garminGearTestDB(t)
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	raw := encodeSyntheticSingleActivityFIT(t, start, typedef.SportCycling, typedef.SubSportGeneric)
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,file_hash) VALUES($1,'cycling',$2,$3)`, user, start, recordingHash(raw)); err != nil {
		t.Fatal(err)
	}
	src := identityArchive(t, []identityArchiveEntry{{"first.fit", raw}, {"bad.gpx", []byte("not a GPX file")}, {"repeat.fit", raw}})
	got, err := CountExistingActivityFiles(t.Context(), db, user, src)
	if err != nil || got != 2 {
		t.Fatalf("file-based preview=%d err=%v, want2", got, err)
	}
	var rows int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activities WHERE user_id=$1`, user).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("preview changed rows=%d err=%v", rows, err)
	}
	_, other := garminGearTestDB(t)
	got, err = CountExistingActivityFiles(t.Context(), db, other, src)
	if err != nil || got != 0 {
		t.Fatalf("other account preview=%d err=%v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := CountExistingActivityFiles(ctx, db, user, src); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation=%v", err)
	}
}

func identityGPSRecording(start time.Time, latitudeOffset float64) ([]byte, []model.StreamPoint) {
	var streams []model.StreamPoint
	var points string
	for i := range 12 {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		lat, lon := 47+latitudeOffset+float64(i)*.001, 11+float64(i)*.001
		streams = append(streams, model.StreamPoint{Time: at, Lat: &lat, Lng: &lon})
		points += fmt.Sprintf(`<trkpt lat="%.6f" lon="%.6f"><time>%s</time></trkpt>`, lat, lon, at.Format(time.RFC3339))
	}
	return []byte(`<?xml version="1.0"?><gpx version="1.1"><trk><type>cycling</type><trkseg>` + points + `</trkseg></trk></gpx>`), streams
}

func TestGarminHeldIdentityAcceptsIndependentSingleTrackProof(t *testing.T) {
	for _, displayOffset := range []time.Duration{0, 90 * time.Second} {
		t.Run(displayOffset.String(), func(t *testing.T) {
			db, user := garminGearTestDB(t)
			ctx := t.Context()
			start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
			oldHash := recordingHash([]byte("older FIT representation"))
			var holder string
			if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,parsed_sport_type,started_at,ended_at,garmin_activity_id,file_hash) VALUES($1,'cycling','cycling',$2,$3,980001,$4) RETURNING id`, user, start.Add(displayOffset), start.Add(110*time.Second), oldHash).Scan(&holder); err != nil {
				t.Fatal(err)
			}
			_, streams := identityGPSRecording(start, 0)
			if err := db.InsertStreams(ctx, holder, streams); err != nil {
				t.Fatal(err)
			}
			raw, _ := identityGPSRecording(start.Add(5*time.Second), 0)
			sessions, _, err := parseGarminActivityFile(raw, "same.gpx", nil)
			if err != nil {
				t.Fatal(err)
			}
			links := newIdentityLinks(start, 980001)
			params := ImportParams{DB: db, UserID: user}
			if got, err := links.resolve(ctx, params, raw, sessions); err != nil || got != 980001 {
				t.Fatalf("independent raw GPS proof: id=%d err=%v", got, err)
			}
			src := identityArchive(t, []identityArchiveEntry{{"same.gpx", raw}})
			writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_summarizedActivities.json"), fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":980001,"startTimeGmt":%d}]}]`, start.UnixMilli()))
			if got, err := CountExistingActivityFiles(ctx, db, user, src); err != nil || got != 1 {
				t.Fatalf("trimmed preview=%d err=%v, want1", got, err)
			}
			svc := importer.NewService(db, nil, nil)
			t.Cleanup(svc.Close)
			params.Source, params.ImportService = src, svc
			params.Options.ConflictStrategy = importer.StrategySkip
			result, err := (&ActivitiesImporter{}).Import(ctx, params)
			if err != nil || len(result.Errors) != 0 || result.Imported != 0 || result.Skipped != 1 {
				t.Fatalf("trimmed import=%+v err=%v", result, err)
			}
			var count int
			if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE user_id=$1`, user).Scan(&count); err != nil || count != 1 {
				t.Fatalf("trimmed row count=%d err=%v", count, err)
			}
			stored, err := db.GetActivity(ctx, holder)
			if err != nil || stored == nil || !stored.StartedAt.Equal(start.Add(displayOffset)) || stored.FileHash == nil || *stored.FileHash != oldHash || stored.GarminActivityID == nil || *stored.GarminActivityID != 980001 {
				t.Fatalf("trim or original identity changed: %+v err=%v", stored, err)
			}
			for _, other := range []struct {
				name           string
				delay          time.Duration
				latitudeOffset float64
			}{{"other day", 24 * time.Hour, 0}, {"other track", 0, .25}} {
				otherStart := start.Add(other.delay)
				otherRaw, _ := identityGPSRecording(otherStart, other.latitudeOffset)
				otherSessions, _, err := parseGarminActivityFile(otherRaw, "other.gpx", nil)
				if err != nil {
					t.Fatal(err)
				}
				otherLinks := newIdentityLinks(otherStart, 980001)
				if got, err := otherLinks.resolve(ctx, params, otherRaw, otherSessions); err != nil || got != 0 {
					t.Fatalf("%s borrowed identity: id=%d err=%v", other.name, got, err)
				}
			}
			// An actual original-file owner wins even when both routes coincide.
			if _, err := db.Pool.Exec(ctx, `INSERT INTO activities(user_id,sport_type,started_at,file_hash) VALUES($1,'cycling',$2,$3)`, user, start, recordingHash(raw)); err != nil {
				t.Fatal(err)
			}
			if got, err := links.resolve(ctx, params, raw, sessions); err != nil || got != 0 {
				t.Fatalf("another original's hash lost priority: id=%d err=%v", got, err)
			}
		})
	}
}

func TestGarminImportKeepsDistinctRideAtTrimmedDisplayStart(t *testing.T) {
	db, user := garminGearTestDB(t)
	ctx := t.Context()
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	displayStart := start.Add(90 * time.Second)
	oldHash := recordingHash([]byte("older FIT representation"))
	var holder string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,parsed_sport_type,started_at,ended_at,garmin_activity_id,file_hash) VALUES($1,'cycling','cycling',$2,$3,980001,$4) RETURNING id`, user, displayStart, start.Add(110*time.Second), oldHash).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	_, streams := identityGPSRecording(start, 0)
	if err := db.InsertStreams(ctx, holder, streams); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		var value string
		if err := db.Pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'activity',to_jsonb(a),
			'streams',(SELECT jsonb_agg(to_jsonb(s) ORDER BY time) FROM activity_streams s WHERE activity_id=a.id))::text
			FROM activities a WHERE a.id=$1 AND a.user_id=$2`, holder, user).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := snapshot()
	// The later recording starts exactly at the old one's edited display
	// start and follows the same route, but its physical start is different.
	raw, _ := identityGPSRecording(displayStart, 0)
	sessions, _, err := parseGarminActivityFile(raw, "later.gpx", nil)
	if err != nil {
		t.Fatal(err)
	}
	links := newIdentityLinks(displayStart, 980001)
	if got, err := links.resolve(ctx, ImportParams{DB: db, UserID: user}, raw, sessions); err != nil || got != 0 {
		t.Fatalf("later recording borrowed the held identity: id=%d err=%v", got, err)
	}
	if match, err := importer.CheckTier1(ctx, db, user, raw, sessions[0], 0, 0, 0); err != nil || match != nil {
		t.Fatalf("later recording matched trimmed original: match=%+v err=%v", match, err)
	}
	src := identityArchive(t, []identityArchiveEntry{{"later.gpx", raw}})
	writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_summarizedActivities.json"), fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":980001,"startTimeGmt":%d,"activityType":"road_biking"}]}]`, displayStart.UnixMilli()))
	if got, err := CountExistingActivityFiles(ctx, db, user, src); err != nil || got != 0 {
		t.Fatalf("later recording preview=%d err=%v, want0", got, err)
	}
	svc := importer.NewService(db, nil, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
	t.Cleanup(svc.Close)
	result, err := (&ActivitiesImporter{}).Import(ctx, ImportParams{Source: src, DB: db, UserID: user, ImportService: svc, Options: importer.ImportOptions{ConflictStrategy: importer.StrategyReplaceAll}})
	if err != nil || len(result.Errors) != 0 || result.Imported != 1 || result.Skipped != 0 {
		t.Fatalf("later recording import=%+v err=%v", result, err)
	}
	if snapshot() != before {
		t.Fatal("import changed the trimmed original, its identity or raw streams")
	}
	var count, claims, newOriginals int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE garmin_activity_id=980001),count(*) FILTER(WHERE id<>$2 AND file_hash=$3 AND garmin_activity_id IS NULL) FROM activities WHERE user_id=$1`, user, holder, recordingHash(raw)).Scan(&count, &claims, &newOriginals); err != nil {
		t.Fatal(err)
	}
	if count != 2 || claims != 1 || newOriginals != 1 {
		t.Fatalf("rows/old ID/new original=%d/%d/%d, want2/1/1", count, claims, newOriginals)
	}
}

func TestGarminUntrimmedGPSIdentityKeepsDelayedFixTolerance(t *testing.T) {
	db, user := garminGearTestDB(t)
	ctx := t.Context()
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	var holder string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at) VALUES($1,'cycling',$2) RETURNING id`, user, start).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	_, streams := identityGPSRecording(start.Add(90*time.Second), 0)
	if err := db.InsertStreams(ctx, holder, streams); err != nil {
		t.Fatal(err)
	}
	raw, _ := identityGPSRecording(start.Add(5*time.Second), 0)
	sessions, _, err := parseGarminActivityFile(raw, "same.gpx", nil)
	if err != nil {
		t.Fatal(err)
	}
	match, err := importer.CheckTier1(ctx, db, user, raw, sessions[0], 0, 0, 0)
	if err != nil || match == nil || match.ExistingActivityID != holder {
		t.Fatalf("untrimmed duplicate=%+v err=%v, want %s", match, err, holder)
	}
}

func TestGarminImportPreservesFusionResults(t *testing.T) {
	for _, exactResultFile := range []bool{false, true} {
		t.Run(fmt.Sprintf("result_hash_%t", exactResultFile), func(t *testing.T) {
			db, user := garminGearTestDB(t)
			ctx := t.Context()
			start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
			raw, streams := identityGPSRecording(start, 0)
			seed := func(at time.Time, hash, name string) string {
				var id string
				if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,parsed_sport_type,started_at,ended_at,elapsed_time_s,file_hash,title,original_file_format,original_filename) VALUES($1,'cycling','cycling',$2,$3,110,$4,$5,'fit','recording.fit') RETURNING id`, user, at, at.Add(110*time.Second), hash, name).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			source := seed(start.Add(5*time.Second), recordingHash([]byte("bicycle original")), "Bicycle original")
			second := seed(start.Add(6*time.Second), recordingHash([]byte("sensor original")), "Sensor original")
			resultHash := recordingHash([]byte("combined original"))
			if exactResultFile {
				resultHash = recordingHash(raw)
			}
			merged := seed(start, resultHash, "Combined recording")
			for _, id := range []string{source, merged} {
				if err := db.InsertStreams(ctx, id, streams); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.ReplaceRecordingRows(ctx, user, merged, &model.ActivityData{Sensors: []model.SensorRecord{{DeviceIndex: 1, SourceType: "antplus", ProductName: "Combined sensor"}}}, &model.ActivityData{}, database.RecordingRows{Sensors: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_fusion_memberships(merged_id,source_id,field_key,user_id) VALUES($1,$2,'_',$4),($1,$3,'_',$4)`, merged, source, second, user); err != nil {
				t.Fatal(err)
			}
			// The merged result is closer, but discovery must return its original.
			candidates, err := db.FindActivitiesByTimeRange(ctx, user, start.Add(-time.Minute), start.Add(time.Minute), start, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(candidates) != 2 || candidates[0].ID != source {
				t.Fatalf("original candidates=%+v", candidates)
			}
			sessions, _, err := parseGarminActivityFile(raw, "same.gpx", nil)
			if err != nil {
				t.Fatal(err)
			}
			match, err := importer.CheckTier1(ctx, db, user, raw, sessions[0], 0, 0, 0)
			wantID := source
			if exactResultFile {
				wantID = merged
			}
			if err != nil || match == nil || match.ExistingActivityID != wantID {
				t.Fatalf("duplicate=%+v err=%v want=%s", match, err, wantID)
			}
			snapshot := func() string {
				var value string
				if err := db.Pool.QueryRow(ctx, `SELECT jsonb_build_object(
					'activity',to_jsonb(a),
					'streams',(SELECT jsonb_agg(to_jsonb(s) ORDER BY time) FROM activity_streams s WHERE activity_id=a.id),
					'sensors',(SELECT jsonb_agg(to_jsonb(s) ORDER BY id) FROM activity_sensors s WHERE activity_id=a.id),
					'memberships',(SELECT jsonb_agg(to_jsonb(m) ORDER BY source_id,field_key) FROM activity_fusion_memberships m WHERE merged_id=a.id),
					'gear',(SELECT jsonb_agg(to_jsonb(g) ORDER BY id) FROM activity_gear_assignments g WHERE activity_id=a.id))::text
					FROM activities a WHERE a.id=$1 AND a.user_id=$2`, merged, user).Scan(&value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			before := snapshot()
			bike, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Summary bicycle", Type: "bike"})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SetGearGarminID(ctx, bike.ID, "1111aaaa-1111-1111-1111-111111111111"); err != nil {
				t.Fatal(err)
			}
			src := identityArchive(t, []identityArchiveEntry{{"same.gpx", raw}})
			writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_summarizedActivities.json"), fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":980001,"startTimeGmt":%d,"activityType":"road_biking"}]}]`, start.UnixMilli()))
			writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_gear.json"), `[{"gearDTOS":[{"gearPk":401,"uuid":"1111aaaa-1111-1111-1111-111111111111"}],"gearActivityDTOs":{"401":[{"activityId":980001,"gearPk":401}]}}]`)
			if got, err := CountExistingActivityFiles(ctx, db, user, src); err != nil || got != 1 {
				t.Fatalf("fusion preview=%d err=%v", got, err)
			}
			svc := importer.NewService(db, nil, nil)
			svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
			t.Cleanup(svc.Close)
			result, err := (&ActivitiesImporter{}).Import(ctx, ImportParams{Source: src, DB: db, UserID: user, ImportService: svc, Options: importer.ImportOptions{ConflictStrategy: importer.StrategyReplaceAll}})
			// Only the matching source can be replaced. The combined recording stays untouched.
			wantUpdates := 1
			if exactResultFile {
				wantUpdates = 0
			}
			if err != nil || len(result.Errors) != 0 || result.Imported != 0 || result.Updated != wantUpdates || result.Skipped != 1-wantUpdates {
				t.Fatalf("fusion import=%+v err=%v", result, err)
			}
			if after := snapshot(); after != before {
				t.Fatal("import changed the fusion result, its original, streams, sensors, memberships or gear")
			}
			var rows, claimed, queued int
			if err := db.Pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE garmin_activity_id=980001) FROM activities WHERE user_id=$1`, user).Scan(&rows, &claimed); err != nil {
				t.Fatal(err)
			}
			if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM import_queue WHERE user_id=$1 AND metadata->>'activity_id'=$2`, user, merged).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if rows != 3 || claimed != wantUpdates || queued != 0 {
				t.Fatalf("rows/claims/merged queue=%d/%d/%d", rows, claimed, queued)
			}
		})
	}
}

func TestGarminTCXOriginalProofIgnoresStoredStartRounding(t *testing.T) {
	db, user := garminGearTestDB(t)
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	raw := []byte(fmt.Sprintf(`<TrainingCenterDatabase><Activities><Activity Sport="Biking"><Id>%s</Id><Lap StartTime="%s"><TotalTimeSeconds>60</TotalTimeSeconds><DistanceMeters>100</DistanceMeters><Track><Trackpoint><Time>%s</Time></Trackpoint><Trackpoint><Time>%s</Time></Trackpoint></Track></Lap></Activity></Activities></TrainingCenterDatabase>`, start.Format(time.RFC3339), start.Format(time.RFC3339), start.Format(time.RFC3339), start.Add(time.Minute).Format(time.RFC3339)))
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,garmin_activity_id,file_hash) VALUES($1,'cycling',$2,980001,$3)`, user, start.Add(5*time.Second), recordingHash(raw)); err != nil {
		t.Fatal(err)
	}
	sessions, _, err := parseGarminActivityFile(raw, "recording.tcx", nil)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("parse TCX: %d sessions, %v", len(sessions), err)
	}
	links := newIdentityLinks(start, 980001)
	got, err := links.resolve(t.Context(), ImportParams{DB: db, UserID: user}, raw, sessions)
	if err != nil || got != 980001 {
		t.Fatalf("identical TCX proof: id=%d err=%v", got, err)
	}
}

func TestGarminMultisportUnresolvedLegGearDoesNotUseParentGear(t *testing.T) {
	db, user := garminGearTestDB(t)
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	bike, err := db.CreateGear(t.Context(), user, &model.GearCreate{Name: "Recording bicycle", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGearGarminID(t.Context(), bike.ID, "1111aaaa-1111-1111-1111-111111111111"); err != nil {
		t.Fatal(err)
	}
	src := identityArchive(t, []identityArchiveEntry{{"multi.fit", encodeSyntheticMultisportFIT(t, start)}})
	writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_summarizedActivities.json"), fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":980001,"startTimeGmt":%d},{"activityId":980002,"parentId":980001,"startTimeGmt":%d},{"activityId":980003,"parentId":980001,"startTimeGmt":%d}]}]`, start.UnixMilli(), start.UnixMilli(), start.Add(180*time.Second).UnixMilli()))
	writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_gear.json"), `[{"gearDTOS":[{"gearPk":401,"uuid":"1111aaaa-1111-1111-1111-111111111111"},{"gearPk":402,"uuid":"2222bbbb-2222-2222-2222-222222222222"}],"gearActivityDTOs":{"401":[{"activityId":980001,"gearPk":401}],"402":[{"activityId":980002,"gearPk":402}]}}]`)
	svc := importer.NewService(db, nil, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
	t.Cleanup(svc.Close)
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: src, DB: db, UserID: user, ImportService: svc})
	if err != nil || len(result.Errors) != 0 {
		t.Fatalf("import=%+v err=%v", result, err)
	}
	var count int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activity_gear_assignments WHERE activity_id IN (SELECT id FROM activities WHERE user_id=$1) AND gear_id=$2`, user, bike.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unresolved leg inherited parent bicycle: count=%d err=%v", count, err)
	}
}

// A separately exported discipline is not a new identity for its recording.
// Exercise the real service's protected skip, including its GPS-only match.
func TestGarminSingleExportDoesNotClaimProtectedMultisport(t *testing.T) {
	for _, wholeRecording := range []bool{false, true} {
		t.Run(fmt.Sprintf("whole_recording_%t", wholeRecording), func(t *testing.T) {
			db, user := garminGearTestDB(t)
			ctx := t.Context()
			start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
			end := start.Add(110 * time.Second)
			var points string
			var streams []model.StreamPoint
			for i := range 12 {
				at := start.Add(time.Duration(i) * 10 * time.Second)
				lat, lon := 47+float64(i)*.001, 11+float64(i)*.001
				streams = append(streams, model.StreamPoint{Time: at, Lat: &lat, Lng: &lon})
				points += fmt.Sprintf(`<trkpt lat="%.6f" lon="%.6f"><time>%s</time></trkpt>`, lat, lon, at.Format(time.RFC3339))
			}
			raw := []byte(`<?xml version="1.0"?><gpx version="1.1"><trk><type>cycling</type><trkseg>` + points + `</trkseg></trk></gpx>`)
			var parent, child string
			if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at,ended_at,elapsed_time_s) VALUES($1,'multisport',$2,$3,110) RETURNING id`, user, start, end).Scan(&parent); err != nil {
				t.Fatal(err)
			}
			if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at,ended_at,elapsed_time_s,parent_id) VALUES($1,'running',$2,$3,110,$4) RETURNING id`, user, start, end, parent).Scan(&child); err != nil {
				t.Fatal(err)
			}
			// The child case uses GPS, not the incoming original's hash. The
			// parent case exercises a protected original-file hash match.
			matchID, keptID := child, parent
			if wholeRecording {
				matchID, keptID = parent, child
				if _, err := db.Pool.Exec(ctx, `UPDATE activities SET file_hash=$2 WHERE id=$1`, parent, recordingHash(raw)); err != nil {
					t.Fatal(err)
				}
			} else if err := db.InsertStreams(ctx, child, streams); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET garmin_activity_id=980099 WHERE id=$1`, keptID); err != nil {
				t.Fatal(err)
			}
			sessions, _, err := parseGarminActivityFile(raw, "discipline.gpx", nil)
			if err != nil {
				t.Fatal(err)
			}
			match, err := importer.CheckTier1(ctx, db, user, raw, sessions[0], 0, 0, 0)
			if err != nil || match == nil || match.ExistingActivityID != matchID {
				t.Fatalf("fixture duplicate=%+v err=%v, want %s", match, err, matchID)
			}
			bike, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Summary bicycle", Type: "bike"})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SetGearGarminID(ctx, bike.ID, "1111aaaa-1111-1111-1111-111111111111"); err != nil {
				t.Fatal(err)
			}
			src := identityArchive(t, []identityArchiveEntry{{"discipline.gpx", raw}})
			writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_summarizedActivities.json"), fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":980001,"startTimeGmt":%d,"activityType":"road_biking"}]}]`, start.UnixMilli()))
			writeGarminCourseFixture(t, src.Dir, filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_gear.json"), `[{"gearDTOS":[{"gearPk":401,"uuid":"1111aaaa-1111-1111-1111-111111111111"}],"gearActivityDTOs":{"401":[{"activityId":980001,"gearPk":401}]}}]`)
			svc := importer.NewService(db, nil, nil)
			svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
			t.Cleanup(svc.Close)
			result, err := (&ActivitiesImporter{}).Import(ctx, ImportParams{Source: src, DB: db, UserID: user, ImportService: svc})
			if err != nil || len(result.Errors) != 0 || result.Imported != 0 || result.Skipped != 1 {
				t.Fatalf("protected import=%+v err=%v", result, err)
			}
			var activityCount, linkedCount, newClaims, assignments, queued int
			if err := db.Pool.QueryRow(ctx, `SELECT count(*),count(garmin_activity_id),count(*) FILTER(WHERE garmin_activity_id=980001) FROM activities WHERE user_id=$1`, user).Scan(&activityCount, &linkedCount, &newClaims); err != nil {
				t.Fatal(err)
			}
			if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_assignments WHERE activity_id IN (SELECT id FROM activities WHERE user_id=$1)`, user).Scan(&assignments); err != nil {
				t.Fatal(err)
			}
			if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM import_queue WHERE user_id=$1`, user).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if activityCount != 2 || linkedCount != 1 || newClaims != 0 || assignments != 0 || queued != 0 {
				t.Fatalf("protected rows/IDs/new claims/gear/queue=%d/%d/%d/%d/%d", activityCount, linkedCount, newClaims, assignments, queued)
			}
			storedChild, err := db.GetActivity(ctx, child)
			if err != nil || storedChild == nil || storedChild.ParentID == nil || *storedChild.ParentID != parent || storedChild.SportType != "running" {
				t.Fatalf("discipline changed: %+v err=%v", storedChild, err)
			}
			storedParent, err := db.GetActivity(ctx, parent)
			if err != nil || storedParent == nil || storedParent.ParentID != nil || storedParent.SportType != "multisport" {
				t.Fatalf("recording changed: %+v err=%v", storedParent, err)
			}
			unchanged, err := db.GetActivity(ctx, keptID)
			if err != nil || unchanged == nil || unchanged.GarminActivityID == nil || *unchanged.GarminActivityID != 980099 {
				t.Fatalf("existing identifier changed: %+v err=%v", unchanged, err)
			}
		})
	}
}

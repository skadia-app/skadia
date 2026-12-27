package importer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func insertImporterTestUserAndActivity(t *testing.T, ctx context.Context, db *database.DB, startedAt time.Time, title, fileHash string) (userID, activityID string) {
	t.Helper()
	username := "importer-lock-" + uuid.NewString()
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, title, file_hash, distance_m, elapsed_time_s)
		VALUES ($1, 'cycling', $2, $3, $4, $5, 1000, 60)
		RETURNING id`, userID, startedAt, startedAt.Add(time.Minute), title, fileHash).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return userID, activityID
}

// TestPostProcess_ConcurrentRunsDoNotDuplicate launches two concurrent
// PostProcess calls on the same activity and asserts that streams, laps,
// sensors, and events are never duplicated.
func TestPostProcess_ConcurrentRunsDoNotDuplicate(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	svc := &Service{DB: db}

	start := time.Date(2026, 4, 10, 9, 0, 0, 0, time.UTC)
	userID, activityID := insertImporterTestUserAndActivity(t, ctx, db, start, "Concurrent Test Ride", "hash-"+uuid.NewString())

	buildData := func() *model.ActivityData {
		streams := make([]model.StreamPoint, 60)
		for i := range streams {
			hr := int16(140 + i%10)
			dist := float64(i * 10)
			streams[i] = model.StreamPoint{
				Time:      start.Add(time.Duration(i) * time.Second),
				HeartRate: &hr,
				DistanceM: &dist,
			}
		}
		return &model.ActivityData{
			SportType:    "cycling",
			StartedAt:    start,
			EndedAt:      start.Add(60 * time.Second),
			ElapsedTimeS: 60,
			DistanceM:    600,
			Streams:      streams,
			Laps: []model.LapRecord{
				{
					ID:                uuid.NewString(),
					MessageIndex:      0,
					StartTime:         start,
					EndTime:           start.Add(30 * time.Second),
					Sport:             "cycling",
					TotalElapsedTimeS: 30,
					TotalDistanceM:    300,
				},
				{
					ID:                uuid.NewString(),
					MessageIndex:      1,
					StartTime:         start.Add(30 * time.Second),
					EndTime:           start.Add(60 * time.Second),
					Sport:             "cycling",
					TotalElapsedTimeS: 30,
					TotalDistanceM:    300,
				},
			},
			Sensors: []model.SensorRecord{
				{
					DeviceIndex:       1,
					SourceType:        "antplus",
					AntplusDeviceType: "heart_rate",
					Manufacturer:      "synthetic",
				},
			},
			Events: []model.EventRecord{
				{
					Timestamp: start,
					Event:     0,
					EventType: 0,
				},
			},
		}
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			errs[i] = svc.PostProcess(ctx, userID, activityID, buildData(), "", "fit", "ride.fit")
		})
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("PostProcess goroutine %d failed: %v", i, err)
		}
	}

	assertCount := func(table string, want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE activity_id = $1`, activityID).Scan(&got); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if got != want {
			t.Fatalf("%s row count = %d, want %d (concurrent PostProcess duplicated rows)", table, got, want)
		}
	}

	assertCount("activity_streams", 60)
	assertCount("activity_laps", 2)
	assertCount("activity_sensors", 1)
	assertCount("activity_events", 1)
}

// TestProcessActivity_StrategyReplaceAll_RefusesEmptyStreamsBeforeMutation
// verifies that StrategyReplaceAll with an empty stream slice fails with
// ErrEmptyStreamReplacement BEFORE modifying activity metadata or child tables.
func TestProcessActivity_StrategyReplaceAll_RefusesEmptyStreamsBeforeMutation(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	svc := &Service{DB: db}

	start := time.Date(2026, 4, 10, 11, 0, 0, 0, time.UTC)
	fileHash := "hash-replace-empty-" + uuid.NewString()
	userID, activityID := insertImporterTestUserAndActivity(t, ctx, db, start, "Original Title", fileHash)

	hr := int16(150)
	if err := db.InsertStreams(ctx, activityID, []model.StreamPoint{
		{Time: start, HeartRate: &hr},
		{Time: start.Add(time.Second), HeartRate: &hr},
	}); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}
	if _, err := db.ReplaceRecordingRows(ctx, userID, activityID, &model.ActivityData{Laps: []model.LapRecord{
		{
			ID:                uuid.NewString(),
			MessageIndex:      0,
			StartTime:         start,
			EndTime:           start.Add(60 * time.Second),
			Sport:             "cycling",
			TotalElapsedTimeS: 60,
			TotalDistanceM:    1000,
		},
	}}, &model.ActivityData{}, database.RecordingRows{Details: true}); err != nil {
		t.Fatalf("replace recording rows: %v", err)
	}

	incoming := &model.ActivityData{
		FileHash:     fileHash,
		SportType:    "running",
		StartedAt:    start,
		EndedAt:      start.Add(60 * time.Second),
		ElapsedTimeS: 60,
		DistanceM:    9999,
		Title:        "Should Not Overwrite",
		Streams:      nil, // empty!
	}

	_, err := svc.ProcessActivity(ctx, userID, incoming, []byte("synthetic"), ImportMetadata{
		ConflictStrategy: StrategyReplaceAll,
	})
	if !errors.Is(err, database.ErrEmptyStreamReplacement) {
		t.Fatalf("ProcessActivity error = %v, want ErrEmptyStreamReplacement", err)
	}

	// Verify metadata, streams, and laps were NOT mutated.
	act, err := db.GetActivity(ctx, activityID)
	if err != nil || act == nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if act.SportType != "cycling" {
		t.Fatalf("sport_type mutated to %q, want cycling", act.SportType)
	}
	if act.DistanceM == nil || *act.DistanceM != 1000 {
		t.Fatalf("distance_m mutated to %v, want 1000", act.DistanceM)
	}

	var streamCount, lapCount int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, activityID).Scan(&streamCount)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM activity_laps WHERE activity_id = $1`, activityID).Scan(&lapCount)
	if streamCount != 2 {
		t.Fatalf("stream count = %d, want 2", streamCount)
	}
	if lapCount != 1 {
		t.Fatalf("lap count = %d, want 1", lapCount)
	}

	// Direct PostProcess with empty streams must ALSO refuse before clearPostProcessData wipes laps.
	if err := svc.PostProcess(ctx, userID, activityID, incoming, "", "fit", "empty.fit"); !errors.Is(err, database.ErrEmptyStreamReplacement) {
		t.Fatalf("PostProcess with empty streams = %v, want ErrEmptyStreamReplacement", err)
	}
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, activityID).Scan(&streamCount)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM activity_laps WHERE activity_id = $1`, activityID).Scan(&lapCount)
	if streamCount != 2 || lapCount != 1 {
		t.Fatalf("after refused PostProcess: streams=%d laps=%d, want 2 and 1", streamCount, lapCount)
	}
}

func TestPostProcessConcurrentIndependentRulePhases(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	db, err := database.New(ctx, testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	pool := db.Pool
	svc := &Service{DB: db}
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	type target struct{ user, id string }
	var runs [8]target
	for i := range runs {
		user, id := insertImporterTestUserAndActivity(t, ctx, db, start, "Synthetic", "parallel-"+uuid.NewString())
		runs[i] = target{user, id}
		for _, phase := range []string{"on_import", "on_enrichment_complete"} {
			if _, err := pool.Exec(ctx, `INSERT INTO automation_rules(user_id,name,trigger_event,apply_retroactively,conditions,actions)
 VALUES ($1,$2,$2,true,'[{"field":"sport_type","op":"eq","value":"cycling"}]','[{"action":"notify","params":{"template":"Synthetic"}}]')`, user, phase); err != nil {
				t.Fatal(err)
			}
		}
	}
	var wg sync.WaitGroup
	began := time.Now()
	for _, r := range runs {
		wg.Go(func() {
			data := &model.ActivityData{SportType: "cycling", StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60, DistanceM: 600, Streams: []model.StreamPoint{{Time: start}, {Time: start.Add(time.Minute)}}}
			if err := svc.PostProcess(ctx, r.user, r.id, data, "", "fit", "parallel.fit", newImport); err != nil {
				t.Error(err)
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	var peak int32
	timer := time.NewTicker(5 * time.Millisecond)
	defer timer.Stop()
wait:
	for {
		select {
		case <-done:
			break wait
		case <-timer.C:
			peak = max(peak, pool.Stat().AcquiredConns())
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	t.Logf("8 synthetic imports: %s, peak observed connections=%d, pool limit=%d", time.Since(began), peak, pool.Stat().MaxConns())
	for _, r := range runs {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM notifications WHERE user_id=$1 AND category='rule'", r.user).Scan(&n); err != nil || n != 2 {
			t.Errorf("notifications %d, want two: %v", n, err)
		}
	}
}

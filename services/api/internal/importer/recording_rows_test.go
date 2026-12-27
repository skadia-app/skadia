package importer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func recordingWithZones(n int) *model.ActivityData {
	d := &model.ActivityData{
		FileHash: "zoned", FileFormat: "fit", SportType: "cycling",
		StartedAt: ivStart, EndedAt: ivStart.Add(time.Duration(n) * time.Minute), ElapsedTimeS: n * 60,
		LapTimeInZones:        map[string][]model.TimeInZoneData{},
		SegmentLapTimeInZones: map[string][]model.TimeInZoneData{},
		TimeInZoneData:        []model.TimeInZoneData{{ZoneType: "hr", ZoneIndex: 1, Seconds: 60 * n}}}
	for i := range n {
		start := ivStart.Add(time.Duration(i) * time.Minute)
		lap, segment := uuid.NewString(), uuid.NewString()
		d.Laps = append(d.Laps, model.LapRecord{ID: lap, MessageIndex: i, StartTime: start, EndTime: start.Add(time.Minute), TotalElapsedTimeS: 60})
		d.SegmentLaps = append(d.SegmentLaps, model.SegmentLapRecord{ID: segment, MessageIndex: int16(i), StartTime: &start})
		d.LapTimeInZones[lap] = []model.TimeInZoneData{{ZoneType: "hr", ZoneIndex: 1, Seconds: 60}}
		d.SegmentLapTimeInZones[segment] = []model.TimeInZoneData{{ZoneType: "power", ZoneIndex: 2, Seconds: 30}}
	}
	return d
}

// Hold independent parent batches until both dependent writes have run.
// A batch containing both parents and zones needs no scheduling intervention.
type zoneOrderTracer struct {
	attempts chan struct{}
	t        *testing.T
}

func (*zoneOrderTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (*zoneOrderTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (g *zoneOrderTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, b pgx.TraceBatchStartData) context.Context {
	parent := false
	for _, q := range b.Batch.QueuedQueries {
		if strings.Contains(q.SQL, "INSERT INTO activity_time_in_zone") {
			return ctx
		}
		parent = parent || strings.Contains(q.SQL, "INSERT INTO activity_laps") || strings.Contains(q.SQL, "INSERT INTO activity_segment_laps")
	}
	if parent {
		select {
		case <-g.attempts:
		case <-ctx.Done():
		}
	}
	return ctx
}
func (g *zoneOrderTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, q pgx.TraceBatchQueryData) {
	if strings.Contains(q.SQL, "INSERT INTO activity_time_in_zone") && q.Err != nil {
		g.t.Logf("zone rejected: %v", q.Err)
		if pe, ok := errors.AsType[*pgconn.PgError](q.Err); ok && pe.ConstraintName == "activity_time_in_zone_segment_lap_id_fkey" {
			close(g.attempts)
		}
	}
}
func (*zoneOrderTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestPostProcessParentBeforeZones(t *testing.T) {
	e := newIVEnv(t)
	cfg := e.db.Pool.Config()
	gate := &zoneOrderTracer{attempts: make(chan struct{}), t: t}
	cfg.ConnConfig.Tracer = gate
	pool, err := pgxpool.NewWithConfig(e.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	orig := e.db.Pool
	e.db.Pool = pool
	defer func() { e.db.Pool = orig }()
	ctx, cancel := context.WithTimeout(e.ctx, 15*time.Second)
	defer cancel()
	e.ctx = ctx
	d := recordingWithZones(1)
	id, _ := e.importNew(d, StrategySkip)
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_time_in_zone WHERE activity_id=$1 AND
 ((lap_id=$2 AND seconds=60) OR (segment_lap_id=$3 AND seconds=30))`, id, d.Laps[0].ID, d.SegmentLaps[0].ID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("imported %d of 2 lap zones: %v", n, err)
	}
}

func TestPostProcessRecordingRowsRollbackAndRetry(t *testing.T) {
	e := newIVEnv(t)
	d := recordingWithZones(1)
	meta := ImportMetadata{ConflictStrategy: StrategySkip}
	res, err := e.svc.ProcessActivity(e.ctx, e.user, d, nil, meta)
	if err != nil || !res.ShouldPostProcess() {
		t.Fatalf("create: %+v %v", res, err)
	}
	id := res.ActivityID
	e.exec(`INSERT INTO activity_splits(activity_id,message_index) VALUES ($1,7)`, id)
	e.exec(`INSERT INTO activity_time_in_zone(activity_id,zone_type,zone_index,seconds) VALUES ($1,'hr',1,12)`, id)
	// Fail a valid recording once. The retry parses exactly the same data.
	fn := "reject_zone_" + e.user[:8]
	e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  IF NEW.activity_id = '` + id + `'::uuid AND NEW.segment_lap_id IS NOT NULL THEN
   RAISE EXCEPTION 'injected zone failure' USING ERRCODE='55P03';
  END IF;
  RETURN NEW;
 END $$;
 CREATE TRIGGER ` + fn + ` BEFORE INSERT ON activity_time_in_zone FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
	remove := sync.OnceFunc(func() { e.exec(`DROP TRIGGER ` + fn + ` ON activity_time_in_zone; DROP FUNCTION ` + fn + `()`) })
	t.Cleanup(remove)
	err = e.svc.PostProcess(e.ctx, e.user, id, d, "", "fit", "zones.fit", res.Origin())
	if pe, ok := errors.AsType[*pgconn.PgError](err); !ok || pe.Message != "injected zone failure" {
		t.Fatalf("expected zone failure, got %v", err)
	}
	remove()
	var kept bool
	err = e.db.Pool.QueryRow(e.ctx, `SELECT import_pending_hash=$2 AND 'sensors'=ANY(rule_unavailable_sources)
 AND EXISTS(SELECT FROM activity_splits WHERE activity_id=$1 AND message_index=7)
 AND EXISTS(SELECT FROM activity_time_in_zone WHERE activity_id=$1 AND seconds=12)
 AND NOT EXISTS(SELECT FROM activity_laps WHERE activity_id=$1) FROM activities WHERE id=$1`, id, d.FileHash).Scan(&kept)
	if err != nil || !kept {
		t.Fatalf("lost old rows or retry state: %v", err)
	}
	retryID, _ := e.importNew(recordingWithZones(1), StrategySkip)
	var done bool
	err = e.db.Pool.QueryRow(e.ctx, `SELECT import_pending_hash IS NULL AND NOT ('sensors'=ANY(rule_unavailable_sources))
 AND NOT EXISTS(SELECT FROM activity_splits WHERE activity_id=$1)
 AND (SELECT count(*) FROM activity_time_in_zone WHERE activity_id=$1)=3 FROM activities WHERE id=$1`, id).Scan(&done)
	if err != nil || !done || retryID != id {
		t.Fatalf("retry failed: %v", err)
	}
}

func TestDividedImportKeepsOnlyFirstPartLapZones(t *testing.T) {
	e := newIVEnv(t)
	parts := e.dividedParts()
	for _, part := range parts {
		d := part.Recording
		d.LapTimeInZones = map[string][]model.TimeInZoneData{d.Laps[0].ID: d.TimeInZoneData}
	}
	for i, part := range e.divide(parts, stravaDivides).Parts {
		if part.Err != nil {
			t.Fatal(part.Err)
		}
		var session, laps int
		err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FILTER(WHERE lap_id IS NULL),count(lap_id)
 FROM activity_time_in_zone WHERE activity_id=$1`, part.ActivityID).Scan(&session, &laps)
		if err != nil || session != 0 || (i == 0 && laps != 1) || (i != 0 && laps != 0) {
			t.Fatalf("part %d: session=%d lap=%d err=%v", i, session, laps, err)
		}
	}
}

func TestPostProcessDuplicateIndexesAndRange(t *testing.T) {
	e := newIVEnv(t)
	d := recordingWithZones(2)
	d.Laps[1].MessageIndex = 0
	d.SegmentLaps[1].MessageIndex = 0
	d.LapTimeInZones[uuid.NewString()] = d.TimeInZoneData
	d.SegmentLapTimeInZones[uuid.NewString()] = d.TimeInZoneData
	d.Laps[0].TotalWorkJ = 1 << 31
	d.Splits = []model.SplitRecord{{TotalCalories: 1 << 31}, {}, {MessageIndex: 1}}
	d.SplitSummaries = []model.SplitSummaryRecord{{TotalCalories: 1 << 31}, {}}
	d.Lengths = []model.LengthRecord{{}, {}}
	d.Sets = []model.SetRecord{{}, {}}
	d.DiveSettings = &model.DiveSettings{SafetyStopTimeS: new(32767), RepeatDiveIntervalS: new(42000)}
	d.DiveGases = []model.DiveGas{{GasIndex: 65535}, {GasIndex: 65535}}
	id, _ := e.importNew(d, StrategySkip)
	var ok bool
	err := e.db.Pool.QueryRow(e.ctx, `SELECT
 (SELECT count(*)=2 AND bool_and(total_work_j IS NULL) FROM activity_laps WHERE activity_id=$1)
 AND (SELECT count(*)=2 FROM activity_segment_laps WHERE activity_id=$1)
 AND (SELECT count(*)=5 FROM activity_time_in_zone WHERE activity_id=$1)
 AND (SELECT count(*)=3 AND bool_and(total_calories IS NULL) FROM activity_splits WHERE activity_id=$1)
 AND (SELECT count(*)=2 AND bool_and(total_calories IS NULL) FROM activity_split_summaries WHERE activity_id=$1)
 AND (SELECT count(*)=2 FROM activity_lengths WHERE activity_id=$1)
 AND (SELECT count(*)=2 FROM activity_sets WHERE activity_id=$1)
 AND (SELECT count(*)=2 FROM activity_dive_gases WHERE activity_id=$1)
 AND EXISTS(SELECT FROM activity_dive_settings WHERE activity_id=$1 AND repeat_dive_interval_s IS NULL AND safety_stop_time_s=32767)
 AND NOT EXISTS(SELECT FROM activity_derived_recompute_queue WHERE activity_id=$1)
 AND NOT EXISTS(SELECT FROM background_jobs WHERE user_id=$2 AND job_type='stream_recompute')`, id, e.user).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("missing normalized rows or redundant job: %v", err)
	}
	dive, err := e.db.GetOwnedActivityDiveInfo(e.ctx, e.user, id)
	if err != nil || dive.Settings == nil || dive.Settings.RepeatDiveIntervalS != nil || dive.Settings.SafetyStopTimeS == nil || *dive.Settings.SafetyStopTimeS != 32767 {
		t.Fatalf("dive intervals: %+v, %v", dive.Settings, err)
	}
}

func TestPostProcessInvalidGroupDoesNotBlockReplacement(t *testing.T) {
	e := newIVEnv(t)
	store := func(d *model.ActivityData) string {
		t.Helper()
		res, err := e.svc.ProcessActivity(e.ctx, e.user, d, nil, ImportMetadata{ConflictStrategy: StrategyReplaceAll, GarminActivityID: 8123456})
		if err != nil || !res.ShouldPostProcess() {
			t.Fatalf("prepare replacement: %+v %v", res, err)
		}
		if err := e.svc.PostProcess(e.ctx, e.user, res.ActivityID, d, "", "fit", "zones.fit", res.Origin()); err != nil {
			t.Fatal(err)
		}
		return res.ActivityID
	}
	id := store(recordingWithZones(1))
	for _, hash := range []string{"bad", "zoned", "invalid-text", "zoned"} {
		d := recordingWithZones(1)
		d.FileHash = hash
		if hash != "zoned" {
			if hash == "bad" {
				d.LapTimeInZones[d.Laps[0].ID][0].Seconds = 1 << 31
			} else {
				d.LapTimeInZones[d.Laps[0].ID][0].ZoneType = "invalid\x00zone"
			}
			d.SegmentLaps = append(d.SegmentLaps, d.SegmentLaps[0])
		}
		if got := store(d); got != id || e.fileHash(id) != hash {
			t.Fatalf("file %s did not replace activity %s", hash, id)
		}
		var ok bool
		err := e.db.Pool.QueryRow(e.ctx, `SELECT import_pending_hash IS NULL
 AND EXISTS(SELECT FROM activity_time_in_zone WHERE activity_id=$1 AND lap_id IS NULL AND segment_lap_id IS NULL)
 AND EXISTS(SELECT FROM activity_laps WHERE activity_id=$1)=$2
 AND EXISTS(SELECT FROM activity_segment_laps WHERE activity_id=$1)=$2
 AND (SELECT count(*) FROM activity_time_in_zone WHERE activity_id=$1)=CASE WHEN $2 THEN 3 ELSE 1 END
 FROM activities WHERE id=$1`, id, hash == "zoned").Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("replacement %s: %v", hash, err)
		}
	}
}

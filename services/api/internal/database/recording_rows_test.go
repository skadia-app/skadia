package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The heartbeats of a recording can be stored with the rights of its account, which
// do not allow COPY, and not for an activity of another one.
func TestHeartbeatsWithTheRightsOfTheAccount(t *testing.T) {
	fixture, user := activitiesParentTestDB(t)
	_, other := activitiesParentTestDB(t)
	start := time.Date(2031, 3, 4, 8, 0, 0, 0, time.UTC)
	data := &model.ActivityData{SportType: "cycling", StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60, RRIntervals: []uint16{800, 900, 850}}
	activity, err := fixture.InsertActivity(t.Context(), user, &model.ActivityData{SportType: "cycling", StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60})
	if err != nil {
		t.Fatal(err)
	}
	pool, accounts := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"permission denied": 1})
	db := &DB{Pool: pool, Accounts: accounts}
	stored := func() (n int) {
		t.Helper()
		if err := fixture.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activity_rr_intervals WHERE activity_id = $1`, activity.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	err = pgx.BeginFunc(dbaccount.As(t.Context(), other), pool, func(tx pgx.Tx) error {
		return copyRRIntervalsTx(t.Context(), tx, activity.ID, data.RRIntervals)
	})
	if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "42501" || stored() != 0 {
		t.Errorf("activity of another account: %v, %d heartbeats", err, stored())
	}
	if _, err := db.ReplaceRecordingRows(dbaccount.As(t.Context(), user), user, activity.ID, data, data, AllRecordingRows()); err != nil || stored() != 3 {
		t.Errorf("own activity: %v, %d heartbeats", err, stored())
	}
}

func TestRecordingRowsSingleConnectionAndOwner(t *testing.T) {
	fixture, user := activitiesParentTestDB(t)
	cfg := fixture.Pool.Config()
	cfg.MaxConns = 1
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &DB{Pool: pool}
	start := time.Date(2031, 3, 4, 8, 0, 0, 0, time.UTC)
	data := &model.ActivityData{
		SportType: "cycling", StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60,
		Events:      []model.EventRecord{{Timestamp: start, Event: 0, EventType: 0}},
		Sensors:     []model.SensorRecord{{DeviceIndex: 1, SourceType: "antplus"}},
		RRIntervals: []uint16{800, 900},
	}
	activity, err := fixture.InsertActivity(ctx, user, data)
	if err != nil {
		t.Fatal(err)
	}
	id := activity.ID
	if _, err := db.ReplaceRecordingRows(ctx, user, id, data, data, AllRecordingRows()); err != nil {
		t.Fatal(err)
	}
	empty := &model.ActivityData{}
	if _, err := db.ReplaceRecordingRows(ctx, uuid.NewString(), id, empty, empty, AllRecordingRows()); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("foreign owner: %v", err)
	}
	var stored bool
	err = pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM activity_events WHERE activity_id=$1)
 AND EXISTS(SELECT FROM activity_sensors WHERE activity_id=$1)
 AND (SELECT count(*) FROM activity_rr_intervals WHERE activity_id=$1)=2
 AND EXISTS(SELECT FROM activity_derived_recompute_queue WHERE activity_id=$1 AND user_id=$2 AND recheck_totals)`, id, user).Scan(&stored)
	if err != nil || !stored {
		t.Fatalf("recording or queued recheck missing: %v", err)
	}
}

func TestRecordingRecheckHandoff(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	ctx := t.Context()
	data := &model.ActivityData{SportType: "cycling", StartedAt: time.Date(2031, 3, 4, 8, 0, 0, 0, time.UTC), ElapsedTimeS: 60}
	a, err := db.InsertActivity(ctx, user, data)
	if err != nil {
		t.Fatal(err)
	}
	write := func() RecordingWrite {
		t.Helper()
		token, err := db.ReplaceRecordingRows(ctx, user, a.ID, data, data, RecordingRows{Sensors: true, Bulk: true})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	token := write()
	if err := db.EndFusionDelay(ctx, user, a.ID); err != nil {
		t.Fatal(err)
	}
	if items, err := db.ClaimDerivedRecompute(ctx, user, 1, nil); err != nil || len(items) != 0 {
		t.Fatalf("sweep before totals: %+v %v", items, err)
	}
	newer := write()
	if _, err := db.ApplyActivityTotals(ctx, a.ID, TotalsOptions{Recording: token, DerivedFollows: true}); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := db.Pool.QueryRow(ctx, `SELECT bulk AND recheck_totals AND requested_at=$2 FROM activity_derived_recompute_queue WHERE activity_id=$1`, a.ID, newer.requestedAt).Scan(&kept); err != nil || !kept {
		t.Fatalf("newer bulk request lost: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.ApplyActivityTotals(canceled, a.ID, TotalsOptions{Recording: newer}); err == nil {
		t.Fatal("expected canceled totals")
	}
	items, err := db.ClaimDerivedRecompute(ctx, user, 1, nil)
	if err != nil || len(items) != 1 || !items[0].RecheckTotals || !items[0].Bulk {
		t.Fatalf("recheck after failure: %+v %v", items, err)
	}
}

func TestRecordingRecheckBeforeDerivedRequest(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	ctx := t.Context()
	data := &model.ActivityData{SportType: "cycling", StartedAt: time.Date(2031, 3, 4, 8, 0, 0, 0, time.UTC), ElapsedTimeS: 60, DistanceM: 100}
	a, err := db.InsertActivity(ctx, user, data)
	if err != nil {
		t.Fatal(err)
	}
	write, err := db.ReplaceRecordingRows(ctx, user, a.ID, data, data, RecordingRows{Sensors: true, Bulk: true})
	if err != nil {
		t.Fatal(err)
	}
	data.DistanceM = 220
	change, err := db.ApplyActivityTotals(ctx, a.ID, TotalsOptions{Recording: write, File: FileTotalsFromData(data), Bulk: true})
	if err != nil || !change.RecomputeQueued {
		t.Fatalf("no derived request: %+v %v", change, err)
	}
	var ok bool
	if err := db.Pool.QueryRow(ctx, `SELECT bulk AND recompute_derived AND NOT recheck_totals AND retry_at IS NULL FROM activity_derived_recompute_queue WHERE activity_id=$1`, a.ID).Scan(&ok); err != nil || !ok {
		t.Fatalf("redundant totals request: %v", err)
	}
}

func TestRecordingIndexOrder(t *testing.T) {
	for _, tc := range []struct{ indexes, want []int }{
		{[]int{4, 5, 7}, []int{4, 5, 7}},
		{[]int{4, 4, 5}, []int{0, 1, 2}},
		{[]int{7, 65535, 9}, []int{0, 1, 2}},
	} {
		d := &model.ActivityData{}
		for _, idx := range tc.indexes {
			d.Splits = append(d.Splits, model.SplitRecord{MessageIndex: idx})
		}
		got := normalizedRecording(d)
		for i, row := range got.Splits {
			if row.MessageIndex != tc.want[i] || d.Splits[i].MessageIndex != tc.indexes[i] {
				t.Fatalf("indexes %v at %d: stored %d, original %d", tc.indexes, i, row.MessageIndex, d.Splits[i].MessageIndex)
			}
		}
	}
}

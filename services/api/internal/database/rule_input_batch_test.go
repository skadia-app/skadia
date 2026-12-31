package database

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func insertRuleInputActivities(t testing.TB, q dbQueryer, userID string, count int) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		INSERT INTO activities (user_id, sport_type, started_at)
		SELECT $1, 'cycling', now() - i * interval '1 day' FROM generate_series(1, $2::int) i
		RETURNING id`, userID, count)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != count {
		t.Fatalf("seeded %d/%d activities: %v", len(ids), count, err)
	}
	return ids
}

func TestRuleInputBatch(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	_, other := activitiesParentTestDB(t)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ids := insertRuleInputActivities(t, tx, user, 3)
	id, empty, outside := ids[0], ids[1], ids[2]
	foreign := insertRuleInputActivities(t, tx, other, 1)[0]
	var device, segment, version string
	if err := tx.QueryRow(ctx, `INSERT INTO devices(user_id,type) VALUES($1,'recorder') RETURNING id`, user).Scan(&device); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_sensors(activity_id,device_index,source_type,all_device_types,device_id)
		VALUES ($1,1,'test','{bike_power,heart_rate}',NULL),
		       ($1,2,'test','{bike_power}',NULL), ($1,3,'test',NULL,$2)`, id, device); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO segments(created_by,name,sport_group) VALUES($1,'Sample','cycling') RETURNING id`, user).Scan(&segment); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO segment_versions(segment_id, version_number, track, valid_from, created_by)
		VALUES ($1,1,ST_GeomFromText('LINESTRING(1 1, 1.01 1.01)',4326),CURRENT_DATE,$2)
		RETURNING id`, segment, user).Scan(&version); err != nil {
		t.Fatal(err)
	}
	// Two tied efforts share rank 2 behind an effort outside this chunk.
	// The superseded effort and the other user's effort must not count.
	if _, err := tx.Exec(ctx, `
		INSERT INTO segment_efforts(segment_id, segment_version_id, activity_id, user_id, started_at,
		                            elapsed_time_s, sport_type, superseded_at)
		VALUES ($1,$2,$3,$4,now(),120,'cycling',NULL),
		       ($1,$2,$3,$4,now()+interval '1 hour',60,'cycling',NULL),
		       ($1,$2,$3,$4,now()+interval '2 hours',10,'cycling',now()),
		       ($1,$2,$5,$4,now()+interval '3 hours',60,'cycling',NULL),
		       ($1,$2,$5,$4,now()+interval '4 hours',30,'cycling',NULL),
		       ($1,$2,$6,$7,now()+interval '5 hours',5,'cycling',NULL)`,
		segment, version, id, user, outside, foreign, other); err != nil {
		t.Fatal(err)
	}

	got, err := PreviewRuleInputs(ctx, tx, user, []string{id, empty, id, foreign, uuid.NewString()}, true)
	if err != nil || len(got) != 2 {
		t.Fatalf("loaded %d inputs: %v", len(got), err)
	}
	assertRuleInputFields(t, got[id], map[string]any{
		"has_sensor_type":   []string{"bike_power", "heart_rate"},
		"sensor_types":      []string{"bike_power", "heart_rate"},
		"sensor_device_ids": []string{device},
		"segment_efforts": []map[string]any{
			{"segment_id": segment, "elapsed_time_s": 120, "rank": 4},
			{"segment_id": segment, "elapsed_time_s": 60, "rank": 2},
		},
	})
	assertRuleInputFields(t, got[empty], map[string]any{
		"has_sensor_type": []string{}, "sensor_types": []string{}, "sensor_device_ids": []string{},
		"segment_efforts": []map[string]any{}, "climb_count": 0, "has_hc_climb": false,
		"climb_category_max": nil, "weather_temp_c": nil, "surface_row_count": 0,
		"surface_paved_pct": nil, "surface_gravel_pct": nil, "surface_trail_pct": nil, "surface_unknown_pct": nil,
	})
	for _, key := range []string{id, empty} {
		single, err := db.GetActivityAsMapTx(ctx, tx, key, user)
		if err != nil || !reflect.DeepEqual(got[key], single) {
			t.Fatalf("single and batch maps differ for %s: %v", key, err)
		}
	}
}

// A rule can name an app that an activity used, like a sensor.
func TestRulesFindDevicesOfApps(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	ids := insertRuleInputActivities(t, db.Pool, user, 2)
	with, without := ids[0], ids[1]
	app := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: user, Type: "sensor", ProductName: "Synthetic app"})
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO activity_developer_apps (activity_id, application_id, device_id) VALUES ($1, '\x01', $2)`, with, app); err != nil {
		t.Fatal(err)
	}
	inputs, err := db.GetActivitiesAsMapBatch(t.Context(), user, ids)
	if err != nil {
		t.Fatal(err)
	}
	for op, want := range map[string]map[string]bool{
		"contains":     {with: true, without: false},
		"not_contains": {with: false, without: true},
	} {
		groups := []rules.ConditionGroup{{Logic: "and", Conditions: []rules.Condition{{Field: "sensor_device_ids", Op: op, Value: []any{app}}}}}
		for id, matches := range want {
			if got := rules.EvaluateGroups(groups, inputs[id]); got != matches {
				t.Errorf("%s the app: %v for the activity with %v, want %v", op, got, inputs[id]["sensor_device_ids"], matches)
			}
		}
	}
}

func TestRuleInputBatchOptionalSources(t *testing.T) {
	_, user := activitiesParentTestDB(t)
	ctx := t.Context()
	// A connection that has prepared the queries and used temporary tables
	// before would keep reading the real relations.
	db := &DB{Pool: testdb.OpenOwn(t)}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ids := insertRuleInputActivities(t, tx, user, 1)
	// Shadow both relations with incomplete schemas in this transaction only.
	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE activity_sensors(activity_id uuid);
		CREATE TEMP TABLE segment_efforts(activity_id uuid)`); err != nil {
		t.Fatal(err)
	}
	inputs, err := PreviewRuleInputs(ctx, tx, user, ids, true)
	if err != nil || len(inputs) != 1 {
		t.Fatalf("load inputs: %v", err)
	}
	for _, key := range []string{"has_sensor_type", "sensor_types", "sensor_device_ids", "segment_efforts"} {
		if _, ok := inputs[ids[0]][key]; ok {
			t.Errorf("unavailable source %q was treated as known", key)
		}
	}
	if _, err := tx.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("optional source aborted the transaction: %v", err)
	}
}

type ruleInputTrace struct {
	total, reads atomic.Int64
}

func (tr *ruleInputTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.total.Add(1)
	stmt := strings.ToUpper(strings.TrimSpace(data.SQL))
	if strings.HasPrefix(stmt, "SELECT") || strings.HasPrefix(stmt, "WITH") {
		tr.reads.Add(1)
	}
	return ctx
}

func (*ruleInputTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRuleInputBatchQueryBudget(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	_, other := activitiesParentTestDB(t)
	ids := insertRuleInputActivities(t, db.Pool, user, 200)
	foreign := insertRuleInputActivities(t, db.Pool, other, 1)[0]
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `
		WITH inserted AS (
			INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice)
			VALUES ($1, $2, 'user') RETURNING id
		)
		INSERT INTO recording_group_members (group_id, activity_id)
		SELECT id, unnest(ARRAY[$2::uuid, $3::uuid]) FROM inserted`, user, ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_fusion_memberships (user_id, merged_id, source_id, field_key)
		VALUES ($1, $2, $3, 'gps')`, user, ids[2], ids[3]); err != nil {
		t.Fatal(err)
	}
	app := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: user, Type: "sensor", ProductName: "Synthetic app"})
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_developer_apps (activity_id, application_id, device_id) VALUES ($1, '\x01', $2)`, ids[0], app); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetActivitiesAsMapBatch(ctx, "", ids); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty owner: %v", err)
	}
	// Lifts and climbs must not add a read per activity.
	if _, err := db.Pool.Exec(ctx, `WITH climbs AS (
			INSERT INTO activity_climbs (activity_id, climb_number, category) SELECT unnest($1::uuid[]), 1, '4')
		UPDATE activities SET lift_count = 1 WHERE id = ANY($1)`, ids); err != nil {
		t.Fatal(err)
	}
	maps, err := db.GetActivitiesAsMapBatch(ctx, user, append(slices.Clone(ids), foreign))
	if err != nil || len(maps) != 200 || maps[foreign] != nil {
		t.Fatalf("primary pool returned %d rows: %v", len(maps), err)
	}

	assertRuleInputFields(t, maps[ids[0]], map[string]any{"is_group_primary": true, "is_group_secondary": false, "sensor_device_ids": []string{app}})
	assertRuleInputFields(t, maps[ids[1]], map[string]any{"is_group_primary": false, "is_group_secondary": true})
	assertRuleInputFields(t, maps[ids[2]], map[string]any{"is_fused": true})
	assertRuleInputFields(t, maps[ids[3]], map[string]any{"is_fused": false})

	cfg, err := pgxpool.ParseConfig(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	trace := &ruleInputTrace{}
	cfg.ConnConfig.Tracer = trace
	db.ReadonlyPool, err = pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.ReadonlyPool.Close()
	if err := db.RulePreviewTx(ctx, user, func(tx pgx.Tx) error {
		trace.total.Store(0)
		trace.reads.Store(0)
		got, err := PreviewRuleInputs(ctx, tx, user, ids, true)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, maps) {
			t.Fatal("readonly batch differs from primary pool")
		}
		if reads, total := trace.reads.Load(), trace.total.Load(); reads != 3 || total != 7 {
			t.Fatalf("200 activities used %d reads and %d total statements, want 3 reads + 4 savepoint statements", reads, total)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkRuleInputBatch(b *testing.B) {
	db := &DB{Pool: testdb.Open(b)}
	ctx := b.Context()
	user := benchUser(b, ctx, db.Pool)
	ids := insertRuleInputActivities(b, db.Pool, user, 5000)
	for _, count := range []int{200, 500, 5000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				for chunk := range slices.Chunk(ids[:count], 200) {
					maps, err := db.GetActivitiesAsMapBatch(ctx, user, chunk)
					if err != nil || len(maps) != len(chunk) {
						b.Fatalf("loaded %d of %d inputs: %v", len(maps), len(chunk), err)
					}
				}
			}
		})
	}
}

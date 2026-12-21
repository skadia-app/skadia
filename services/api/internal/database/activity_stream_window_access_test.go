package database

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const detailStreamAccessSQL = `SELECT time, lat, lng, speed_ms, altitude_m, distance_m, gps_accuracy_m
 FROM public.skadia_activity_detail_stream
 WHERE time >= $1::timestamptz AND ($2::timestamptz IS NULL OR time <= $2)
 ORDER BY time ASC, distance_m ASC NULLS LAST`

type detailStreamAccessRow struct {
	Time                                time.Time
	Lat, Lng, Speed, Altitude, Distance *float64
	Accuracy                            *int16
}

func detailStreamAccessBind(t *testing.T, tx pgx.Tx, account string, activity *string) {
	t.Helper()
	ctx := t.Context()
	// The fixture reuses a snapshot across cases. Return to its login before
	// rebinding, then install the request role just as the real reader does.
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE NONE"); err != nil {
		t.Fatalf("restore fixture login: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_catalog.set_config('app.current_user_id',$1,true)`, account); err != nil {
		t.Fatalf("set test request account: %v", err)
	}
	if activity != nil {
		if _, err := tx.Exec(ctx, `SELECT pg_catalog.set_config('skadia.activity_detail_id',$1,true)`, *activity); err != nil {
			t.Fatalf("set test request activity: %v", err)
		}
	}
	role := dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatalf("set test request role: %v", err)
	}
}

func detailStreamAccessRows(t *testing.T, tx pgx.Tx, start time.Time, end *time.Time) []detailStreamAccessRow {
	t.Helper()
	return detailStreamReadRows(t, tx, detailStreamAccessSQL, start, end)
}

func detailStreamReadRows(t *testing.T, tx pgx.Tx, query string, args ...any) []detailStreamAccessRow {
	t.Helper()
	rows, err := tx.Query(t.Context(), query, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	names := []string{"time", "lat", "lng", "speed_ms", "altitude_m", "distance_m", "gps_accuracy_m"}
	types := []uint32{pgtype.TimestamptzOID, pgtype.Float8OID, pgtype.Float8OID, pgtype.Float8OID, pgtype.Float8OID, pgtype.Float8OID, pgtype.Int2OID}
	if len(fields) != len(names) {
		t.Fatalf("stream output has %d fields, want %d", len(fields), len(names))
	}
	for i, f := range fields {
		if f.Name != names[i] || f.DataTypeOID != types[i] {
			t.Errorf("field %d = %s/%d, want %s/%d", i, f.Name, f.DataTypeOID, names[i], types[i])
		}
	}
	result := []detailStreamAccessRow{}
	for rows.Next() {
		var row detailStreamAccessRow
		if err := rows.Scan(&row.Time, &row.Lat, &row.Lng, &row.Speed, &row.Altitude, &row.Distance, &row.Accuracy); err != nil {
			t.Fatal(err)
		}
		row.Time = row.Time.UTC()
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func detailStreamAccessExpected(start time.Time) []detailStreamAccessRow {
	number := func(v float64) *float64 { return &v }
	accuracy := int16(5)
	row := func(second int, distance float64) detailStreamAccessRow {
		return detailStreamAccessRow{start.Add(time.Duration(second) * time.Second), number(1), number(2), number(3), number(4), number(distance), &accuracy}
	}
	return []detailStreamAccessRow{row(0, 0), row(1, 10), row(1, 20), {Time: start.Add(time.Second)}, row(4, 40)}
}

func detailStreamAccessSeed(t *testing.T, f *testdb.CompressedFixture, user string, start time.Time) string {
	t.Helper()
	id := f.AddActivity(t, t.Context(), user, start, 5)
	// Duplicate times deliberately arrive out of distance order. The all-NULL
	// sample remains last within that timestamp, without inventing field values.
	_, err := f.Pool.Exec(t.Context(), `UPDATE public.activity_streams
 SET time = CASE WHEN time IN ($2::timestamptz + interval '2 seconds', $2::timestamptz + interval '3 seconds')
                 THEN $2::timestamptz + interval '1 second' ELSE time END,
     lat = CASE WHEN time = $2::timestamptz + interval '3 seconds' THEN NULL ELSE 1 END,
     lng = CASE WHEN time = $2::timestamptz + interval '3 seconds' THEN NULL ELSE 2 END,
     speed_ms = CASE WHEN time = $2::timestamptz + interval '3 seconds' THEN NULL ELSE 3 END,
     altitude_m = CASE WHEN time = $2::timestamptz + interval '3 seconds' THEN NULL ELSE 4 END,
     gps_accuracy_m = CASE WHEN time = $2::timestamptz + interval '3 seconds' THEN NULL ELSE 5 END,
     distance_m = CASE WHEN time = $2::timestamptz THEN 0
                       WHEN time = $2::timestamptz + interval '1 second' THEN 20
                       WHEN time = $2::timestamptz + interval '2 seconds' THEN 10
                       WHEN time = $2::timestamptz + interval '4 seconds' THEN 40 ELSE NULL END
 WHERE activity_id = $1`, id, start)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestActivityDetailStream_AccountWindowAndCompression(t *testing.T) {
	ctx := t.Context()
	f := testdb.NewCompressedFixture(t, ctx, testdb.CompressedWindowDatabase, testdb.CompressedFixtureOptions{})
	var pgVersion, extensionVersion string
	if err := f.Pool.QueryRow(ctx, `SELECT current_setting('server_version'), extversion FROM pg_extension WHERE extname='timescaledb'`).Scan(&pgVersion, &extensionVersion); err != nil {
		t.Fatal(err)
	}
	t.Logf("PostgreSQL=%s TimescaleDB=%s", pgVersion, extensionVersion)
	start := testdb.CompressedWindowDatabase.Start.Add(21 * 24 * time.Hour)
	otherStart := start.Add(14 * 24 * time.Hour)
	first := detailStreamAccessSeed(t, f, f.OwnerID, start)
	second := detailStreamAccessSeed(t, f, f.ForeignID, otherStart)
	// A separate activity contributes a second physical batch to the first
	// activity's chunk. The plan comparison can distinguish batch filtering
	// within a chunk from merely excluding the other time chunk.
	_ = f.AddActivity(t, ctx, f.ForeignID, start.Add(time.Hour), 5)
	freshTime := otherStart.Add(14 * 24 * time.Hour)
	for _, storage := range []string{"uncompressed", "compressed", "mixed"} {
		if storage == "compressed" {
			f.Compress(t, ctx)
		}
		if storage == "mixed" {
			if _, err := f.Pool.Exec(ctx, `INSERT INTO public.activity_streams (activity_id,time) VALUES ($1,$2)`, first, freshTime); err != nil {
				t.Fatal(err)
			}
			var compressed, fresh bool
			if err := f.Pool.QueryRow(ctx, `SELECT
    bool_or(is_compressed AND range_start <= $1 AND $1 < range_end),
    bool_or(NOT is_compressed AND range_start <= $2 AND $2 < range_end)
    FROM timescaledb_information.chunks WHERE hypertable_schema='public' AND hypertable_name='activity_streams'`, start, freshTime).Scan(&compressed, &fresh); err != nil || !compressed || !fresh {
				t.Fatalf("mixed fixture: compressed=%v fresh=%v err=%v", compressed, fresh, err)
			}
		}
		t.Run(storage, func(t *testing.T) {
			detailStreamAccessPrivileges(t, f.Pool)
			if storage != "uncompressed" {
				t.Run("window_plan", func(t *testing.T) { detailStreamComparePlan(t, f, first, start.Add(time.Second)) })
			}
			testdb.ForEachPlanCacheMode(t, func(t *testing.T, mode string) {
				for i, account := range []struct {
					user, own, other  string
					start, otherStart time.Time
				}{
					{f.OwnerID, first, second, start, otherStart}, {f.ForeignID, second, first, otherStart, start},
				} {
					t.Run(fmt.Sprintf("account_%d", i+1), func(t *testing.T) {
						tx, err := f.Pool.Begin(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						defer tx.Rollback(context.Background())
						if mode != "" {
							if _, err := tx.Exec(t.Context(), `SELECT set_config('plan_cache_mode',$1,true)`, mode); err != nil {
								t.Fatal(err)
							}
						}
						detailStreamAccessBind(t, tx, account.user, nil)
						if got := detailStreamAccessRows(t, tx, account.start, nil); len(got) != 0 {
							t.Errorf("missing activity scope returned %d rows", len(got))
						}
						detailStreamAccessBind(t, tx, account.user, &account.own)
						want := detailStreamAccessExpected(account.start)
						if storage == "mixed" && account.own == first {
							want = append(want, detailStreamAccessRow{Time: freshTime})
						}
						if got := detailStreamAccessRows(t, tx, account.start, nil); !reflect.DeepEqual(got, want) {
							t.Fatalf("own stream = %#v, want %#v", got, want)
						}
						bound := account.start.Add(time.Second)
						if got := detailStreamAccessRows(t, tx, bound, &bound); !reflect.DeepEqual(got, want[1:4]) {
							t.Fatalf("inclusive window = %#v, want %#v", got, want[1:4])
						}
						before := account.start.Add(-time.Second)
						for _, tc := range []struct {
							name, id string
							lower    time.Time
							upper    *time.Time
						}{
							{"before", account.own, before, &before}, {"inverted", account.own, bound, &before},
							{"other account", account.other, account.otherStart, nil}, {"unknown activity", uuid.NewString(), account.start, nil},
							{"unbound activity", "", account.start, nil},
						} {
							detailStreamAccessBind(t, tx, account.user, &tc.id)
							if got := detailStreamAccessRows(t, tx, tc.lower, tc.upper); len(got) != 0 {
								t.Errorf("%s returned %d rows", tc.name, len(got))
							}
						}
						detailStreamAccessBind(t, tx, "", &account.own)
						if got := detailStreamAccessRows(t, tx, account.start, nil); len(got) != 0 {
							t.Errorf("unbound account returned %d rows", len(got))
						}
					})
				}
			})
		})
	}
}

func TestActivityDetailStream_OperatorParentPolicy(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	uid, visible, hidden := uuid.NewString(), uuid.NewString(), uuid.NewString()
	start := time.Date(2046, 1, 1, 0, 0, 0, 0, time.UTC)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO public.users (id,username,email,registration_source) VALUES ($1,$2,$3,'test')`, uid, "detail-"+uid[:8], uid+"@example.test")
	exec(`INSERT INTO public.activities (id,user_id,sport_type,started_at,ended_at)
 VALUES ($1,$3,'running',$4,$4),($2,$3,'running',$4,$4)`, visible, hidden, uid, start)
	exec(`INSERT INTO public.activity_streams (activity_id,time)
 VALUES ($1,$3::timestamptz-interval '1 second'),($1,$3),($1,$3::timestamptz+interval '1 second'),($2,$3)`, visible, hidden, start)
	// The operator's restrictive rule is evaluated as the request principal;
	// the stream view owner must neither lose the visible row nor gain the hidden row.
	var request string
	if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&request); err != nil {
		t.Fatal(err)
	}
	exec(`CREATE POLICY detail_parent_probe ON public.activities AS RESTRICTIVE FOR SELECT TO ` +
		pgx.Identifier{request}.Sanitize() + ` USING (current_user = public.skadia_db_role('skadia_request') AND id <> '` + hidden + `'::uuid)`)
	for _, tc := range []struct {
		id   string
		want int
	}{{visible, 1}, {hidden, 0}} {
		detailStreamAccessBind(t, tx, uid, &tc.id)
		var parent int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.activities WHERE id=$1`, tc.id).Scan(&parent); err != nil || parent != tc.want {
			t.Fatalf("operator policy parent count=%d want=%d err=%v", parent, tc.want, err)
		}
		if got := detailStreamAccessRows(t, tx, start.Add(-time.Minute), nil); len(got) != tc.want {
			t.Errorf("view returned %d rows for parent visibility %d", len(got), tc.want)
		}
	}
}

func detailStreamAccessPrivileges(t *testing.T, pool testdb.Querier) {
	t.Helper()
	ctx := t.Context()
	var requestRole string
	if err := pool.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&requestRole); err != nil {
		t.Fatal(err)
	}

	// Inspect effective privileges, not merely explicit ACL entries: inherited
	// table or column rights would otherwise escape this contract assertion.
	rows, err := pool.Query(ctx, `WITH relations AS (
 SELECT 'public.activity_streams'::regclass AS oid
 UNION
 SELECT format('%I.%I',c.schema_name,c.table_name)::regclass
 FROM _timescaledb_catalog.chunk c
 JOIN _timescaledb_catalog.hypertable h ON h.id=c.hypertable_id
 WHERE h.schema_name='public' AND h.table_name='activity_streams'
 UNION
 SELECT format('%I.%I',compressed.schema_name,compressed.table_name)::regclass
 FROM _timescaledb_catalog.chunk c
 JOIN _timescaledb_catalog.hypertable h ON h.id=c.hypertable_id
 JOIN _timescaledb_catalog.chunk compressed ON compressed.id=c.compressed_chunk_id
 WHERE h.schema_name='public' AND h.table_name='activity_streams'
 ) SELECT oid::text FROM relations WHERE
 has_table_privilege($1,oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
 OR has_any_column_privilege($1,oid,'SELECT,INSERT,UPDATE,REFERENCES')`, requestRole)
	if err != nil {
		t.Fatal(err)
	}
	granted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(granted) > 0 {
		t.Errorf("request role unexpectedly has base/chunk privileges: %v", granted)
	}
}

// Use the original effective-details stream query as the control, not a
// simplified aggregate. Compare the compressed relation's rows before the
// expansion node; total returned value rows alone cannot show batch pruning.
func detailStreamComparePlan(t *testing.T, f *testdb.CompressedFixture, activity string, at time.Time) {
	t.Helper()
	ctx := t.Context()
	const legacy = `SELECT time, lat, lng, speed_ms, altitude_m, distance_m, gps_accuracy_m FROM activity_streams
  WHERE activity_id = $1 AND time >= $2 AND ($3::timestamptz IS NULL OR time <= $3)
  ORDER BY time ASC, distance_m ASC NULLS LAST`
	tx, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	rows, err := tx.Query(ctx, `SELECT c.table_name, COALESCE(cc.table_name, ''), i.range_start <= $1 AND $1 < i.range_end
 FROM _timescaledb_catalog.chunk c
 LEFT JOIN _timescaledb_catalog.chunk cc ON cc.id=c.compressed_chunk_id
 JOIN timescaledb_information.chunks i ON i.chunk_schema=c.schema_name AND i.chunk_name=c.table_name
 WHERE i.hypertable_schema='public' AND i.hypertable_name='activity_streams'`, at)
	if err != nil {
		t.Fatal(err)
	}
	type chunkRelations struct {
		Chunk, Batch string
		Target       bool
	}
	physical, err := pgx.CollectRows(rows, pgx.RowToStructByPos[chunkRelations])
	if err != nil {
		t.Fatal(err)
	}
	target, batchRelation := map[string]bool{}, map[string]bool{}
	for _, x := range physical {
		target[x.Chunk] = x.Target
		if x.Batch != "" {
			target[x.Batch] = x.Target
			batchRelation[x.Batch] = true
		}
	}
	if len(physical) < 2 {
		t.Fatalf("want target and disjoint compressed relations, got %d", len(physical))
	}

	type planNode struct {
		Relation string     `json:"Relation Name"`
		Loops    float64    `json:"Actual Loops"`
		Rows     float64    `json:"Actual Rows"`
		Filtered float64    `json:"Rows Removed by Filter"`
		Plans    []planNode `json:"Plans"`
	}
	type planEvidence struct {
		TargetBatches, FilteredBatches float64
		OtherChunks                    []string
	}
	measure := func(query string, args ...any) planEvidence {
		t.Helper()
		var raw []byte
		err := tx.QueryRow(ctx, `EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF, SUMMARY OFF) `+query,
			append([]any{pgx.QueryExecModeCacheDescribe}, args...)...).Scan(&raw)
		if err != nil {
			t.Fatal(err)
		}
		var plan []struct{ Plan planNode }
		if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
			t.Fatalf("parse one execution plan: %v", err)
		}
		var e planEvidence
		var visit func(planNode)
		visit = func(node planNode) {
			if wanted, known := target[node.Relation]; known && node.Loops > 0 {
				if !wanted {
					e.OtherChunks = append(e.OtherChunks, node.Relation)
				} else if batchRelation[node.Relation] {
					e.TargetBatches += node.Rows * node.Loops
					e.FilteredBatches += node.Filtered * node.Loops
				}
			}
			for _, child := range node.Plans {
				visit(child)
			}
		}
		visit(plan[0].Plan)
		slices.Sort(e.OtherChunks)
		return e
	}
	baselineRows := detailStreamReadRows(t, tx, legacy, activity, at, &at)
	before := measure(legacy, activity, at, &at)
	detailStreamAccessBind(t, tx, f.OwnerID, &activity)
	currentRows := detailStreamAccessRows(t, tx, at, &at)
	after := measure(detailStreamAccessSQL, at, &at)
	t.Logf("legacy: %+v; account-scoped window: %+v", before, after)
	if len(baselineRows) != 3 || !reflect.DeepEqual(currentRows, baselineRows) {
		t.Fatalf("window row parity: legacy=%#v scoped=%#v", baselineRows, currentRows)
	}
	if before.TargetBatches <= 0 || before.TargetBatches != after.TargetBatches || after.FilteredBatches > before.FilteredBatches || len(after.OtherChunks) > 0 {
		t.Fatal("scoped plan must use the same physical groups without a broader batch or chunk scan")
	}
}

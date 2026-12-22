package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A configured database must supply the compression fixture, not turn a
// required regression into a skip. The ordinary no-DSN skip happens first.
type measurementRequiredFixture struct{ testing.TB }

func (t measurementRequiredFixture) Skip(args ...any)                 { t.Fatal(args...) }
func (t measurementRequiredFixture) Skipf(format string, args ...any) { t.Fatalf(format, args...) }
func (t measurementRequiredFixture) SkipNow()                         { t.Fatal("configured measurement fixture cannot skip") }

func measurementTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type measurementConnectionState struct {
	role, account, activity, mode, isolation, readOnly string
	pid                                                int
}

func measurementState(t *testing.T, q testdb.Querier) measurementConnectionState {
	t.Helper()
	var s measurementConnectionState
	err := q.QueryRow(t.Context(), `SELECT current_user,
		COALESCE(current_setting('app.current_user_id',true),''),
		COALESCE(current_setting('skadia.activity_measurement_id',true),''),
		COALESCE(current_setting('skadia.activity_measurement_mode',true),''),
		current_setting('transaction_isolation'), current_setting('transaction_read_only'), pg_backend_pid()`).
		Scan(&s.role, &s.account, &s.activity, &s.mode, &s.isolation, &s.readOnly, &s.pid)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func measurementExec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

type measurementQuery struct {
	sql  string
	args []any
}
type measurementRecordedTx struct {
	pgx.Tx
	queries []measurementQuery
}

func (r *measurementRecordedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if len(sql) >= len(measurementStoredSQL) && sql[:len(measurementStoredSQL)] == measurementStoredSQL {
		r.queries = append(r.queries, measurementQuery{sql, slices.Clone(args)})
	}
	return r.Tx.Query(ctx, sql, args...)
}

func measurementAssertRows(t *testing.T, rows []model.StreamResponse, times []time.Time, marker float64) {
	t.Helper()
	if len(rows) != len(times) {
		t.Fatalf("got %d rows, want %d", len(rows), len(times))
	}
	for i, row := range rows {
		if !row.Time.Equal(times[i]) || row.SpeedMS == nil || *row.SpeedMS != marker ||
			row.GlucoseMgDl == nil || *row.GlucoseMgDl != 100+marker {
			t.Fatalf("sample %d: time=%v speed=%v glucose=%v; want %v/%v/%v", i, row.Time, row.SpeedMS, row.GlucoseMgDl, times[i], marker, 100+marker)
		}
	}
}

func measurementSetRange(t *testing.T, pool *pgxpool.Pool, id string, lo, hi any, valid bool) {
	t.Helper()
	measurementExec(t, pool, `UPDATE public.activities SET stream_time_min=$2, stream_time_max=$3,
		stream_time_rev=CASE WHEN $4 THEN streams_rev ELSE streams_rev-1 END WHERE id=$1`, id, lo, hi, valid)
}

func measurementAssertSharedChunk(t *testing.T, f *testdb.CompressedFixture, first, second string, start time.Time) {
	t.Helper()
	var compressedTable string
	var partial bool
	err := f.Pool.QueryRow(t.Context(), `SELECT format('%I.%I', cc.schema_name, cc.table_name), c.status & 8 = 8
		FROM _timescaledb_catalog.chunk c
		JOIN _timescaledb_catalog.chunk cc ON cc.id=c.compressed_chunk_id
		JOIN timescaledb_information.chunks i ON i.chunk_schema=c.schema_name AND i.chunk_name=c.table_name
		WHERE i.hypertable_schema='public' AND i.hypertable_name='activity_streams'
		AND i.range_start <= $1 AND $1 < i.range_end`, start).Scan(&compressedTable, &partial)
	if err != nil || partial {
		t.Fatalf("shared fully compressed chunk: partial=%v err=%v", partial, err)
	}
	// Count the physical compressed batches of each account in this one chunk,
	// not merely rows returned through transparent decompression.
	for _, id := range []string{first, second} {
		var n int64
		if err := f.Pool.QueryRow(t.Context(), `SELECT COALESCE(sum(_ts_meta_count),0) FROM `+compressedTable+` WHERE activity_id=$1`, id).Scan(&n); err != nil || n != 4 {
			t.Fatalf("shared chunk contains %d compressed samples for activity, want 4: %v", n, err)
		}
	}
}

func measurementAssertDerivedReads(t *testing.T, db *DB, account, id string, index int) {
	t.Helper()
	marker := float64(index + 1)
	dive, err := db.GetOwnedActivityDiveInfo(t.Context(), account, id)
	if err != nil || dive.Po2Error != nil {
		t.Fatalf("compressed dive read: err=%v optional=%v", err, dive.Po2Error)
	}
	if p := dive.Po2Stats; p == nil || p.MinPo2 != 0.5+marker || p.MaxPo2 != 1.5+marker ||
		p.MinPo2Depth == nil || *p.MinPo2Depth != 30+marker || p.MaxPo2Depth == nil || *p.MaxPo2Depth != 10+marker {
		t.Fatalf("compressed pO2 extrema must retain each sample's depth: %+v", p)
	}
	zones, err := db.GetOwnedActivityZoneDistributionInputs(t.Context(), account, id)
	if err != nil {
		t.Fatal(err)
	}
	// The reader deliberately leaves sample order unspecified and preserves
	// zero heart rates for the existing zone calculation to ignore.
	slices.Sort(zones.HeartRates)
	wantRates := []int16{0, 110 + 10*int16(index), 150 + 10*int16(index)}
	if len(zones.FITZones) != 0 || zones.MaxHR != 200-20*index || !slices.Equal(zones.HeartRates, wantRates) {
		t.Fatalf("compressed HR fallback=%+v, want no FIT zones, max HR %d and samples %v", zones, 200-20*index, wantRates)
	}
}

func TestActivityMeasurementReads_CompressedPoolAndBounds(t *testing.T) {
	testdb.RequireSafeDSN(t)
	ctx := t.Context()
	f := testdb.NewCompressedFixture(measurementRequiredFixture{t}, ctx, testdb.CompressedWindowDatabase, testdb.CompressedFixtureOptions{})
	start := testdb.CompressedWindowDatabase.Start.Add(21 * 24 * time.Hour)
	first := f.AddActivity(t, ctx, f.OwnerID, start, 4)
	second := f.AddActivity(t, ctx, f.ForeignID, start, 4)
	// A separate physical time chunk makes lossless time pruning observable.
	f.AddActivity(t, ctx, f.ForeignID, start.Add(14*24*time.Hour), 4)
	for i, id := range []string{first, second} {
		marker := float64(i + 1)
		// Both positive extrema and HR samples lie outside the display window.
		// Write the contrasting account values before compressing the chunk.
		measurementExec(t, f.Pool, `UPDATE public.activity_streams SET speed_ms=$2::double precision, glucose_mg_dl=100+$2::double precision,
			developer_fields=CASE WHEN time=$4::timestamptz THEN jsonb_build_object($3::text,$2::double precision) END,
			po2=CASE WHEN time=$4::timestamptz THEN 0.5+$2::double precision
				WHEN time=$4::timestamptz+interval '3 seconds' THEN 1.5+$2::double precision
				WHEN time=$4::timestamptz+interval '1 second' THEN 0 END,
			depth_m=CASE WHEN time=$4::timestamptz THEN 30+$2::double precision ELSE 10+$2::double precision END,
			heart_rate=CASE WHEN time=$4::timestamptz THEN (100+10*$2::double precision)::smallint
				WHEN time=$4::timestamptz+interval '3 seconds' THEN (140+10*$2::double precision)::smallint
				WHEN time=$4::timestamptz+interval '1 second' THEN 0 END
			WHERE activity_id=$1`, id, marker, fmt.Sprintf("measurement_%d", i+1), start)
		account := []string{f.OwnerID, f.ForeignID}[i]
		measurementExec(t, f.Pool, `UPDATE public.users SET max_hr_bpm=$2 WHERE id=$1`, account, 200-20*i)
		measurementExec(t, f.Pool, `UPDATE public.activities SET started_at=$2, ended_at=$3 WHERE id=$1`, id, start.Add(time.Second), start.Add(2*time.Second))
		measurementSetRange(t, f.Pool, id, start, start.Add(3*time.Second), true)
	}
	f.Compress(measurementRequiredFixture{t}, ctx)
	measurementAssertSharedChunk(t, f, first, second, start)
	measurementAssertChunkACL(t, f.Pool)

	pool := measurementTestPool(t)
	db := &DB{Pool: pool}
	baseline := measurementState(t, pool)
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	times := []time.Time{start, start.Add(time.Second), start.Add(2 * time.Second), start.Add(3 * time.Second)}
	var boundedQuery measurementQuery
	for round := range 2 {
		for i, tc := range []struct{ account, id, other string }{{f.OwnerID, first, second}, {f.ForeignID, second, first}} {
			t.Run(fmt.Sprintf("account_%d_round_%d", i+1, round+1), func(t *testing.T) {
				marker := float64(i + 1)
				err := db.withOwnedActivityMeasurementTx(t.Context(), tc.account, tc.id, "stored", func(tx pgx.Tx, root string) error {
					state := measurementState(t, tx)
					want := measurementConnectionState{role, tc.account, tc.id, "stored", "repeatable read", "on", baseline.pid}
					if state != want || root != tc.id {
						t.Fatalf("request state=%+v root=%s, want %+v/%s", state, root, want, tc.id)
					}
					recorded := &measurementRecordedTx{Tx: tx}
					rows, err := getMeasurementStoredStreams(t.Context(), recorded)
					if err != nil {
						return err
					}
					measurementAssertRows(t, rows, times, marker)
					if len(recorded.queries) != 1 {
						t.Fatalf("got %d concrete source queries, want one", len(recorded.queries))
					}
					query := recorded.queries[0]
					wantSQL := measurementStoredSQL + streamTimeBoundSQL(2) + ` ORDER BY time ASC`
					if query.sql != wantSQL || len(query.args) != 4 {
						t.Fatalf("stored load did not bind its concrete source and exact valid range: %q, %#v", query.sql, query.args)
					}
					lo, loOK := query.args[2].(time.Time)
					hi, hiOK := query.args[3].(time.Time)
					if query.args[0] != pgx.QueryExecModeCacheDescribe || query.args[1] != tc.id || !loOK || !hiOK || !lo.Equal(start) || !hi.Equal(start.Add(3*time.Second)) {
						t.Fatalf("stored load did not bind its concrete source and exact valid range: %q, %#v", query.sql, query.args)
					}
					if i == 0 {
						boundedQuery = query
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				rows, _, err := db.GetOwnedActivityStreams(t.Context(), tc.account, tc.id, "effective")
				if err != nil {
					t.Fatal(err)
				}
				measurementAssertRows(t, rows, times[1:3], marker)
				fields, err := db.GetOwnedActivityDeveloperFields(t.Context(), tc.account, tc.id)
				key := fmt.Sprintf("measurement_%d", i+1)
				if err != nil || !reflect.DeepEqual(fields, []DeveloperFieldInfo{{FieldKey: key, FieldName: key}}) {
					t.Fatalf("own fields=%+v err=%v", fields, err)
				}
				t.Run("dive_and_zone_fallback", func(t *testing.T) {
					measurementAssertDerivedReads(t, db, tc.account, tc.id, i)
				})
				for _, id := range []string{tc.other, uuid.NewString()} {
					if _, err := db.GetOwnedActivityDiveInfo(t.Context(), tc.account, id); !errors.Is(err, ErrActivityNotFound) {
						t.Fatalf("other or missing activity dive error=%v", err)
					}
					if _, err := db.GetOwnedActivityZoneDistributionInputs(t.Context(), tc.account, id); !errors.Is(err, ErrActivityNotFound) {
						t.Fatalf("other or missing activity zones error=%v", err)
					}
				}
				if _, _, err := db.GetOwnedActivityStreams(t.Context(), tc.account, tc.other, "stored"); !errors.Is(err, ErrActivityNotFound) {
					t.Fatalf("other account activity error=%v", err)
				}
				if _, err := db.GetOwnedActivityDeveloperFields(t.Context(), tc.account, tc.other); !errors.Is(err, ErrActivityNotFound) {
					t.Fatalf("other account metadata error=%v", err)
				}
				if got := measurementState(t, pool); got != baseline {
					t.Fatalf("connection binding leaked after commit/rollback: %+v, want %+v", got, baseline)
				}
			})
		}
	}
	t.Run("bounded_physical_plan", func(t *testing.T) { measurementComparePlan(t, f, first, start, boundedQuery) })

	t.Run("invalid_range_keeps_all_stored_samples", func(t *testing.T) {
		measurementSetRange(t, f.Pool, first, start.Add(time.Second), start.Add(2*time.Second), false)
		err := db.withOwnedActivityMeasurementTx(t.Context(), f.OwnerID, first, "stored", func(tx pgx.Tx, _ string) error {
			r := &measurementRecordedTx{Tx: tx}
			rows, err := getMeasurementStoredStreams(t.Context(), r)
			if err != nil {
				return err
			}
			measurementAssertRows(t, rows, times, 1)
			if len(r.queries) != 1 || r.queries[0].sql != measurementStoredSQL+` ORDER BY time ASC` || !reflect.DeepEqual(r.queries[0].args, []any{first}) {
				t.Fatal("invalid range must retain source ID and omit stale time bounds")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		fields, err := db.GetOwnedActivityDeveloperFields(t.Context(), f.OwnerID, first)
		if err != nil || len(fields) != 1 || fields[0].FieldKey != "measurement_1" {
			t.Fatalf("stale-range fields=%+v err=%v", fields, err)
		}
	})
	t.Run("mixed_rowstore", func(t *testing.T) {
		fresh := start.Add(28 * 24 * time.Hour)
		measurementExec(t, f.Pool, `INSERT INTO public.activity_streams (activity_id,time,speed_ms,glucose_mg_dl) VALUES ($1,$2,1,101)`, first, fresh)
		measurementSetRange(t, f.Pool, first, start, fresh, true)
		var rowstore bool
		if err := f.Pool.QueryRow(t.Context(), `SELECT NOT is_compressed FROM timescaledb_information.chunks
			WHERE hypertable_schema='public' AND hypertable_name='activity_streams' AND range_start <= $1 AND $1 < range_end`, fresh).Scan(&rowstore); err != nil || !rowstore {
			t.Fatalf("fresh chunk must be rowstore: %v, %v", rowstore, err)
		}
		rows, _, err := db.GetOwnedActivityStreams(t.Context(), f.OwnerID, first, "stored")
		if err != nil {
			t.Fatal(err)
		}
		measurementAssertRows(t, rows, append(slices.Clone(times), fresh), 1)
		measurementAssertSharedChunk(t, f, first, second, start)
	})
	t.Run("valid_empty_range", func(t *testing.T) {
		empty := f.AddActivity(t, t.Context(), f.OwnerID, start.Add(time.Hour), 0)
		measurementSetRange(t, f.Pool, empty, nil, nil, true)
		err := db.withOwnedActivityMeasurementTx(t.Context(), f.OwnerID, empty, "stored", func(tx pgx.Tx, _ string) error {
			r := &measurementRecordedTx{Tx: tx}
			rows, err := getMeasurementStoredStreams(t.Context(), r)
			if len(rows) != 0 || len(r.queries) != 0 {
				t.Fatal("valid empty range should not scan a measurement chunk")
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		fields, err := db.GetOwnedActivityDeveloperFields(t.Context(), f.OwnerID, empty)
		if err != nil || len(fields) != 0 {
			t.Fatalf("empty fields=%+v err=%v", fields, err)
		}
	})
}

func measurementBind(t *testing.T, tx pgx.Tx, account, id, mode string) {
	t.Helper()
	measurementExec(t, tx, `SET LOCAL ROLE NONE`)
	measurementExec(t, tx, `SELECT set_config('app.current_user_id',$1,true),
		set_config('skadia.activity_measurement_id',$2,true),set_config('skadia.activity_measurement_mode',$3,true)`, account, id, mode)
	measurementExec(t, tx, "SET LOCAL ROLE "+pgx.Identifier{dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)}.Sanitize())
}

func TestActivityMeasurementReads_OperatorParentAndChildPolicy(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	account, root, visible, hidden := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	start := time.Date(2046, 3, 1, 0, 0, 0, 0, time.UTC)
	measurementExec(t, tx, `INSERT INTO users (id,username,email,registration_source) VALUES ($1,$2,$3,'test')`, account, "measurement-"+account, account+"@example.test")
	measurementExec(t, tx, `INSERT INTO activities (id,user_id,sport_type,started_at,ended_at)
		VALUES ($1,$4,'multisport',$5::timestamptz,$5::timestamptz+interval '10 seconds'),
		       ($2,$4,'running',$5::timestamptz,$5::timestamptz+interval '10 seconds'),
		       ($3,$4,'running',$5::timestamptz,$5::timestamptz+interval '10 seconds')`, root, visible, hidden, account, start)
	measurementExec(t, tx, `UPDATE activities SET parent_id=$1 WHERE id IN ($2,$3)`, root, visible, hidden)
	measurementExec(t, tx, `INSERT INTO activity_streams (activity_id,time,speed_ms,glucose_mg_dl,developer_fields)
		VALUES ($1,$4,1,101,'{"measurement_root":1}'),($2,$4,2,102,'{"measurement_visible":2}'),($3,$4,3,103,'{"measurement_hidden":3}')`, root, visible, hidden, start)
	role := dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)
	policy := pgx.Identifier{"measurement_parent_" + uuid.NewString()}.Sanitize()
	measurementExec(t, tx, `CREATE POLICY `+policy+` ON public.activities AS RESTRICTIVE FOR SELECT TO `+pgx.Identifier{role}.Sanitize()+
		` USING (current_user=public.skadia_db_role('skadia_request') AND id <> '`+hidden+`'::uuid)`)
	for _, tc := range []struct {
		name, id, mode string
		sources        []string
		marker         float64
	}{
		{"root_stored_filters_child", root, "stored", []string{visible}, 2},
		{"root_self_keeps_root", root, "self", []string{root}, 1},
		{"visible_child", visible, "self", []string{visible}, 2},
		{"hidden_parent", hidden, "self", []string{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			measurementBind(t, tx, account, tc.id, tc.mode)
			if state := measurementState(t, tx); state.role != role || state.account != account || state.activity != tc.id {
				t.Fatalf("wrong active request state: %+v", state)
			}
			// Check both views without the Go reader's per-source predicate. Each
			// fixture activity has one sample, so the stream IDs also prove the
			// projection returned no extra samples.
			for _, check := range []struct{ name, sql string }{
				{"sources", `SELECT activity_id::text FROM public.skadia_activity_measurement_sources ORDER BY activity_id`},
				{"samples", `SELECT activity_id::text FROM public.skadia_activity_measurement_stream ORDER BY activity_id`},
			} {
				rows, err := tx.Query(ctx, check.sql)
				if err != nil {
					t.Fatal(err)
				}
				ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || !slices.Equal(ids, tc.sources) {
					t.Fatalf("projected %s IDs=%v want=%v err=%v", check.name, ids, tc.sources, err)
				}
			}
			streams, err := getMeasurementStoredStreams(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.sources) == 0 {
				if len(streams) != 0 {
					t.Fatal("operator-hidden parent returned samples")
				}
			} else {
				measurementAssertRows(t, streams, []time.Time{start}, tc.marker)
			}
			var fields int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.skadia_activity_measurement_fields`).Scan(&fields); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.mode == "self" && len(tc.sources) > 0 {
				want = 1
			}
			if fields != want {
				t.Fatalf("projected fields=%d want=%d", fields, want)
			}
		})
	}
}

type measurementPlanNode struct {
	Relation string                `json:"Relation Name"`
	Loops    float64               `json:"Actual Loops"`
	Rows     float64               `json:"Actual Rows"`
	Filtered float64               `json:"Rows Removed by Filter"`
	Plans    []measurementPlanNode `json:"Plans"`
}

type measurementPlanEvidence struct {
	batches, filtered float64
	other             []string
}

func measurementComparePlan(t *testing.T, f *testdb.CompressedFixture, id string, start time.Time, scoped measurementQuery) {
	t.Helper()
	if scoped.sql == "" {
		t.Fatal("bounded production query was not recorded")
	}
	ctx := t.Context()
	tx, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	rows, err := tx.Query(ctx, `SELECT c.table_name,COALESCE(cc.table_name,''),i.range_start <= $1 AND $1 < i.range_end
		FROM _timescaledb_catalog.chunk c LEFT JOIN _timescaledb_catalog.chunk cc ON cc.id=c.compressed_chunk_id
		JOIN timescaledb_information.chunks i ON i.chunk_schema=c.schema_name AND i.chunk_name=c.table_name
		WHERE i.hypertable_schema='public' AND i.hypertable_name='activity_streams'`, start)
	if err != nil {
		t.Fatal(err)
	}
	type physicalChunk struct {
		Rowstore, Batch string
		Target          bool
	}
	physical, err := pgx.CollectRows(rows, pgx.RowToStructByPos[physicalChunk])
	if err != nil {
		t.Fatal(err)
	}
	target, batch := map[string]bool{}, map[string]bool{}
	for _, p := range physical {
		target[p.Rowstore] = p.Target
		if p.Batch != "" {
			target[p.Batch] = p.Target
			batch[p.Batch] = true
		}
	}
	if len(physical) < 2 {
		t.Fatal("plan fixture requires a target and a disjoint chunk")
	}
	measure := func(sql string, args ...any) measurementPlanEvidence {
		t.Helper()
		var raw []byte
		if err := tx.QueryRow(ctx, `EXPLAIN (ANALYZE,FORMAT JSON,TIMING OFF,SUMMARY OFF) `+sql, args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var result []struct{ Plan measurementPlanNode }
		if err := json.Unmarshal(raw, &result); err != nil || len(result) != 1 {
			t.Fatalf("execution plan JSON: %v", err)
		}
		var out measurementPlanEvidence
		var visit func(measurementPlanNode)
		visit = func(n measurementPlanNode) {
			if wanted, known := target[n.Relation]; known && n.Loops > 0 {
				if !wanted {
					out.other = append(out.other, n.Relation)
				} else if batch[n.Relation] {
					out.batches += n.Rows * n.Loops
					out.filtered += n.Filtered * n.Loops
				}
			}
			for _, child := range n.Plans {
				visit(child)
			}
		}
		visit(result[0].Plan)
		return out
	}
	assertScan := func(label string, raw, projected measurementPlanEvidence) {
		t.Helper()
		t.Logf("%s: raw=%+v account-bound=%+v", label, raw, projected)
		if raw.batches <= 0 || len(raw.other) != 0 {
			t.Fatalf("%s: reference did not read compressed batches exclusively in the target chunk", label)
		}
		if projected.batches != raw.batches || projected.filtered > raw.filtered || len(projected.other) != 0 {
			t.Fatalf("%s: projection broadened the compressed batch or time-chunk scan", label)
		}
	}
	// Use the reader's full projection and concrete bounds, not count(*).
	bounds := []any{pgx.QueryExecModeCacheDescribe, id, start, start.Add(3 * time.Second)}
	storedRaw := measure(`SELECT `+streamPointColumnsSQL+` FROM public.activity_streams
		WHERE activity_id=$1 AND time >= $2 AND time <= $3 ORDER BY time ASC`, bounds...)
	// Compare the sampling phase of the field query: the later catalog
	// lookup does not read hypertable chunks. The projection must prune using
	// its internally derived bounds; it receives no activity/time parameters.
	fieldsRaw := measure(`SELECT developer_fields FROM public.activity_streams
		WHERE activity_id=$1 AND time >= $2 AND time <= $3 AND developer_fields IS NOT NULL
		ORDER BY time LIMIT 5000`, bounds...)
	measurementBind(t, tx, f.OwnerID, id, "stored")
	assertScan("stored samples", storedRaw, measure(scoped.sql, scoped.args...))
	measurementBind(t, tx, f.OwnerID, id, "self")
	assertScan("developer fields", fieldsRaw, measure(`SELECT field_key, field_name, units, app_id
		FROM public.skadia_activity_measurement_fields ORDER BY field_key`))
}

func measurementAssertChunkACL(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	rows, err := pool.Query(t.Context(), `WITH relations AS (
		SELECT 'public.activity_streams'::regclass AS oid
		UNION SELECT format('%I.%I', c.schema_name,c.table_name)::regclass
		FROM _timescaledb_catalog.chunk c JOIN _timescaledb_catalog.hypertable h ON h.id=c.hypertable_id
		WHERE h.schema_name='public' AND h.table_name='activity_streams'
		UNION SELECT format('%I.%I', cc.schema_name,cc.table_name)::regclass
		FROM _timescaledb_catalog.chunk c JOIN _timescaledb_catalog.hypertable h ON h.id=c.hypertable_id
		JOIN _timescaledb_catalog.chunk cc ON cc.id=c.compressed_chunk_id
		WHERE h.schema_name='public' AND h.table_name='activity_streams'
	) SELECT oid::text FROM relations WHERE
		has_table_privilege($1,oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
		OR has_any_column_privilege($1,oid,'SELECT,INSERT,UPDATE,REFERENCES')`, role)
	if err != nil {
		t.Fatal(err)
	}
	granted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(granted) != 0 {
		t.Fatalf("request base/chunk privileges=%v err=%v", granted, err)
	}
}

package database

import (
	"iter"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// columnFields visits promoted fields in place of their embedded struct, so each
// measurement is checked individually even when several rows share it.
func columnFields(row reflect.Value) iter.Seq2[reflect.StructField, reflect.Value] {
	return func(yield func(reflect.StructField, reflect.Value) bool) {
		for _, field := range reflect.VisibleFields(row.Type()) {
			if !field.Anonymous && !yield(field, row.FieldByIndex(field.Index)) {
				return
			}
		}
	}
}

// checkColumnDests checks that dests holds, for every column, the address of
// the field of the struct row points to that has the name of the column
// (avg_speed_ms is AvgSpeedMS), and that only the fields in unstored are
// missing from the list.
func checkColumnDests(t *testing.T, row any, columns []string, dests []any, unstored ...string) {
	t.Helper()
	if len(dests) != len(columns) {
		t.Fatalf("%d destinations for %d columns", len(dests), len(columns))
	}
	v := reflect.ValueOf(row).Elem()
	fields := make(map[string]reflect.Value, v.NumField())
	for field, value := range columnFields(v) {
		if !slices.Contains(unstored, field.Name) {
			fields[strings.ToLower(field.Name)] = value
		}
	}
	for i, column := range columns {
		name := strings.ReplaceAll(column, "_", "")
		field, ok := fields[name]
		if !ok {
			t.Errorf("column %s has no field of its own", column)
			continue
		}
		delete(fields, name)
		if reflect.ValueOf(dests[i]).Pointer() != field.Addr().Pointer() {
			t.Errorf("the destination of column %s is not the field with its name", column)
		}
	}
	for name := range fields {
		t.Errorf("field %s has no column", name)
	}
}

func TestStreamScanDestsMatchColumns(t *testing.T) {
	columns := sqlColumnNames(streamPointColumnsSQL)
	var point model.StreamPoint
	checkColumnDests(t, &point, columns, streamPointScanDest(&point), "DeveloperFieldsFormat")
	var response model.StreamResponse
	checkColumnDests(t, &response, columns, streamResponseScanDest(&response), "DeveloperFieldsFormat")
}

// TestInsertStreamsStoresMissingValuesAsNull inserts a point with values and
// one without. Everything the second one lacks must be NULL, developer fields
// included, for which a JSON null would be the wrong value.
func TestInsertStreamsStoresMissingValuesAsNull(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	start := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, db.Pool, start)
	full := fullStreamPoint(t, start, 1)
	if err := db.InsertStreams(ctx, id, []model.StreamPoint{full, {Time: start.Add(time.Second)}}); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}
	var stored []int
	if err := db.Pool.QueryRow(ctx, `
		SELECT array_agg(num_nonnulls(`+streamPointColumnsSQL+`) ORDER BY time)
		FROM activity_streams WHERE activity_id = $1`, id).Scan(&stored); err != nil {
		t.Fatalf("count stored values: %v", err)
	}
	if want := []int{len(sqlColumnNames(streamPointColumnsSQL)), 1}; !slices.Equal(stored, want) {
		t.Errorf("stored values per point = %v, want %v", stored, want)
	}
	got, err := db.GetStreamPoints(ctx, id)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	assertStreamsEqual(t, "stored points", got, []model.StreamPoint{full, {Time: start.Add(time.Second)}})
}

// A new column needs an explicit role even when no parser populates it yet.
func TestRecordingCoverageClassifiesEveryColumn(t *testing.T) {
	pool := testdb.Open(t)
	var columns []string
	if err := pool.QueryRow(t.Context(), `SELECT array_agg(column_name::text)
 FROM information_schema.columns WHERE table_schema='public' AND table_name='activity_streams'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	// Identity and timestamp are technical. Positions and developer series
	// cannot be counted independently as scalar columns.
	classified := map[string]bool{"activity_id": true, "time": true, "lat": true, "lng": true, "developer_fields": true}
	for _, f := range activityutil.StreamScalars() {
		if classified[f.Column] {
			t.Fatalf("duplicate scalar %s", f.Column)
		}
		classified[f.Column] = true
	}
	for _, column := range columns {
		if !classified[column] {
			t.Errorf("unclassified stream column %s", column)
		}
		delete(classified, column)
	}
	if len(classified) > 0 {
		t.Errorf("unknown stream columns: %v", classified)
	}
}

func TestRecordingCoverageStoredValues(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	start := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, db.Pool, start)
	points := []model.StreamPoint{
		fullStreamPoint(t, start, 1),
		{Time: start.Add(time.Minute), HeartRate: new(int16(0)), PowerW: new(int16(0)), Cadence: new(int16(0))},
		{Time: start.Add(121 * time.Second)},
	}
	if err := db.InsertStreams(ctx, id, points); err != nil {
		t.Fatal(err)
	}
	_, gaps := recordingTimes(activitytime.Window{}, points)
	stored, err := storedStreamCoverage(ctx, db.Pool, id, gaps)
	if err != nil {
		t.Fatal(err)
	}
	if err := stored.loadDeveloperCounts(ctx, db.Pool, id); err != nil {
		t.Fatal(err)
	}
	incoming := parsedStreamCoverage(points)
	if stored.uncovered != 0 || stored.points != incoming.points || !reflect.DeepEqual(stored.counts, incoming.counts) {
		t.Errorf("stored %+v, incoming %+v", stored, incoming)
	}
}

func TestRecordingCoverageManyGaps(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	start := time.Date(2001, 2, 3, 4, 5, 6, 123456789, time.UTC)
	id := insertRewriteTestActivity(t, ctx, db.Pool, start)
	// Every mark stands alone. Add one stored sample in each gap and
	// one outside either edge, none of which should be covered.
	const n = 2048
	incoming := make([]model.StreamPoint, n)
	stored := []model.StreamPoint{{Time: start.Add(-time.Microsecond)}}
	for i := range incoming {
		at := start.Add(time.Duration(i) * 61 * time.Second)
		incoming[i].Time = at
		stored = append(stored, incoming[i], model.StreamPoint{Time: at.Add(time.Microsecond)})
	}
	if err := db.InsertStreams(ctx, id, stored); err != nil {
		t.Fatal(err)
	}
	_, gaps := recordingTimes(activitytime.Window{}, incoming)
	got, err := storedStreamCoverage(ctx, db.Pool, id, gaps)
	if err != nil || got.uncovered != n+1 || got.points != 2*n+1 {
		t.Fatalf("uncovered %d of %d: %v", got.uncovered, got.points, err)
	}
}

// Exercise every measurement as the only addition and as the only
// obstacle, with and without a few remaining samples.
func TestRecordingCoverageMeasurements(t *testing.T) {
	check := func(name string, set func(*model.StreamPoint)) {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name             string
				stored, incoming int
				want             bool
			}{
				{"added", 0, 25, true}, {"added_sparse", 0, 3, true}, {"missing", 25, 0, false}, {"reduced", 25, 3, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					old, next := make([]model.StreamPoint, 25), make([]model.StreamPoint, 25)
					for i := range tc.stored {
						set(&old[i])
					}
					for i := range tc.incoming {
						set(&next[i])
					}
					if tc.stored != 0 {
						for i := range next {
							if name == "HeartRate" {
								next[i].Cadence = new(int16(75))
							} else {
								next[i].HeartRate = new(int16(132))
							}
						}
					}
					if got := parsedStreamCoverage(next).improves(parsedStreamCoverage(old)); got != tc.want {
						t.Errorf("improves = %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
	for _, field := range activityutil.StreamScalars() {
		if field.Present == nil {
			continue
		}
		check(field.Field, func(p *model.StreamPoint) {
			v := reflect.ValueOf(p).Elem().FieldByName(field.Field)
			v.Set(reflect.New(v.Type().Elem()))
			v.Elem().Set(reflect.ValueOf(2).Convert(v.Type().Elem()))
		})
	}
	check("Position", func(p *model.StreamPoint) { p.Lat, p.Lng = new(7.5), new(-2.5) })
	for _, key := range []string{"test", model.DeveloperPowerField} {
		check("developer_"+key, func(p *model.StreamPoint) {
			p.DeveloperFields = map[string]any{key: uint16(15)}
			p.DeveloperFieldsFormat = model.DeveloperFieldsFormatScaled
		})
	}
}

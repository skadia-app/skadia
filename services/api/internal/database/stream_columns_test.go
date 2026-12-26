package database

import (
	"iter"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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

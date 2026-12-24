package database

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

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
	for i := range v.NumField() {
		if name := v.Type().Field(i).Name; !slices.Contains(unstored, name) {
			fields[strings.ToLower(name)] = v.Field(i)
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
	columns := strings.Fields(strings.ReplaceAll(streamPointColumnsSQL, ",", " "))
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
	if want := []int{strings.Count(streamPointColumnsSQL, ",") + 1, 1}; !slices.Equal(stored, want) {
		t.Errorf("stored values per point = %v, want %v", stored, want)
	}
	got, err := db.GetStreamPoints(ctx, id)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	assertStreamsEqual(t, "stored points", got, []model.StreamPoint{full, {Time: start.Add(time.Second)}})
}

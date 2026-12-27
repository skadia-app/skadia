package database

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// fillLapFields sets every field of the lap row points to except its ID to a
// value of its own. Numbers are exact in REAL columns.
func fillLapFields(t *testing.T, row any) {
	t.Helper()
	v := reflect.ValueOf(row).Elem()
	n := 0
	for field, dest := range columnFields(v) {
		n++
		name := field.Name
		if name == "ID" {
			continue
		}
		var value any
		switch dest.Interface().(type) {
		case time.Time:
			value = time.Date(2001, 2, 3, 4, 5, n, 0, time.UTC)
		case *time.Time:
			value = new(time.Date(2001, 2, 3, 4, 5, n, 0, time.UTC))
		case string:
			value = "synthetic " + name
		case *string:
			value = new("synthetic " + name)
		case bool:
			value = true
		case int:
			value = n
		case int16:
			value = int16(n)
		case float64:
			value = float64(n) + 0.5
		case *int16:
			value = new(int16(n))
		case *int32:
			value = new(int32(n))
		case *float64:
			value = new(float64(n) + 0.5)
		case []int16:
			value = []int16{int16(n), int16(n + 1)}
		case []int32:
			value = []int32{int32(n), int32(n + 1)}
		case []float64:
			value = []float64{float64(n) + 0.5, float64(n) + 0.25}
		default:
			t.Fatalf("field %s has the unsupported type %s", name, dest.Type())
		}
		dest.Set(reflect.ValueOf(value))
	}
}

// lapFieldValue is a lap field without its pointer, nil for a missing value.
func lapFieldValue(v reflect.Value) any {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if at, ok := reflect.TypeAssert[time.Time](v); ok {
		return at.UTC()
	}
	return v.Interface()
}

func TestInsertedLapsReadBackEveryField(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	id := insertRewriteTestActivity(t, ctx, db.Pool, time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC))
	var user string
	if err := db.Pool.QueryRow(ctx, "SELECT user_id FROM activities WHERE id=$1", id).Scan(&user); err != nil {
		t.Fatal(err)
	}
	full := model.LapRecord{ID: uuid.NewString()}
	fillLapFields(t, &full)
	full.MessageIndex = 0
	empty := model.LapRecord{ID: uuid.NewString(), MessageIndex: 1}
	zeroTimer := model.LapRecord{ID: uuid.NewString(), MessageIndex: 2, HasTimer: true}
	if _, err := db.ReplaceRecordingRows(ctx, user, id, &model.ActivityData{Laps: []model.LapRecord{full, empty, zeroTimer}}, &model.ActivityData{}, RecordingRows{Details: true}); err != nil {
		t.Fatalf("replace recording rows: %v", err)
	}
	laps, err := db.GetLaps(ctx, id)
	if err != nil {
		t.Fatalf("GetLaps: %v", err)
	}
	if len(laps) != 3 {
		t.Fatalf("%d laps, want 3", len(laps))
	}

	got, want := reflect.ValueOf(laps[0]), reflect.ValueOf(full)
	for field, w := range columnFields(want) {
		if field.Name == "HasTimer" {
			continue // decides how the timer is stored, see zeroTimer
		}
		g := got.FieldByName(field.Name)
		if !g.IsValid() {
			t.Errorf("recorded field %s cannot be read back", field.Name)
			continue
		}
		if g, w := lapFieldValue(g), lapFieldValue(w); !reflect.DeepEqual(g, w) {
			t.Errorf("%s = %v, want %v", field.Name, g, w)
		}
	}
	for field := range columnFields(got) {
		if !want.FieldByName(field.Name).IsValid() {
			t.Errorf("field %s is never recorded", field.Name)
		}
	}
	if want := (model.LapResponse{ID: empty.ID, MessageIndex: 1}); !reflect.DeepEqual(laps[1], want) {
		t.Errorf("lap without values = %+v, want %+v", laps[1], want)
	}
	if want := (model.LapResponse{ID: zeroTimer.ID, MessageIndex: 2, TotalTimerTimeS: new(0.0)}); !reflect.DeepEqual(laps[2], want) {
		t.Errorf("lap with a recorded zero timer = %+v, want %+v", laps[2], want)
	}

	// An empty array or text would read back like a missing one.
	var columns int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM activity_laps l, jsonb_each(to_jsonb(l)) AS stored(name, value)
		WHERE l.id = $1 AND value <> 'null'`, empty.ID).Scan(&columns); err != nil {
		t.Fatalf("count stored values: %v", err)
	}
	if columns != 3 {
		t.Errorf("a lap without values stores %d values, want 3 (id, activity, index)", columns)
	}
}

func TestInsertedSegmentLapsReadBackEveryField(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	id := insertRewriteTestActivity(t, ctx, db.Pool, time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC))
	var user string
	if err := db.Pool.QueryRow(ctx, "SELECT user_id FROM activities WHERE id=$1", id).Scan(&user); err != nil {
		t.Fatal(err)
	}
	full := model.SegmentLapRecord{ID: uuid.NewString()}
	fillLapFields(t, &full)
	full.MessageIndex = 0
	empty := model.SegmentLapRecord{ID: uuid.NewString(), MessageIndex: 1}
	if _, err := db.ReplaceRecordingRows(ctx, user, id, &model.ActivityData{SegmentLaps: []model.SegmentLapRecord{full, empty}}, &model.ActivityData{}, RecordingRows{Details: true}); err != nil {
		t.Fatalf("replace recording rows: %v", err)
	}
	laps, err := db.GetActivitySegmentLaps(ctx, id, 10, 0)
	if err != nil {
		t.Fatalf("GetActivitySegmentLaps: %v", err)
	}
	if len(laps) != 2 {
		t.Fatalf("%d segment laps, want 2", len(laps))
	}
	got, want := reflect.ValueOf(laps[0]), reflect.ValueOf(full)
	for i := range got.NumField() {
		if g, w := lapFieldValue(got.Field(i)), lapFieldValue(want.Field(i)); !reflect.DeepEqual(g, w) {
			t.Errorf("%s = %v, want %v", got.Type().Field(i).Name, g, w)
		}
	}
	if !reflect.DeepEqual(laps[1], empty) {
		t.Errorf("segment lap without values = %+v, want %+v", laps[1], empty)
	}

	var columns int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM activity_segment_laps l, jsonb_each(to_jsonb(l)) AS stored(name, value)
		WHERE l.id = $1 AND value <> 'null'`, empty.ID).Scan(&columns); err != nil {
		t.Fatalf("count stored values: %v", err)
	}
	if columns != 3 {
		t.Errorf("a segment lap without values stores %d values, want 3 (id, activity, index)", columns)
	}
}

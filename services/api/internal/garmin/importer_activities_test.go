package garmin

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestLoadActivityIDMapShards(t *testing.T) {
	dir := t.TempDir()
	fitness := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness")
	if err := os.MkdirAll(fitness, 0755); err != nil {
		t.Fatal(err)
	}
	shards := map[string]string{
		"a_summarizedActivities.json": `[{"summarizedActivitiesExport":[
   {"activityId":101,"startTimeGmt":1700000000123},
   {"activityId":102,"startTimeGmt":1700000001123},
   {"activityId":103,"startTimeGmt":1700000001987},
   {"activityId":104,"startTimeGmt":1700000002123},
   {"activityId":0,"startTimeGmt":1700000003123},
   {"activityId":105,"startTimeGmt":0}]}]`,
		"b_summarizedActivities.json": `[{"summarizedActivitiesExport":[
   {"activityId":106,"startTimeGmt":1700000001123},
   {"activityId":107,"startTimeGmt":1700000002123},
   {"activityId":108,"startTimeGmt":1700000004123}]},
   {"summarizedActivitiesExport":[{"activityId":109,"startTimeGmt":1700000004987}]}]`,
	}
	for name, body := range shards {
		if err := os.WriteFile(filepath.Join(fitness, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	want := map[int64]int64{1700000000: 101, 1700000001: 0, 1700000002: 0, 1700000004: 0}
	src := NewDirSource(dir)
	got, complete := loadActivityIDMap(src, &ImportResult{})
	if !complete || !reflect.DeepEqual(got, want) {
		t.Fatalf("map = %v, complete = %v; want %v, true", got, complete, want)
	}
	for ts, id := range want {
		if resolved := resolveGarminActivityID(got, time.Unix(ts, 800000000)); resolved != id {
			t.Errorf("resolved %d = %d, want %d", ts, resolved, id)
		}
	}
	if resolved := resolveGarminActivityID(got, time.Unix(1700000003, 0)); resolved != 0 {
		t.Errorf("missing entry resolved to %d", resolved)
	}
	if err := os.WriteFile(filepath.Join(fitness, "c_summarizedActivities.json"), []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	got, complete = loadActivityIDMap(src, &ImportResult{})
	if complete || !reflect.DeepEqual(got, want) {
		t.Fatalf("partial map = %v, complete = %v; want %v, false", got, complete, want)
	}
}

func TestLoadActivityIDMapMissing(t *testing.T) {
	got, complete := loadActivityIDMap(NewDirSource(t.TempDir()), &ImportResult{})
	if got != nil || !complete {
		t.Fatalf("map = %v, complete = %v; want nil, true", got, complete)
	}
	if resolved := resolveGarminActivityID(got, time.Unix(1700000000, 0)); resolved != 0 {
		t.Errorf("nil map resolved to %d", resolved)
	}
}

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

func writeGarminSummarizedFixture(t *testing.T, content string) *DirSource {
	t.Helper()
	dir := t.TempDir()
	rel := filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_0_summarizedActivities.json")
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir fixture dir: %v", err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write summarizedActivities fixture: %v", err)
	}
	return NewDirSource(dir)
}

func TestLoadActivityIDMapExcludesChildrenAndResolvesNearestWithin60s(t *testing.T) {
	baseTS := int64(1720000000)
	src := writeGarminSummarizedFixture(t, `[{
		"summarizedActivitiesExport": [
			{"activityId": 910001, "startTimeGmt": 1720000000000},
			{"activityId": 910002, "parentId": 910001, "startTimeGmt": 1720000000000},
			{"activityId": 910003, "parentId": 910001, "startTimeGmt": 1720001800000},
			{"activityId": 910004, "startTimeGmt": 1720005000000},
			{"activityId": 910005, "startTimeGmt": 1720010000000},
			{"activityId": 910006, "startTimeGmt": 1720010000000},
			{"activityId": 910007, "startTimeGmt": 1720020000000},
			{"activityId": 910008, "startTimeGmt": 1720020020000}
		]
	}]`)

	idMap, ok := loadActivityIDMap(src, &ImportResult{})
	if !ok {
		t.Fatal("loadActivityIDMap ok = false, want true")
	}

	// Multisport parent must not collide with its child leg sharing the same start second.
	if got := resolveGarminActivityID(idMap, time.Unix(baseTS, 0)); got != 910001 {
		t.Fatalf("multisport parent exact match = %d, want 910001", got)
	}
	// Second child leg timestamp must not be present in the map.
	if got := resolveGarminActivityID(idMap, time.Unix(baseTS+1800, 0)); got != 0 {
		t.Fatalf("child leg timestamp resolved to %d, want 0", got)
	}

	// Unique nearest matches within ±60s (before and after, including boundary).
	if got := resolveGarminActivityID(idMap, time.Unix(1720005000+42, 0)); got != 910004 {
		t.Fatalf("offset +42s = %d, want 910004", got)
	}
	if got := resolveGarminActivityID(idMap, time.Unix(1720005000-60, 0)); got != 910004 {
		t.Fatalf("offset -60s = %d, want 910004", got)
	}
	if got := resolveGarminActivityID(idMap, time.Unix(1720005000+60, 0)); got != 910004 {
		t.Fatalf("offset +60s = %d, want 910004", got)
	}
	// Outside ±60s window must not match.
	if got := resolveGarminActivityID(idMap, time.Unix(1720005000+61, 0)); got != 0 {
		t.Fatalf("offset +61s = %d, want 0", got)
	}

	// Ambiguous exact bucket (two top-level activities at the same second) stays 0.
	if got := resolveGarminActivityID(idMap, time.Unix(1720010000, 0)); got != 0 {
		t.Fatalf("ambiguous exact match = %d, want 0", got)
	}
	// Nearest match pointing to an ambiguous bucket must also stay 0.
	if got := resolveGarminActivityID(idMap, time.Unix(1720010000+5, 0)); got != 0 {
		t.Fatalf("nearest match to ambiguous bucket = %d, want 0", got)
	}

	// Equidistant neighbors (+10s and -10s) are ambiguous and must return 0.
	if got := resolveGarminActivityID(idMap, time.Unix(1720020010, 0)); got != 0 {
		t.Fatalf("equidistant tie = %d, want 0", got)
	}
	// Strictly closer neighbor within ±60s resolves uniquely.
	if got := resolveGarminActivityID(idMap, time.Unix(1720020004, 0)); got != 910007 {
		t.Fatalf("unique closer neighbor = %d, want 910007", got)
	}
	if got := resolveGarminActivityID(idMap, time.Unix(1720020017, 0)); got != 910008 {
		t.Fatalf("unique closer neighbor (second) = %d, want 910008", got)
	}
}

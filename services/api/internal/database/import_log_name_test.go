package database

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The history names the activity of an entry, and without one when the recording
// began. File names of private sources stay hidden.
func TestImportHistoryNamesRecordings(t *testing.T) {
	seed, user := activitiesParentTestDB(t)
	_, other := activitiesParentTestDB(t)
	start := time.Date(2031, 3, 4, 8, 0, 0, 0, time.UTC)
	insert := func(owner, title string) string {
		t.Helper()
		a, err := seed.InsertActivity(t.Context(), owner, &model.ActivityData{SportType: "cycling", StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := seed.Pool.Exec(t.Context(), `UPDATE activities SET title = $2, title_is_manual = true, timezone = 'Asia/Tokyo' WHERE id = $1`, a.ID, title); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	own, deleted, foreign := insert(user, "Around the lake"), insert(user, "Deleted"), insert(other, "Private tour")

	pool, accounts := strict.Open(t)
	db := &DB{Pool: pool, Accounts: accounts}
	ctx := dbaccount.As(t.Context(), user)
	want := map[string]string{}
	for name, tc := range map[string]struct {
		activity string
		started  time.Time
		metadata string
		want     string
	}{
		"imported": {own, start.Add(time.Hour), "", "Around the lake 2031-03-04T08:00:00Z"},
		"failed":   {"", start.Add(time.Hour), "", " 2031-03-04T09:00:00Z"},
		"deleted":  {deleted, start.Add(time.Hour), "", " 2031-03-04T09:00:00Z"},
		"foreign":  {foreign, time.Time{}, "", " "},
		"unknown":  {"", time.Time{}, "", " "},
		"no time":  {"", time.Time{}, `{"started_at": "yesterday"}`, " "},
		"number":   {"", time.Time{}, `{"started_at": 5}`, " "},
	} {
		tracker := db.NewImportTracker(ctx, user, "garmin", "private.fit", nil, nil, model.ImportTypeActivity)
		tracker.SetStartedAt(ctx, tc.started)
		if tc.metadata != "" {
			tracker.SetMetadata(ctx, json.RawMessage(tc.metadata))
		}
		if name == "failed" {
			tracker.Error(ctx, errors.New("synthetic"))
		}
		if tc.activity != "" {
			if _, err := seed.Pool.Exec(t.Context(), `UPDATE import_log SET activity_id = $2 WHERE id = $1`, tracker.LogID(), tc.activity); err != nil {
				t.Fatal(err)
			}
		}
		want[tracker.LogID()] = name + ": " + tc.want
	}
	if _, err := seed.Pool.Exec(t.Context(), `DELETE FROM activities WHERE id = $1`, deleted); err != nil {
		t.Fatal(err)
	}
	entries, _, err := db.ListImportLog(ctx, user, []string{"pending", "error"}, "garmin", model.ImportTypeActivity, 20, 0)
	if err != nil || len(entries) != len(want) {
		t.Fatalf("%d entries, %v", len(entries), err)
	}
	for _, e := range entries {
		name, value, _ := strings.Cut(want[e.ID], ": ")
		got := e.ActivityTitle + " "
		if e.StartedAt != nil {
			got += e.StartedAt.UTC().Format(time.RFC3339)
		}
		if zone := name == "imported"; (e.Timezone != nil && *e.Timezone == "Asia/Tokyo") != zone {
			t.Errorf("%s: time zone %v", name, e.Timezone)
		}
		if got != value || e.Filename != "" || e.Metadata != nil {
			t.Errorf("%s: %q, want %q; %q, %s", name, got, value, e.Filename, e.Metadata)
		}
	}
}

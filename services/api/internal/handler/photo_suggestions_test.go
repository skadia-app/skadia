package handler

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Questions store which activities a photo may belong to. What the user sees
// is how these are shown today, also if the question is older than the merge,
// the group or the deletion.
func TestPhotoSuggestionsNameTheToursOfToday(t *testing.T) {
	q := newPhotoQuestions(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.fixture.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	start := time.Date(2031, 5, 4, 9, 0, 0, 0, time.UTC)
	activity := func(user, title, zone string) string {
		id := uuid.NewString()
		exec(`INSERT INTO activities (id, user_id, sport_type, title, started_at, ended_at, timezone)
			VALUES ($1, $2, 'cycling', $3, $4, $4::timestamptz + interval '1 hour', NULLIF($5, ''))`, id, user, title, start, zone)
		return id
	}
	exec(`UPDATE users SET timezone = 'Europe/Berlin' WHERE id = $1`, q.user)
	alone := activity(q.user, "Alone", "")
	main, second := activity(q.user, "Main", "Asia/Tokyo"), activity(q.user, "Second", "UTC")
	exec(`WITH grp AS (
			INSERT INTO recording_groups (id, user_id, primary_activity_id, primary_choice) VALUES ($1, $2, $3, 'user') RETURNING id
		) INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest(ARRAY[$3, $4]::uuid[]) m(id)`,
		uuid.NewString(), q.user, main, second)
	result, source := activity(q.user, "Result", "UTC"), activity(q.user, "Source", "UTC")
	exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, result, source, q.user)
	whole, sourceWhole := activity(q.user, "Whole", "UTC"), activity(q.user, "Source whole", "UTC")
	leg := activity(q.user, "Leg", "UTC")
	exec(`UPDATE activities SET sport_type = 'multisport' WHERE id = $1`, sourceWhole)
	exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, leg, sourceWhole)
	exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, whole, sourceWhole, q.user)
	theirs := activity(insertTestUser(t, q.fixture), "Theirs", "UTC")
	deleted := uuid.NewString()

	suggestion := func(id, title, zone string) map[string]any {
		return map[string]any{"activity_id": id, "activity_title": title, "started_at": "2031-05-04T09:00:00Z", "timezone": zone}
	}
	old := func(id string) map[string]any {
		return map[string]any{"activity_id": id, "activity_title": "Old title", "started_at": "2001-01-01T00:00:00Z"}
	}
	stored := map[string]map[string]any{
		"new":     {"candidate_ids": []string{second, alone, main}},
		"old":     {"ambiguous_candidates": []any{old(source), old(deleted), old(theirs), old(result)}},
		"leg":     {"candidate_ids": []string{leg}},
		"nothing": {"candidate_ids": []string{deleted, theirs, "no id"}},
	}
	want := map[string]map[string]any{
		"new": {
			"candidate_ids":        []any{main, alone},
			"ambiguous_candidates": []any{suggestion(main, "Main", "Asia/Tokyo"), suggestion(alone, "Alone", "Europe/Berlin")},
		},
		"old":     {"candidate_ids": []any{result}, "ambiguous_candidates": []any{suggestion(result, "Result", "UTC")}},
		"leg":     {"candidate_ids": []any{whole}, "ambiguous_candidates": []any{suggestion(whole, "Whole", "UTC")}},
		"nothing": {},
	}
	for name, metadata := range stored {
		if _, err := q.h.DB.CreateImportQueueItem(q.ctx, database.ImportQueueItem{
			UserID: q.user, QueueType: "image_ambiguous", OriginalFilename: name, Metadata: metadata,
		}); err != nil {
			t.Fatal(err)
		}
	}

	rec := q.request(q.h.ListImportQueue, http.MethodGet, "", "")
	var items []struct {
		Filename string
		Metadata map[string]any
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil || len(items) != len(stored) {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	for _, item := range items {
		if !reflect.DeepEqual(item.Metadata, want[item.Filename]) {
			t.Errorf("%s: %v, want %v", item.Filename, item.Metadata, want[item.Filename])
		}
	}
}

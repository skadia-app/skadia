package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// rememberedMarks returns the hashes and the times that are remembered of the
// deleted recordings of an account.
func rememberedMarks(t *testing.T, pool *pgxpool.Pool, user string) (hashes, times string) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `SELECT COALESCE(string_agg(file_hash, ' ' ORDER BY file_hash), ''),
		COALESCE(string_agg(to_char(started_at AT TIME ZONE 'UTC', 'HH24:MI') || '-' || to_char(ended_at AT TIME ZONE 'UTC', 'HH24:MI'), ' ' ORDER BY started_at), '')
		FROM deleted_recordings WHERE user_id = $1`, user).Scan(&hashes, &times); err != nil {
		t.Fatal(err)
	}
	return hashes, times
}

// The result of a merge has no file of its own: only its sources are
// remembered, and only when they are deleted too.
func TestDeletedFusionRemembersItsDeletedSources(t *testing.T) {
	for _, tc := range []struct{ name, hashes, times string }{
		{name: "undone"},
		{name: "deleted alone"},
		{"deleted with its sources", "one two", clockTimes(fuStart, fuSeconds-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFUEnv(t)
			req := e.request()
			for i, hash := range []string{"one", "two"} {
				e.exec(`UPDATE activities SET file_hash = $2, garmin_activity_id = $3 WHERE id = $1`, req.Sources[i], hash, i+1)
			}
			// Both devices recorded from start to end, so there is one time.
			id := e.merge(req)
			var rr *httptest.ResponseRecorder
			remove := bulkDeleteFixture{pool: e.pool, h: e.h, user: e.userID}
			switch tc.name {
			case "undone":
				rr = revertFixture{pool: e.pool, h: e.h, user: e.userID}.revertID(e.ctx, id)
			case "deleted alone":
				rr = remove.request(t, e.ctx, id)
			default:
				rr = remove.request(t, e.ctx, append(req.Sources, id)...)
			}
			if rr.Code/100 != 2 {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body)
			}
			if hashes, times := rememberedMarks(t, e.pool, e.userID); hashes != tc.hashes || times != tc.times {
				t.Errorf("remembered %q and %q, want %q and %q", hashes, times, tc.hashes, tc.times)
			}
			var left, garminIDs int
			if err := e.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM activities WHERE user_id = $1),
				(SELECT count(*) FROM deleted_recordings WHERE user_id = $1 AND garmin_activity_id IS NOT NULL)`, e.userID).Scan(&left, &garminIDs); err != nil || left+garminIDs != 2 {
				t.Errorf("%d activities left and %d IDs remembered (%v), want both sources in one or the other", left, garminIDs, err)
			}
		})
	}
}

func clockTimes(start time.Time, seconds int) string {
	return start.UTC().Format("15:04") + "-" + start.UTC().Add(time.Duration(seconds)*time.Second).Format("15:04")
}

// Only the first part of a split activity keeps the file. It stands for the
// whole recording.
func TestDeletedSplitPartsRememberTheRecordingOnce(t *testing.T) {
	e := newWTEnv(t)
	id := e.activity()
	if _, err := e.pool.Exec(e.ctx, `UPDATE activities SET file_hash = 'whole' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	rec := e.post("/api/v1/activities/"+id+"/split", map[string]string{"split_at": wtStart.Add(1800 * time.Second).Format(time.RFC3339)})
	var part struct {
		NewID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &part); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("split: %d %v", rec.Code, err)
	}
	for _, step := range []struct{ name, id, hashes, times string }{
		{name: "second part", id: part.NewID},
		{"first part", id, "whole", clockTimes(wtStart, wtDurS)},
	} {
		if n, err := e.db.DeleteActivities(e.ctx, e.user, []string{step.id}); err != nil || n != 1 {
			t.Fatalf("%s: deleted %d: %v", step.name, n, err)
		}
		if hashes, times := rememberedMarks(t, e.pool, e.user); hashes != step.hashes || times != step.times {
			t.Errorf("%s: remembered %q and %q, want %q and %q", step.name, hashes, times, step.hashes, step.times)
		}
	}
}

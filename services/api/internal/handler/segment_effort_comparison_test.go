package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func riderPageRouter(h *Handler) chi.Router {
	router := chi.NewRouter()
	router.Get("/api/v1/activities/{id}/segments", h.GetActivitySegmentEfforts)
	router.Get("/api/v1/activities/{id}/segments/comparison", h.GetActivitySegmentComparison)
	router.Get("/api/v1/segment-prs", h.GetSegmentPRs)
	router.Get("/api/v1/segment-prs/global-top", h.GetGlobalTopSegmentEfforts)
	return router
}

// riderPageRequest is a request as it arrives after the sign-in: its database
// work is bound to the account.
func riderPageRequest(ctx context.Context, user string, admin bool, path string) *http.Request {
	ctx = dbaccount.Authenticated(withUserAndAdmin(ctx, user, admin), user, admin, admin)
	return httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/"+path, nil)
}

// The responses a rider's pages are built from: the efforts of an activity,
// their comparison with everyone and the two lists of best times.
func TestRiderPageResponses_DB(t *testing.T) {
	pool := testdb.Open(t)
	h := &Handler{DB: &database.DB{}}
	h.DB.Pool, h.DB.Accounts = strict.Open(t)
	owner, rider, other := insertTestUser(t, pool), insertTestUser(t, pool), insertTestUser(t, pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	segment, version := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility) VALUES ($1, $2, 'Test course', 'bike', 'standard', 'public')`, segment, owner)
	exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, NULL, $3)`, version, segment, owner)
	start := time.Date(2026, 5, 14, 9, 30, 0, 0, time.UTC)
	rode := func(user string, elapsed int) (activity, effort string) {
		t.Helper()
		activity, effort = uuid.NewString(), uuid.NewString()
		start = start.Add(time.Hour)
		exec(`INSERT INTO activities (id, user_id, sport_type, sub_type, title, started_at, moving_time_s, elapsed_time_s, file_hash, visibility, enrichment_status)
			VALUES ($1, $2, 'cycling', 'mountain', 'Test ride', $3, 600, 600, $4, 'public', 'complete')`, activity, user, start, "pages-"+activity)
		// The ranks stored with the efforts are those of an earlier version and wrong.
		exec(`INSERT INTO segment_efforts (id, segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, is_reverse,
				sport_type, sub_type, in_leaderboard, rank_overall, personal_rank, is_personal_best, is_segment_record)
			VALUES ($1, $2, $3, $4, $5, $6, $7, false, 'cycling', 'mountain', true, 77, 3, true, true)`,
			effort, segment, version, activity, user, start, elapsed)
		return activity, effort
	}
	fastRide, fast := rode(rider, 48)
	slowRide, slow := rode(rider, 50)
	rode(other, 47)

	router := riderPageRouter(h)
	get := func(viewer string, admin bool, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, riderPageRequest(t.Context(), viewer, admin, path))
		return rec
	}
	rows := func(path string) (rows []map[string]any) {
		t.Helper()
		rec := get(rider, false, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), `"rank_overall":77`) {
			t.Errorf("%s names a stored rank: %s", path, rec.Body)
		}
		if strings.HasSuffix(path, "/segments") {
			if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		var body struct {
			Efforts []map[string]any `json:"efforts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Efforts == nil {
			t.Fatalf("%s: %v: %s", path, err, rec.Body)
		}
		return body.Efforts
	}
	is := func(what string, row map[string]any, want map[string]any) {
		t.Helper()
		for field, value := range want {
			if got, ok := row[field]; ok != (value != nil) || ok && got != value {
				t.Errorf("%s: %s is %v, want %v", what, field, got, value)
			}
		}
	}

	efforts := rows("activities/" + slowRide + "/segments")
	if len(efforts) != 1 {
		t.Fatalf("efforts %v", efforts)
	}
	is("second best", efforts[0], map[string]any{
		"id": slow, "elapsed_time_s": 50.0, "personal_rank": 2.0, "is_personal_best": false, "own_best_time_s": 48.0,
		"rank_overall": nil, "participant_count": nil, "is_segment_record": false, "segment_hidden": nil,
		"leaderboard_sport_type": "cycling", "is_reverse": false,
	})
	if course, _ := efforts[0]["course"].(map[string]any); course["current"] != true || len(course) != 1 {
		t.Errorf("course %v", efforts[0]["course"])
	}
	compared := rows("activities/" + slowRide + "/segments/comparison")
	if len(compared) != 1 || len(compared[0]) != 3 {
		t.Fatalf("comparison %v", compared)
	}
	is("second best", compared[0], map[string]any{"effort_id": slow, "participant_count": 2.0, "best_time_s": 47.0, "place": nil})
	compared = rows("activities/" + fastRide + "/segments/comparison")
	if len(compared) != 1 || len(compared[0]) != 4 {
		t.Fatalf("comparison %v", compared)
	}
	is("best", compared[0], map[string]any{"effort_id": fast, "participant_count": 2.0, "best_time_s": 47.0, "place": 2.0})

	own := rows("segment-prs")
	if len(own) != 2 {
		t.Fatalf("own best times %v", own)
	}
	is("own best time", own[0], map[string]any{
		"id": fast, "personal_rank": 1.0, "is_personal_best": true, "own_best_time_s": 48.0, "rank_overall": nil,
		"participant_count": nil, "is_segment_record": false, "leaderboard_sport_type": "cycling", "is_reverse": false,
	})
	top := rows("segment-prs/global-top")
	if len(top) != 1 {
		t.Fatalf("top places %v", top)
	}
	// Both fields for the number of people name those of the ranking.
	is("top place", top[0], map[string]any{
		"id": fast, "rank_overall": 2.0, "participant_count": 2.0, "athlete_count": 2.0, "is_segment_record": false,
		"leaderboard_sport_type": "cycling", "is_reverse": false,
	})

	// For everybody else the activity does not exist here.
	for _, path := range []string{"/segments", "/segments/comparison"} {
		for _, admin := range []bool{false, true} {
			if rec := get(other, admin, "activities/"+fastRide+path); rec.Code != http.StatusNotFound {
				t.Errorf("%s of somebody else, admin %v: %d %s", path, admin, rec.Code, rec.Body)
			}
		}
		if rec := get(rider, false, "activities/"+uuid.NewString()+path); rec.Code != http.StatusNotFound {
			t.Errorf("%s of no activity: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// A failure while the times or the comparison are read is named as such, one
// before the activity is known to belong to the user is not.
func TestRiderPageReadErrors_DB(t *testing.T) {
	pool := testdb.Open(t)
	user := insertTestUser(t, pool)
	activity := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, title, started_at)
		VALUES ($1, $2, 'cycling', 'Test ride', '2026-05-14T09:30:00Z')`, activity, user); err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: &database.DB{}}
	h.DB.Pool, h.DB.Accounts = strict.Open(t, testdb.FailQueries("FROM segments s"))
	router := riderPageRouter(h)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for path, detail := range map[string]string{
		"segments":            "failed to get segment efforts",
		"segments/comparison": "failed to get segment comparison",
	} {
		for ctx, want := range map[context.Context]string{t.Context(): detail, canceled: "failed to load activity"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, riderPageRequest(ctx, user, false, "activities/"+activity+"/"+path))
			detailReadsProblem(t, rec, http.StatusInternalServerError, want)
		}
	}
}

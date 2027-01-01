package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type leaderboardRow map[string]any

func TestSegmentLeaderboardResponse_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	owner, fast, slow := insertTestUser(t, pool), insertTestUser(t, pool), insertTestUser(t, pool)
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
	rode := func(rider, visibility string, elapsed int) {
		t.Helper()
		activity := uuid.NewString()
		start = start.Add(time.Hour)
		exec(`INSERT INTO activities (id, user_id, sport_type, sub_type, title, started_at, moving_time_s, elapsed_time_s, file_hash, visibility, enrichment_status)
			VALUES ($1, $2, 'cycling', 'mountain', 'Test ride', $3, 600, 600, $4, $5, 'complete')`, activity, rider, start, "board-"+activity, visibility)
		exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, is_reverse, sport_type, sub_type, in_leaderboard, avg_heart_rate)
			VALUES ($1, $2, $3, $4, $5, $6, false, 'cycling', 'mountain', true, 150)`, segment, version, activity, rider, start, elapsed)
	}
	rode(fast, "private", 45)
	rode(fast, "public", 48)
	rode(slow, "public", 49)

	router := chi.NewRouter()
	router.Get("/api/v1/segments/{id}/leaderboard", h.GetSegmentLeaderboard)
	get := func(viewer, query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+segment+"/leaderboard?"+query, nil)
		req = req.WithContext(withUserAndAdmin(req.Context(), viewer, false))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	rows := func(viewer, query string) (rows []leaderboardRow) {
		t.Helper()
		rec := get(viewer, query)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}

	const board = "sport_type=cycling&is_reverse=false"
	t.Run("personal fields only on own rows", func(t *testing.T) {
		for viewer, want := range map[string]any{fast: 2.0, slow: nil, "": nil} {
			got := rows(viewer, board)
			if len(got) != 2 || got[0]["elapsed_time_s"] != 48.0 || got[0]["user_id"] != fast {
				t.Fatalf("rows %v", got)
			}
			for _, row := range got {
				if row["user_id"] != viewer && (row["personal_rank"] != nil || row["is_personal_best"] != false || row["avg_heart_rate"] != nil) {
					t.Errorf("personal fields of another person: %v", row)
				}
			}
			if got[0]["personal_rank"] != want {
				t.Errorf("personal rank %v, want %v", got[0]["personal_rank"], want)
			}
		}
	})
	t.Run("everyone sees the same places", func(t *testing.T) {
		for _, query := range []string{board, board + "&only_mine=true"} { // a guest has no own times to choose
			for i, row := range rows("", query) {
				if row["rank_overall"] != float64(i+1) || row["participant_count"] != 2.0 || row["local_date"] != "2026-05-14" || row["sub_type"] != "mountain" {
					t.Errorf("row %d: %v", i, row)
				}
			}
		}
		if own := rows(fast, board+"&only_mine=true"); len(own) != 2 || own[0]["rank_overall"] != nil || own[1]["rank_overall"] != 1.0 {
			t.Errorf("own times: %v", own)
		}
	})
	t.Run("filters", func(t *testing.T) {
		if got := rows(fast, board+"&from=2026-05-14&to=2026-05-14&sub_type=mountain&electric_mode=exclude_electric"); len(got) != 2 {
			t.Errorf("rows %v", got)
		}
		for _, query := range []string{"from=2026-05-15", "to=2026-05-13", "sub_type=generic", "sub_type=road"} {
			if rec := get(fast, board+"&"+query); rec.Code != http.StatusOK || rec.Body.String() != "[]\n" {
				t.Errorf("%s: %d %s", query, rec.Code, rec.Body)
			}
		}
		for _, query := range []string{
			"from=2026-02-30", "to=tomorrow", "from=2026-05-15&to=2026-05-14", "sub_type=no_such_subtype",
			"scope=equivalence_group&leaderboard_equivalence_group_id=unknown",
			"limit=0", "limit=1001", "limit=many", "sort=name", "order=up", "sort=date&only_mine=true",
		} {
			if rec := get(fast, board+"&"+query); rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s: %d %s", query, rec.Code, rec.Body)
			}
		}
	})
	t.Run("order", func(t *testing.T) {
		got := rows(fast, board+"&sort=time&order=desc&limit=1")
		if len(got) != 2 || got[0]["user_id"] != slow || got[1]["user_id"] != fast || got[0]["best_time_s"] != 48.0 {
			t.Errorf("rows %v", got)
		}
		for _, query := range []string{"sort=date", "sport_type=cycling&order=desc", "is_reverse=false&limit=5"} {
			if rec := get(fast, query); rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s: %d", query, rec.Code)
			}
		}
	})
	t.Run("own times", func(t *testing.T) {
		router.Get("/api/v1/segments/{id}/performances", h.GetSegmentPerformances)
		times := func(viewer, query string) (int, map[string]any) {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+segment+"/performances?"+query, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req.WithContext(withUserAndAdmin(req.Context(), viewer, false)))
			body := map[string]any{}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			return rec.Code, body
		}
		if _, got := times(slow, ""); got["count"] != 1.0 {
			t.Errorf("times of another person: %v", got)
		}
		exec(`UPDATE segment_efforts SET in_leaderboard = false WHERE user_id = $1 AND elapsed_time_s = 45`, fast)
		code, body := times(fast, "")
		if code != http.StatusOK || body["count"] != 2.0 || body["filterable"] != true {
			t.Fatalf("%d %v", code, body)
		}
		got := body["performances"].([]any)
		ranked, other := got[0].(map[string]any), got[1].(map[string]any)
		began, _ := ranked["traversal_started_at"].(string)
		if at, err := time.Parse(time.RFC3339, began); err == nil { // the server answers in its own time zone
			ranked["traversal_started_at"] = at.UTC().Format(time.RFC3339)
		}
		for field, want := range map[string]any{
			"elapsed_time_s": 48.0, "ranked": true, "own_rank": 1.0, "own_best_time_s": 48.0, "is_electric": false,
			"day": "2026-05-14", "traversal_started_at": "2026-05-14T11:30:00Z", "avg_heart_rate": 150.0, "avg_power_w": nil, "other_copies": nil,
		} {
			if ranked[field] != want {
				t.Errorf("%s = %v, want %v", field, ranked[field], want)
			}
		}
		if other["ranked"] != false || other["own_rank"] != nil || other["own_best_time_s"] != nil {
			t.Errorf("time without a rank: %v", other)
		}
		for query, want := range map[string]float64{"from=2026-05-14": 2, "from=2026-05-15": 0, "sub_type=generic": 0, "gear_id=none": 2, "gear_id=unknown": 0, "scope=sport_overall": 2} {
			if code, body := times(fast, query); code != http.StatusOK || body["count"] != want {
				t.Errorf("%s: %d %v", query, code, body)
			}
		}
		for query, want := range map[string]int{
			"from=2026-02-30": 422, "from=2026-05-15&to=2026-05-14": 422, "sub_type=no_such_subtype": 422, "electric_mode=maybe": 422,
			"scope=current_version": 422, "scope=equivalence_group": 422,
			"scope=equivalence_group&leaderboard_equivalence_group_id=" + uuid.NewString():          404,
			"scope=equivalence_group&leaderboard_equivalence_group_id=urn:uuid:" + uuid.NewString(): 404,
		} {
			if code, _ := times(fast, query); code != want {
				t.Errorf("%s: %d, want %d", query, code, want)
			}
		}
	})
}

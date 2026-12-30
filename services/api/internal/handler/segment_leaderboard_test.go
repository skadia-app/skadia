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
		for _, query := range []string{"from=2026-02-30", "to=tomorrow", "from=2026-05-15&to=2026-05-14", "sub_type=no_such_subtype"} {
			if rec := get(fast, board+"&"+query); rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s: %d %s", query, rec.Code, rec.Body)
			}
		}
	})
}

package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

func (s *lapTestServer) effortVersionNumber(t *testing.T, segmentID, activityID string) int {
	t.Helper()
	var version int
	if err := s.pool.QueryRow(t.Context(), `
		SELECT sv.version_number
		FROM segment_efforts se
		JOIN segment_versions sv ON sv.id = se.segment_version_id
		WHERE se.segment_id = $1 AND se.activity_id = $2 AND se.superseded_at IS NULL
		ORDER BY se.started_at
		LIMIT 1`, segmentID, activityID).Scan(&version); err != nil {
		t.Fatalf("load effort version for activity %s: %v", activityID, err)
	}
	return version
}

// Surface change from gravel to asphalt since a local calendar day closes
// the predecessor there, separates leaderboards, and recalculates only rides
// starting on or after that day (never rides that started before and crossed
// midnight). Someone who lost access keeps old efforts until recomputing.
func TestSegmentChangeDateRecalculationAndAccess_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.router.Get("/api/v1/segments/{id}", s.h.GetSegment)
	s.router.Get("/api/v1/segments/{id}/versions", s.h.GetSegmentVersions)

	ride := lapRide([][2]float64{{0, 0}, {400, 0}})
	const zone = "Europe/Berlin"
	loc, err := timezone.Load(zone)
	if err != nil {
		t.Fatal(err)
	}
	changeDay := fmt.Sprintf("%04d-10-15", time.Now().In(loc).Year()-1)
	boundary, err := timezone.DayStart(changeDay, zone)
	if err != nil {
		t.Fatal(err)
	}

	beforeID := s.rideAt(t, ride, boundary.Add(-2*time.Hour))
	// Starts 30 minutes before the boundary and finishes 30 minutes after it.
	// The ride crosses midnight, yet its start precedes the new version.
	midnightID := s.rideAt(t, ride, boundary.Add(-30*time.Minute))
	if _, err := s.pool.Exec(t.Context(), `UPDATE activities SET ended_at = $2 WHERE id = $1`, midnightID, boundary.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	atStartID := s.rideAt(t, ride, boundary)
	earlyMorningID := s.rideAt(t, ride, boundary.Add(10*time.Minute))
	afterID := s.rideAt(t, ride, boundary.Add(48*time.Hour))

	guest := *s
	guest.userID = insertTestUser(t, s.pool)
	guestAfterID := guest.rideAt(t, ride, boundary.Add(24*time.Hour))

	var seg struct {
		ID                 string  `json:"id"`
		RecalculationRunID *string `json:"recalculation_run_id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Gravel Climb","segment_type":"standard","bidirectional":true,
		"segment_type_meta":{"surface":"Schotter (grob)"},"allowed_predicates":`+cyclingOnly+`,"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &seg); err != nil {
		t.Fatal(err)
	}
	scope, err := s.h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: s.userID, CreatedBy: s.userID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guest.userID, Permission: "view"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/segments/" + seg.ID
	s.request(t, http.MethodPut, path, s.userID,
		withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, `{"visibility":"shared","access_scope_id":"`+scope.ID+`"}`), http.StatusOK)

	s.recalculate(t, seg.ID)
	guest.recalculate(t, seg.ID)

	// Guest loses access before the change.
	if err := s.h.DB.RevokeObjectAccessGrants(t.Context(), scope.ID, s.userID, []string{scope.Grants[0].ID}); err != nil {
		t.Fatal(err)
	}

	body := withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
		`{"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":false,"note":"  Freshly paved  "}}`,
		changeDay, zone,
	))
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID, body, http.StatusOK), &seg); err != nil {
		t.Fatal(err)
	}
	if seg.RecalculationRunID == nil {
		t.Fatal("PUT with changed_since did not return recalculation_run_id")
	}

	// Verify the run queued only rides starting at or after the boundary.
	var queued []string
	if err := s.pool.QueryRow(t.Context(), `
		SELECT COALESCE(array_agg(activity_id::text ORDER BY activity_id), '{}')
		FROM segment_recalculation_run_activities
		WHERE run_id = $1`, *seg.RecalculationRunID).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	for _, excluded := range []string{beforeID, midnightID, guestAfterID} {
		for _, id := range queued {
			if id == excluded {
				t.Errorf("activity %s should not be queued in run %s", excluded, *seg.RecalculationRunID)
			}
		}
	}
	if len(queued) != 3 {
		t.Fatalf("queued activities = %v, want start (%s), earlyMorning (%s) and after (%s)", queued, atStartID, earlyMorningID, afterID)
	}

	s.h.processSegmentRecalculationRuns(t.Context())

	if got := s.effortVersionNumber(t, seg.ID, beforeID); got != 1 {
		t.Errorf("before ride version = %d, want 1", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, midnightID); got != 1 {
		t.Errorf("midnight-crossing ride version = %d, want 1", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, atStartID); got != 2 {
		t.Errorf("ride starting at boundary = version %d, want 2", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, earlyMorningID); got != 2 {
		t.Errorf("early-morning ride version = %d, want 2", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, afterID); got != 2 {
		t.Errorf("after ride version = %d, want 2", got)
	}
	// Guest regains access: old effort stays on v1 until guest recomputes.
	regainScope, err := s.h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: s.userID, CreatedBy: s.userID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guest.userID, Permission: "view"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.request(t, http.MethodPut, path, s.userID,
		withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, `{"visibility":"shared","access_scope_id":"`+regainScope.ID+`"}`), http.StatusOK)
	if got := s.effortVersionNumber(t, seg.ID, guestAfterID); got != 1 {
		t.Errorf("regained-access guest ride before manual recompute = v%d, want v1", got)
	}
	guest.recalculate(t, seg.ID)
	if got := s.effortVersionNumber(t, seg.ID, guestAfterID); got != 2 {
		t.Errorf("regained-access guest ride after manual recompute = v%d, want v2", got)
	}

	// Verify v1/v2 boundary, surfaces, trimmed note, separate leaderboard groups, and note privacy.
	var v1Until, v2From time.Time
	var v1Meta, v2Meta string
	var v2Note *string
	var groupCount int
	if err := s.pool.QueryRow(t.Context(), `
		SELECT v1.valid_until_at, v2.valid_from_at, v1.segment_type_meta::text, v2.segment_type_meta::text, v2.change_note,
		       (SELECT COUNT(DISTINCT gv.group_id)
		        FROM segment_leaderboard_equivalence_group_versions gv
		        JOIN segment_versions sv ON sv.id = gv.segment_version_id
		        WHERE sv.segment_id = $1 AND gv.leaderboard_surface = 'default' AND gv.retired_at IS NULL)
		FROM segment_versions v1
		JOIN segment_versions v2 ON v2.segment_id = v1.segment_id
		WHERE v1.segment_id = $1 AND v1.version_number = 1 AND v2.version_number = 2`, seg.ID).Scan(
		&v1Until, &v2From, &v1Meta, &v2Meta, &v2Note, &groupCount,
	); err != nil {
		t.Fatal(err)
	}
	if !v1Until.Equal(boundary) || !v2From.Equal(boundary) {
		t.Errorf("v1Until=%s v2From=%s, want %s", v1Until, v2From, boundary)
	}
	if !strings.Contains(v1Meta, "Schotter") || !strings.Contains(v2Meta, "Asphalt") {
		t.Errorf("v1Meta=%s v2Meta=%s, want Schotter and Asphalt", v1Meta, v2Meta)
	}
	if v2Note == nil || *v2Note != "Freshly paved" {
		t.Errorf("v2 change_note = %v, want %q", v2Note, "Freshly paved")
	}
	if groupCount != 2 {
		t.Errorf("active leaderboard groups = %d, want 2", groupCount)
	}
	// Note must not leak to guest on segment detail or versions endpoints.
	for _, suffix := range []string{"", "/versions"} {
		resp := string(s.request(t, http.MethodGet, path+suffix, guest.userID, "", http.StatusOK))
		if strings.Contains(resp, "Freshly paved") || strings.Contains(resp, `"state":`) {
			t.Errorf("GET %s leaked change_note to guest: %s", suffix, resp)
		}
	}
}

// (HTTP), comparable flag & defaults, note limits, timezone
// validation, date boundaries, read-only timelines, empty-to-value & rename.
func TestSegmentChangeDateValidationAndDefaults_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.router.Get("/api/v1/segments/{id}", s.h.GetSegment)

	var seg struct {
		ID                 string  `json:"id"`
		RecalculationRunID *string `json:"recalculation_run_id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Bounds","segment_type":"standard","bidirectional":true,
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &seg); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/segments/" + seg.ID

	// pure rename needs no state and ignores a stale state.
	s.request(t, http.MethodPut, path, s.userID, `{"name":"Renamed","state":"stale-ignored"}`, http.StatusOK)
	var vCount int
	if err := s.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM segment_versions WHERE segment_id = $1`, seg.ID).Scan(&vCount); err != nil || vCount != 1 {
		t.Fatalf("version count after rename = %d (%v), want 1", vCount, err)
	}

	// empty -> Asphalt without version_change corrects without asking (requires state).
	s.request(t, http.MethodPut, path, s.userID, `{"segment_type_meta":{"surface":"Asphalt"}}`, http.StatusUnprocessableEntity)
	var filled struct {
		RecalculationRunID *string `json:"recalculation_run_id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID,
		withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, `{"segment_type_meta":{"surface":"Asphalt"}}`), http.StatusOK), &filled); err != nil {
		t.Fatal(err)
	}
	if filled.RecalculationRunID != nil {
		t.Errorf("empty->Asphalt correction unexpectedly created run %s", *filled.RecalculationRunID)
	}

	// question defaults — rule-only => comparable_default=true; way or way+rules => false.
	ask := func(body string, wantComparable bool) {
		t.Helper()
		var q struct {
			Code                      string     `json:"code"`
			State                     string     `json:"state"`
			ComparableDefault         bool       `json:"comparable_default"`
			CurrentVersionValidFromAt *time.Time `json:"current_version_valid_from_at"`
		}
		state := segmentStateForTest(t, s.h, seg.ID, s.userID)
		if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, body), http.StatusConflict), &q); err != nil {
			t.Fatal(err)
		}
		if q.Code != "segment_change_kind_required" || q.State != state || q.ComparableDefault != wantComparable || q.CurrentVersionValidFromAt != nil {
			t.Errorf("%s: got %+v, want comparable_default=%t state=%s valid_from=nil", body, q, wantComparable, state)
		}
	}
	ask(`{"bidirectional":false}`, true)
	ask(`{"segment_type_meta":{"surface":"Naturweg"}}`, false)
	ask(`{"bidirectional":false,"segment_type_meta":{"surface":"Naturweg"}}`, false)

	// Validation errors: missing comparable, deprecated new_version, note > 500 runes, invalid date/zone.
	today := time.Now().UTC().Format(time.DateOnly)
	longNote := strings.Repeat("ä", 501)
	okNote := strings.Repeat("ä", 500)
	for name, vc := range map[string]string{
		"deprecated new_version": `{"kind":"new_version"}`,
		"missing comparable":     fmt.Sprintf(`{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC"}`, today),
		"note too long":          fmt.Sprintf(`{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false,"note":%q}`, today, longNote),
		"feb 30":                 `{"kind":"changed_since","valid_from_day":"2026-02-30","time_zone":"Europe/Berlin","comparable":false}`,
		"time part":              fmt.Sprintf(`{"kind":"changed_since","valid_from_day":"%sT00:00:00Z","time_zone":"UTC","comparable":false}`, today),
		"unknown zone":           fmt.Sprintf(`{"kind":"changed_since","valid_from_day":%q,"time_zone":"Mars/Base","comparable":false}`, today),
		"disallowed Local zone":  fmt.Sprintf(`{"kind":"changed_since","valid_from_day":%q,"time_zone":"Local","comparable":false}`, today),
	} {
		t.Run("422 "+name, func(t *testing.T) {
			body := withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, `{"version_change":`+vc+`}`)
			s.request(t, http.MethodPut, path, s.userID, body, http.StatusUnprocessableEntity)
		})
	}

	// tomorrow => 422 segment_version_start_invalid reason=future.
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly)
	var startProblem struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID,
		withSegmentStateJSON(t, s.h, seg.ID, s.userID, false,
			fmt.Sprintf(`{"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}}`, tomorrow)),
		http.StatusUnprocessableEntity), &startProblem); err != nil {
		t.Fatal(err)
	}
	if startProblem.Code != "segment_version_start_invalid" || startProblem.Reason != "future" {
		t.Errorf("tomorrow problem = %+v, want segment_version_start_invalid/future", startProblem)
	}

	// first version without start allows a past day; comparable=true shares group; 500-rune note accepted.
	pastDay := time.Now().UTC().AddDate(0, 0, -20).Format(time.DateOnly)
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID,
		withSegmentStateJSON(t, s.h, seg.ID, s.userID, false,
			fmt.Sprintf(`{"segment_type_meta":{"surface":"Naturweg"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":true,"note":%q}}`, pastDay, okNote)),
		http.StatusOK), &seg); err != nil {
		t.Fatal(err)
	}
	if seg.RecalculationRunID == nil {
		t.Error("expected recalculation_run_id for comparable changed_since")
	}
	var groupsAfterComparable int
	if err := s.pool.QueryRow(t.Context(), `
		SELECT COUNT(DISTINCT gv.group_id)
		FROM segment_leaderboard_equivalence_group_versions gv
		JOIN segment_versions sv ON sv.id = gv.segment_version_id
		WHERE sv.segment_id = $1 AND gv.leaderboard_surface = 'default' AND gv.retired_at IS NULL`, seg.ID).Scan(&groupsAfterComparable); err != nil {
		t.Fatal(err)
	}
	if groupsAfterComparable != 1 {
		t.Errorf("comparable=true produced %d active groups, want 1", groupsAfterComparable)
	}

	// day before or equal to current version's start => 422 not_after_previous.
	for _, day := range []string{
		time.Now().UTC().AddDate(0, 0, -25).Format(time.DateOnly),
		pastDay,
	} {
		startProblem = struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}{}
		if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID,
			withSegmentStateJSON(t, s.h, seg.ID, s.userID, false,
				fmt.Sprintf(`{"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}}`, day)),
			http.StatusUnprocessableEntity), &startProblem); err != nil {
			t.Fatal(err)
		}
		if startProblem.Code != "segment_version_start_invalid" || startProblem.Reason != "not_after_previous" {
			t.Errorf("day %s problem = %+v, want not_after_previous", day, startProblem)
		}
	}

	// "Der Weg hat sich verändert" with empty->value detail adds a new version with separate group and whitespace note becomes NULL.
	laterDay := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
	s.request(t, http.MethodPut, path, s.userID,
		withSegmentStateJSON(t, s.h, seg.ID, s.userID, false,
			fmt.Sprintf(`{"segment_type_meta":{"surface":"Naturweg","mtb_scale":"S2"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false,"note":"   "}}`, laterDay)),
		http.StatusOK)
	var v3Note *string
	if err := s.pool.QueryRow(t.Context(), `SELECT change_note FROM segment_versions WHERE segment_id = $1 AND version_number = 3`, seg.ID).Scan(&v3Note); err != nil {
		t.Fatal(err)
	}
	if v3Note != nil {
		t.Errorf("whitespace-only note stored as %q, want NULL", *v3Note)
	}
}

func TestSegmentChangeDateEarliestDay_DB(t *testing.T) {
	s := newLapTestServer(t)
	id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
	path := "/api/v1/segments/" + id
	save := func(day string, status int) {
		t.Helper()
		body := fmt.Sprintf(`{"name":"From %s","version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"Europe/Berlin","comparable":false}}`, day, day)
		s.request(t, http.MethodPut, path, s.userID, withSegmentStateJSON(t, s.h, id, s.userID, false, body), status)
	}
	for _, day := range []string{"0026-10-15", "1899-12-31"} {
		save(day, http.StatusUnprocessableEntity)
	}
	var versions, runs int
	var name string
	check := func(wantVersions, wantRuns int) {
		t.Helper()
		if err := s.pool.QueryRow(t.Context(), `
			SELECT name, (SELECT count(*) FROM segment_versions WHERE segment_id = $1),
			       (SELECT count(*) FROM segment_recalculation_runs WHERE segment_id = $1)
			FROM segments WHERE id = $1`, id).Scan(&name, &versions, &runs); err != nil {
			t.Fatal(err)
		}
		if versions != wantVersions || runs != wantRuns {
			t.Fatalf("versions=%d runs=%d, want %d and %d", versions, runs, wantVersions, wantRuns)
		}
	}
	check(1, 0)
	if strings.HasPrefix(name, "From ") {
		t.Fatalf("stored rejected name %q", name)
	}
	save("1900-01-01", http.StatusOK)
	for _, day := range []string{"0026-10-15", "1899-12-31", "1900-01-01"} {
		save(day, http.StatusUnprocessableEntity)
	}
	check(2, 1)
	if name != "From 1900-01-01" {
		t.Fatalf("unexpected name %q", name)
	}
}

// Interleaved/concurrent updates with stale state return 409
// segment_changed without storing even the name, and replays create only one
// version and one recalculation run.
func TestSegmentChangeDateConflictsAndReplay_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	owner := insertTestUser(t, pool)
	guest := insertTestUser(t, pool)
	scope, err := h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: owner, CreatedBy: owner, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guest, Permission: "view"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	r.Get("/api/v1/segments/{id}", h.GetSegment)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)

	// question open in window 1 while window 2 changes surface, a version start, or visibility.
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, id string)
	}{
		{"surface changed", func(t *testing.T, id string) {
			rec := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id,
				withSegmentStateJSON(t, h, id, owner, false, `{"segment_type_meta":{"surface":"Naturweg"},"version_change":{"kind":"correction"}}`), owner)
			if rec.Code != http.StatusOK {
				t.Fatalf("window 2 surface: %d %s", rec.Code, rec.Body)
			}
		}},
		{"version start changed", func(t *testing.T, id string) {
			if _, err := pool.Exec(t.Context(), `UPDATE segment_versions SET valid_from_at = NOW() - interval '3 days' WHERE segment_id = $1`, id); err != nil {
				t.Fatal(err)
			}
		}},
		{"visibility changed", func(t *testing.T, id string) {
			rec := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id,
				withSegmentStateJSON(t, h, id, owner, false, `{"visibility":"shared","access_scope_id":"`+scope.ID+`"}`), owner)
			if rec.Code != http.StatusOK {
				t.Fatalf("window 2 visibility: %d %s", rec.Code, rec.Body)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := insertTestSegment(t, pool, owner, TestSegmentOpts{})
			if _, err := pool.Exec(t.Context(), `UPDATE segments SET name = 'Original', visibility = 'private', segment_type_meta = '{"surface":"Schotter (grob)"}' WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			state1 := segmentStateForTest(t, h, id, owner)
			// Window 1 gets the question.
			rec := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id,
				`{"state":"`+state1+`","name":"Window 1 Name","segment_type_meta":{"surface":"Asphalt"}}`, owner)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "segment_change_kind_required") {
				t.Fatalf("window 1 question: %d %s", rec.Code, rec.Body)
			}
			// Window 2 mutates the segment.
			tc.mutate(t, id)
			// Window 1 answers with stale state (with and without privacy_zone_confirmed).
			for _, extra := range []string{"", `,"privacy_zone_confirmed":true`} {
				answer := `{"state":"` + state1 + `","name":"Window 1 Name","segment_type_meta":{"surface":"Asphalt"},"version_change":` + changedSinceJSON(0, false) + extra + `}`
				rec = performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id, answer, owner)
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "segment_changed") {
					t.Fatalf("window 1 answer (%s): %d %s, want 409 segment_changed", extra, rec.Code, rec.Body)
				}
			}
			var storedName string
			if err := pool.QueryRow(t.Context(), `SELECT name FROM segments WHERE id = $1`, id).Scan(&storedName); err != nil {
				t.Fatal(err)
			}
			if storedName != "Original" {
				t.Errorf("stored name = %q, want %q (nothing stored on 409)", storedName, "Original")
			}
		})
	}

	checkSingleChange := func(t *testing.T, id string) {
		t.Helper()
		var versions, runs int
		var contiguous bool
		if err := pool.QueryRow(t.Context(), `
			SELECT count(*), max(valid_until_at) = max(valid_from_at) AND count(valid_until_at) = 1,
			       (SELECT count(*) FROM segment_recalculation_runs WHERE segment_id = $1)
			FROM segment_versions WHERE segment_id = $1`, id).Scan(&versions, &contiguous, &runs); err != nil {
			t.Fatal(err)
		}
		if versions != 2 || !contiguous || runs != 1 {
			t.Errorf("versions=%d contiguous=%t runs=%d, want two adjacent versions and one run", versions, contiguous, runs)
		}
	}

	// concurrent lock contention: two PUTs queued behind row lock with the same state.
	t.Run("concurrent lock", func(t *testing.T) {
		id := insertTestSegment(t, pool, owner, TestSegmentOpts{})
		state := segmentStateForTest(t, h, id, owner)
		holder, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background()) //nolint:errcheck
		if _, err := holder.Exec(t.Context(), `SELECT 1 FROM segments WHERE id = $1 FOR UPDATE`, id); err != nil {
			t.Fatal(err)
		}
		body1 := `{"state":"` + state + `","segment_type_meta":{"surface":"Asphalt"},"version_change":` + changedSinceJSON(2, false) + `}`
		body2 := `{"state":"` + state + `","segment_type_meta":{"surface":"Naturweg"},"version_change":` + changedSinceJSON(1, false) + `}`
		res1, res2 := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
		go func() { res1 <- performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id, body1, owner) }()
		pid := waitForBlocked(t, pool, holder.Conn().PgConn().PID())
		go func() { res2 <- performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id, body2, owner) }()
		waitForBlocked(t, pool, pid)
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		a, b := <-res1, <-res2
		if a.Code != http.StatusOK || b.Code != http.StatusConflict || !strings.Contains(b.Body.String(), "segment_changed") {
			t.Errorf("concurrent writers = %d and %d (%s), want 200 and 409 segment_changed", a.Code, b.Code, b.Body)
		}
		checkSingleChange(t, id)
	})

	// lost response replay & same surface with different day => 409, one version, one run.
	t.Run("replay and same surface different day", func(t *testing.T) {
		id := insertTestSegment(t, pool, owner, TestSegmentOpts{})
		state := segmentStateForTest(t, h, id, owner)
		firstBody := `{"state":"` + state + `","segment_type_meta":{"surface":"Asphalt"},"version_change":` + changedSinceJSON(5, false) + `}`
		rec1 := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id, firstBody, owner)
		if rec1.Code != http.StatusOK {
			t.Fatalf("first save: %d %s", rec1.Code, rec1.Body)
		}
		// Exact replay after lost response.
		rec2 := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id, firstBody, owner)
		if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), "segment_changed") {
			t.Fatalf("replay: %d %s, want 409 segment_changed", rec2.Code, rec2.Body)
		}
		// Another window saves same surface with a different day and old state.
		otherDayBody := `{"state":"` + state + `","segment_type_meta":{"surface":"Asphalt"},"version_change":` + changedSinceJSON(2, false) + `}`
		rec3 := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id, otherDayBody, owner)
		if rec3.Code != http.StatusConflict || !strings.Contains(rec3.Body.String(), "segment_changed") {
			t.Fatalf("same surface other day: %d %s, want 409 segment_changed", rec3.Code, rec3.Body)
		}
		checkSingleChange(t, id)
	})

	// The other window changes the type. The stale detail does not fit it, so it
	// must not vanish behind a successful answer. A name can still be saved.
	t.Run("stale detail that the new type drops", func(t *testing.T) {
		id := insertTestSegment(t, pool, owner, TestSegmentOpts{})
		put := func(body string) *httptest.ResponseRecorder {
			return performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+id, body, owner)
		}
		state := segmentStateForTest(t, h, id, owner)
		if rec := put(`{"state":"` + state + `","segment_type":"wintersport","allowed_predicates":null,"version_change":{"kind":"correction"}}`); rec.Code != http.StatusOK {
			t.Fatalf("other window: %d %s", rec.Code, rec.Body)
		}
		rec := put(`{"state":"` + state + `","name":"Stale name","segment_type_meta":{"surface":"Asphalt"}}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "segment_changed") {
			t.Fatalf("stale detail: %d %s, want 409 segment_changed", rec.Code, rec.Body)
		}
		if rec := put(`{"state":"` + state + `","name":"New name"}`); rec.Code != http.StatusOK {
			t.Fatalf("name only: %d %s", rec.Code, rec.Body)
		}
	})
}

// Two editors fill different empty fields. The stale replacement must fail
// so the owner can reload and save both details together.
func TestSegmentChangeDateNoQuestionConflictAndAdmin_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	owner := insertTestUser(t, pool)
	admin := insertTestUser(t, pool)
	r := chi.NewRouter()
	r.Get("/api/v1/segments/{id}", h.GetSegment)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)

	putAs := func(userID string, isAdmin bool, id, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/segments/"+id, strings.NewReader(body))
		req = req.WithContext(withUserAndAdmin(req.Context(), userID, isAdmin))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct {
		name      string
		secondID  string
		secondAdm bool
	}{
		{"two owner windows", owner, false},
		{"owner and admin", admin, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := insertTestSegment(t, pool, owner, TestSegmentOpts{SegmentType: "trail"})
			if _, err := pool.Exec(t.Context(), `UPDATE segments SET visibility = 'public' WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			state1 := segmentStateForTest(t, h, id, owner)

			// Second window (owner or admin) fills mtb_scale without a question.
			if rec := putAs(tc.secondID, tc.secondAdm, id, `{"state":"`+state1+`","segment_type_meta":{"mtb_scale":"S2"}}`); rec.Code != http.StatusOK {
				t.Fatalf("second window mtb_scale: %d %s", rec.Code, rec.Body)
			}

			// First window sends surface with stale state1 (and without mtb_scale).
			// Without the state check this would have wiped mtb_scale="S2".
			rec := putAs(owner, false, id, `{"state":"`+state1+`","segment_type_meta":{"surface":"Asphalt"}}`)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "segment_changed") {
				t.Fatalf("first window stale state = %d %s, want 409 segment_changed", rec.Code, rec.Body)
			}

			// Verify mtb_scale survived intact.
			var meta map[string]any
			var rawMeta []byte
			if err := pool.QueryRow(t.Context(), `SELECT segment_type_meta FROM segments WHERE id = $1`, id).Scan(&rawMeta); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(rawMeta, &meta); err != nil || meta["mtb_scale"] != "S2" || meta["surface"] != nil {
				t.Fatalf("meta after 409 = %s, want only mtb_scale=S2", rawMeta)
			}

			// First window reloads fresh state, keeps its own surface edit alongside mtb_scale, and saves.
			state2 := segmentStateForTest(t, h, id, owner)
			if rec := putAs(owner, false, id, `{"state":"`+state2+`","segment_type_meta":{"mtb_scale":"S2","surface":"Asphalt"}}`); rec.Code != http.StatusOK {
				t.Fatalf("merged save = %d %s", rec.Code, rec.Body)
			}
			if err := pool.QueryRow(t.Context(), `SELECT segment_type_meta FROM segments WHERE id = $1`, id).Scan(&rawMeta); err != nil {
				t.Fatal(err)
			}
			meta = nil
			if err := json.Unmarshal(rawMeta, &meta); err != nil || meta["mtb_scale"] != "S2" || meta["surface"] != "Asphalt" {
				t.Fatalf("merged meta = %s, want both mtb_scale=S2 and surface=Asphalt", rawMeta)
			}
		})
	}
}

// Shared segment recalculates guest rides on changed_since; widening
// visibility inside a privacy zone asks for confirmation and rejects stale
// state if the segment changed before confirmation.
func TestSegmentChangeDateSharedAudienceAndPrivacyZone_DB(t *testing.T) {
	s := newLapTestServer(t)
	ride := lapRide([][2]float64{{0, 0}, {400, 0}})
	boundaryDay := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
	boundary, err := timezone.DayStart(boundaryDay, "UTC")
	if err != nil {
		t.Fatal(err)
	}

	guest := *s
	guest.userID = insertTestUser(t, s.pool)
	guestBefore := guest.rideAt(t, ride, boundary.Add(-24*time.Hour))
	guestAfter := guest.rideAt(t, ride, boundary.Add(24*time.Hour))

	var seg struct {
		ID                 string  `json:"id"`
		RecalculationRunID *string `json:"recalculation_run_id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Shared Trail","segment_type":"standard","bidirectional":true,
		"visibility":"private","segment_type_meta":{"surface":"Schotter (grob)"},"allowed_predicates":`+cyclingOnly+`,
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &seg); err != nil {
		t.Fatal(err)
	}
	insertActivePrivacyZone(t, s.pool, s.userID, "POINT(0.0018 0)", 250)
	scope, err := s.h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: s.userID, CreatedBy: s.userID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guest.userID, Permission: "view"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/segments/" + seg.ID

	// Share + change surface from boundaryDay while inside a privacy zone => 409 zone confirmation.
	state := segmentStateForTest(t, s.h, seg.ID, s.userID)
	reqBody := fmt.Sprintf(
		`{"state":%q,"visibility":"shared","access_scope_id":%q,"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}}`,
		state, scope.ID, boundaryDay,
	)
	zoneResp := string(s.request(t, http.MethodPut, path, s.userID, reqBody, http.StatusConflict))
	if !strings.Contains(zoneResp, "segment_publish_privacy_confirmation_required") {
		t.Fatalf("expected privacy zone confirmation, got %s", zoneResp)
	}

	// Confirm with a stale state after another change => 409 segment_changed.
	s.request(t, http.MethodPut, path, s.userID,
		withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, `{"segment_type_meta":{"surface":"Schotter (grob)","mtb_scale":"S1"}}`), http.StatusOK)
	staleConfirmed := strings.TrimSuffix(reqBody, "}") + `,"privacy_zone_confirmed":true}`
	staleResp := string(s.request(t, http.MethodPut, path, s.userID, staleConfirmed, http.StatusConflict))
	if !strings.Contains(staleResp, "segment_changed") {
		t.Fatalf("stale zone confirmation = %s, want segment_changed", staleResp)
	}

	// Re-send with fresh state and confirm => succeeds, shares, creates v2, and queues guest's post-boundary ride.
	freshState := segmentStateForTest(t, s.h, seg.ID, s.userID)
	confirmedBody := fmt.Sprintf(
		`{"state":%q,"visibility":"shared","access_scope_id":%q,"segment_type_meta":{"surface":"Asphalt","mtb_scale":"S1"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false},"privacy_zone_confirmed":true}`,
		freshState, scope.ID, boundaryDay,
	)
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID, confirmedBody, http.StatusOK), &seg); err != nil {
		t.Fatal(err)
	}
	if seg.RecalculationRunID == nil {
		t.Fatal("expected recalculation_run_id after confirmed share + changed_since")
	}
	s.h.processSegmentRecalculationRuns(t.Context())
	if got := s.effortVersionNumber(t, seg.ID, guestAfter); got != 2 {
		t.Errorf("guest ride after boundary = v%d, want v2", got)
	}
	// Guest's ride before the boundary was not touched by the v2 run; matching it puts it on v1.
	guest.recalculate(t, seg.ID)
	if got := s.effortVersionNumber(t, seg.ID, guestBefore); got != 1 {
		t.Errorf("guest ride before boundary = v%d, want v1", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, guestAfter); got != 2 {
		t.Errorf("guest ride after boundary = v%d, want v2", got)
	}

	// Publishing a private segment in a zone after changing surface asks for zone confirmation as before.
	var pubSeg struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Publish Zone","segment_type":"standard","bidirectional":true,
		"visibility":"private","segment_type_meta":{"surface":"Schotter (grob)"},"allowed_predicates":`+cyclingOnly+`,
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &pubSeg); err != nil {
		t.Fatal(err)
	}
	pubState := segmentStateForTest(t, s.h, pubSeg.ID, s.userID)
	s.request(t, http.MethodPut, "/api/v1/segments/"+pubSeg.ID, s.userID, fmt.Sprintf(
		`{"state":%q,"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}}`,
		pubState, boundaryDay,
	), http.StatusOK)
	if _, _, err := s.h.DB.PublishSegmentAndSeedRecalculationRun(t.Context(), seg.ID, s.userID, false, "shared-zone-unconfirmed", false, nil); err != database.ErrPrivacyZoneConfirmationRequired {
		t.Fatalf("publish shared segment in zone: %v, want confirmation", err)
	}
	if ok, _, err := s.h.DB.PublishSegmentAndSeedRecalculationRun(t.Context(), seg.ID, s.userID, false, "shared-zone-confirmed", true, nil); err != nil || !ok {
		t.Fatalf("publish shared segment after confirmation: %v", err)
	}
	if _, _, err := s.h.DB.PublishSegmentAndSeedRecalculationRun(t.Context(), pubSeg.ID, s.userID, false, "pub-zone-unconfirmed", false, nil); err != database.ErrPrivacyZoneConfirmationRequired {
		t.Fatalf("publish in zone without confirmation: %v, want ErrPrivacyZoneConfirmationRequired", err)
	}
	if ok, runID, err := s.h.DB.PublishSegmentAndSeedRecalculationRun(t.Context(), pubSeg.ID, s.userID, false, "pub-zone-confirmed", true, nil); err != nil || !ok || runID == "" {
		t.Fatalf("publish in zone confirmed: ok=%t run=%q err=%v", ok, runID, err)
	}
}

func TestSegmentUpdateStateOrder_DB(t *testing.T) {
	s := newLapTestServer(t)
	id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
	path := "/api/v1/segments/" + id
	other := insertTestUser(t, s.pool)
	if _, err := s.pool.Exec(t.Context(), "UPDATE segments SET visibility='private' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	invalid := `{"state":"stale","version_change":{"kind":"changed_since"},"elevation_kind":"variable"}`
	s.request(t, http.MethodPut, path, other, invalid, http.StatusNotFound)
	s.requestAs(t, http.MethodPut, path, other, true, invalid, http.StatusForbidden)
	s.request(t, http.MethodPut, path, s.userID, `{"version_change":{"kind":"correction"}}`, http.StatusUnprocessableEntity)
	for _, field := range []string{`"climb_type":"bergauf"`, `"visibility":"shared"`, `"bidirectional":false`, `"segment_type_meta":{"surface":"Asphalt"}`} {
		s.request(t, http.MethodPut, path, s.userID, "{"+field+"}", http.StatusUnprocessableEntity)
	}
	for _, body := range []string{invalid, `{"state":"stale","visibility":"public"}`, `{"state":"stale","segment_type":"lap"}`, `{"state":"stale","version_change":{"kind":"correction"}}`} {
		got := s.request(t, http.MethodPut, path, s.userID, body, http.StatusConflict)
		if !strings.Contains(string(got), `"segment_changed"`) {
			t.Errorf("wrong conflict: %s", got)
		}
	}
	if _, err := s.pool.Exec(t.Context(), "UPDATE segment_versions SET valid_until_at=NOW()-interval '1 hour' WHERE segment_id=$1", id); err != nil {
		t.Fatal(err)
	}
	body := withSegmentStateJSON(t, s.h, id, s.userID, false, `{"version_change":`+changedSinceJSON(0, false)+`}`)
	got := s.request(t, http.MethodPut, path, s.userID, body, http.StatusUnprocessableEntity)
	if !strings.Contains(string(got), `"segment_versions_read_only"`) {
		t.Errorf("missing active version: %s", got)
	}
}

package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

func (s *lapTestServer) mountVersionPatchRoutes() {
	s.router.Get("/api/v1/segments/{id}", s.h.GetSegment)
	s.router.Get("/api/v1/segments/{id}/versions", s.h.GetSegmentVersions)
	s.router.Patch("/api/v1/segments/{id}/versions/{version}", s.h.PatchSegmentVersion)
	s.router.Post("/api/v1/segments/{id}/reverse", s.h.ReverseSegment)
}

func (s *lapTestServer) effortCountForActivity(t *testing.T, segmentID, activityID string) int {
	t.Helper()
	var count int
	if err := s.pool.QueryRow(t.Context(), `
		SELECT COUNT(*)
		FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND superseded_at IS NULL`, segmentID, activityID).Scan(&count); err != nil {
		t.Fatalf("count active efforts: %v", err)
	}
	return count
}

func (s *lapTestServer) revisionCount(t *testing.T, segmentID string) int {
	t.Helper()
	var count int
	if err := s.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM segment_version_revisions WHERE segment_id = $1`, segmentID).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	return count
}

func (s *lapTestServer) fetchVersionsBody(t *testing.T, segmentID, userID string, isAdmin bool) model.SegmentVersions {
	t.Helper()
	raw := s.requestAs(t, http.MethodGet, "/api/v1/segments/"+segmentID+"/versions", userID, isAdmin, "", http.StatusOK)
	var out model.SegmentVersions
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode versions: %v (%s)", err, raw)
	}
	return out
}

// Tests moving a version start earlier/later, closing a gap (including
// across it), shortening the first version so earlier rides lose their efforts,
// boundary rejections, note-only edits, and unchanged instants in another zone.
func TestPatchSegmentVersionStartAndNote_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionPatchRoutes()

	ride := lapRide([][2]float64{{0, 0}, {400, 0}})
	const zone = "Europe/Berlin"
	loc, err := timezone.Load(zone)
	if err != nil {
		t.Fatal(err)
	}
	year := time.Now().In(loc).Year() - 1
	dayAt := func(day string) time.Time {
		t.Helper()
		ts, err := timezone.DayStart(day, zone)
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	dOct01 := fmt.Sprintf("%04d-10-01", year)
	dOct05 := fmt.Sprintf("%04d-10-05", year)
	dOct10 := fmt.Sprintf("%04d-10-10", year)
	dOct15 := fmt.Sprintf("%04d-10-15", year)
	dOct20 := fmt.Sprintf("%04d-10-20", year)
	dOct25 := fmt.Sprintf("%04d-10-25", year)
	dOct30 := fmt.Sprintf("%04d-10-30", year)

	rOct03 := s.rideAt(t, ride, dayAt(dOct01).Add(48*time.Hour))
	rOct07 := s.rideAt(t, ride, dayAt(dOct05).Add(48*time.Hour))
	rOct12 := s.rideAt(t, ride, dayAt(dOct10).Add(48*time.Hour))
	rOct17 := s.rideAt(t, ride, dayAt(dOct15).Add(48*time.Hour))
	rOct22 := s.rideAt(t, ride, dayAt(dOct20).Add(48*time.Hour))
	rOct27 := s.rideAt(t, ride, dayAt(dOct25).Add(48*time.Hour))

	var seg struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Version Start Climb","segment_type":"trail","bidirectional":true,
		"segment_type_meta":{"surface":"Schotter (grob)"},"allowed_predicates":`+cyclingOnly+`,"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &seg); err != nil {
		t.Fatal(err)
	}
	segPath := "/api/v1/segments/" + seg.ID

	// Create v2 from Oct 15 and v3 from Oct 25.
	s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
		`{"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":false,"note":"Initial v2"}}`,
		dOct15, zone)), http.StatusOK)
	s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
		`{"segment_type_meta":{"surface":"Pflaster"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":true}}`,
		dOct25, zone)), http.StatusOK)
	s.recalculate(t, seg.ID)
	s.h.processSegmentRecalculationRuns(t.Context())

	versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if len(versions.Versions) != 3 {
		t.Fatalf("versions = %d, want 3", len(versions.Versions))
	}
	v1ID, v2ID, v3ID := versions.Versions[0].ID, versions.Versions[1].ID, versions.Versions[2].ID
	if got := s.effortVersionNumber(t, seg.ID, rOct12); got != 1 {
		t.Fatalf("before move: Oct 12 = v%d, want v1", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, rOct17); got != 2 {
		t.Fatalf("before move: Oct 17 = v%d, want v2", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, rOct27); got != 3 {
		t.Fatalf("before move: Oct 27 = v%d, want v3", got)
	}

	// v1 has no start date: changing its start fails with 422, changing its note succeeds without a run.
	revBefore := s.revisionCount(t, seg.ID)
	s.request(t, http.MethodPatch, segPath+"/versions/"+v1ID, s.userID,
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, dOct01, zone), http.StatusUnprocessableEntity)
	var noteOnly model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v1ID, s.userID,
		fmt.Sprintf(`{"state":%q,"note":"  First note  "}`, versions.State), http.StatusOK), &noteOnly); err != nil {
		t.Fatal(err)
	}
	if noteOnly.RecalculationRunID != nil {
		t.Errorf("note-only edit created run %s", *noteOnly.RecalculationRunID)
	}
	if noteOnly.State == "" || noteOnly.State == versions.State {
		t.Errorf("state did not change after note update: before=%q after=%q", versions.State, noteOnly.State)
	}
	if s.revisionCount(t, seg.ID) != revBefore {
		t.Errorf("note-only edit wrote a revision")
	}
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if versions.Versions[0].Note == nil || *versions.Versions[0].Note != "First note" {
		t.Fatalf("v1 note = %v, want %q", versions.Versions[0].Note, "First note")
	}

	// Clearing a note with empty string and with null; omitting note leaves it alone.
	var cleared model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v1ID, s.userID,
		fmt.Sprintf(`{"state":%q,"note":""}`, versions.State), http.StatusOK), &cleared); err != nil {
		t.Fatal(err)
	}
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if versions.Versions[0].Note != nil {
		t.Fatalf("v1 note after empty string = %v, want nil", *versions.Versions[0].Note)
	}
	s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
		fmt.Sprintf(`{"state":%q,"note":null}`, versions.State), http.StatusOK)
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if versions.Versions[1].Note != nil {
		t.Fatalf("v2 note after null = %v, want nil", *versions.Versions[1].Note)
	}

	// Validation: neither day nor note, day without tz, tz without day, note > 500 runes, invalid date/tz.
	for _, body := range []string{
		fmt.Sprintf(`{"state":%q}`, versions.State),
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q}`, versions.State, dOct10),
		fmt.Sprintf(`{"state":%q,"time_zone":%q}`, versions.State, zone),
		fmt.Sprintf(`{"state":%q,"note":%q}`, versions.State, strings.Repeat("a", 501)),
		fmt.Sprintf(`{"state":%q,"valid_from_day":"2026-02-30","time_zone":"UTC"}`, versions.State),
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"Mars/Olympus"}`, versions.State, dOct10),
		fmt.Sprintf(`{"state":%q,"valid_from_day":"1899-12-31","time_zone":"UTC"}`, versions.State),
	} {
		s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID, body, http.StatusUnprocessableEntity)
	}

	// Boundary checks on v2 (range [Oct 15, Oct 25)) and v3 (range [Oct 25, inf)):
	tomorrow := time.Now().In(loc).AddDate(0, 0, 1).Format(time.DateOnly)
	for _, tc := range []struct {
		versionID, day, wantReason string
	}{
		{v3ID, tomorrow, "future"},
		{v3ID, dOct15, "not_after_previous"},
		{v3ID, dOct10, "not_after_previous"},
		{v2ID, dOct25, "not_before_end"},
		{v2ID, dOct30, "not_before_end"},
	} {
		raw := s.request(t, http.MethodPatch, segPath+"/versions/"+tc.versionID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, tc.day, zone), http.StatusUnprocessableEntity)
		var prob struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &prob); err != nil || prob.Code != "segment_version_start_invalid" || prob.Reason != tc.wantReason {
			t.Errorf("boundary (%s, %s) = %s, want reason %q", tc.versionID, tc.day, raw, tc.wantReason)
		}
	}

	// Move v2 start EARLIER from Oct 15 to Oct 10 -> v1 ends Oct 10, run interval [Oct 10, Oct 15), Oct 12 ride moves to v2.
	var movedEarlier model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q,"note":"Moved earlier"}`, versions.State, dOct10, zone), http.StatusOK), &movedEarlier); err != nil {
		t.Fatal(err)
	}
	if movedEarlier.RecalculationRunID == nil {
		t.Fatal("move earlier did not create a recalculation run")
	}
	assertRunWindow(t, s.pool, *movedEarlier.RecalculationRunID, dayAt(dOct10), dayAt(dOct15))
	s.h.processSegmentRecalculationRuns(t.Context())
	if got := s.effortVersionNumber(t, seg.ID, rOct07); got != 1 {
		t.Errorf("after move earlier: Oct 7 = v%d, want v1", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, rOct12); got != 2 {
		t.Errorf("after move earlier: Oct 12 = v%d, want v2", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, rOct17); got != 2 {
		t.Errorf("after move earlier: Oct 17 = v%d, want v2", got)
	}

	// Same instant in another time zone: Europe/Paris has the exact same midnight as Europe/Berlin on Oct 10 -> no run, no revision.
	revBefore = s.revisionCount(t, seg.ID)
	var sameInstant model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"Europe/Paris"}`, movedEarlier.State, dOct10), http.StatusOK), &sameInstant); err != nil {
		t.Fatal(err)
	}
	if sameInstant.RecalculationRunID != nil {
		t.Errorf("unchanged instant in another zone created run %s", *sameInstant.RecalculationRunID)
	}
	if s.revisionCount(t, seg.ID) != revBefore {
		t.Errorf("unchanged instant wrote a revision")
	}

	// Move v2 start LATER from Oct 10 to Oct 20 -> v1 ends Oct 20, run interval [Oct 10, Oct 20), Oct 12 & Oct 17 move back to v1, note stays.
	var movedLater model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, sameInstant.State, dOct20, zone), http.StatusOK), &movedLater); err != nil {
		t.Fatal(err)
	}
	if movedLater.RecalculationRunID == nil {
		t.Fatal("move later did not create a recalculation run")
	}
	assertRunWindow(t, s.pool, *movedLater.RecalculationRunID, dayAt(dOct10), dayAt(dOct20))
	s.h.processSegmentRecalculationRuns(t.Context())
	if got := s.effortVersionNumber(t, seg.ID, rOct12); got != 1 {
		t.Errorf("after move later: Oct 12 = v%d, want v1", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, rOct17); got != 1 {
		t.Errorf("after move later: Oct 17 = v%d, want v1", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, rOct22); got != 2 {
		t.Errorf("after move later: Oct 22 = v%d, want v2", got)
	}
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if versions.Versions[1].Note == nil || *versions.Versions[1].Note != "Moved earlier" {
		t.Errorf("omitted note was not preserved: %v", versions.Versions[1].Note)
	}

	// Introduce a gap before v2: v1 ends Oct 10, v2 starts Oct 20 -> gap [Oct 10, Oct 20).
	// Moving v2 earlier PAST the gap to Oct 05 closes the gap and recalculates [Oct 05, Oct 20).
	if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, v1ID, dayAt(dOct10)); err != nil {
		t.Fatal(err)
	}
	s.recalculate(t, seg.ID)
	s.h.processSegmentRecalculationRuns(t.Context())
	if c := s.effortCountForActivity(t, seg.ID, rOct12); c != 0 {
		t.Fatalf("ride inside gap had %d efforts, want 0", c)
	}
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	var gapClosed model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, dOct05, zone), http.StatusOK), &gapClosed); err != nil {
		t.Fatal(err)
	}
	if gapClosed.RecalculationRunID == nil {
		t.Fatal("closing gap did not create recalculation run")
	}
	assertRunWindow(t, s.pool, *gapClosed.RecalculationRunID, dayAt(dOct05), dayAt(dOct20))
	s.h.processSegmentRecalculationRuns(t.Context())
	if got := s.effortVersionNumber(t, seg.ID, rOct07); got != 2 {
		t.Errorf("ride before gap now in v2 = v%d, want v2", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, rOct12); got != 2 {
		t.Errorf("ride inside closed gap = v%d, want v2", got)
	}
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if !versions.Versions[0].ValidUntilAt.Equal(dayAt(dOct05)) || !versions.Versions[1].ValidFromAt.Equal(dayAt(dOct05)) {
		t.Errorf("gap not closed: v1.until=%v v2.from=%v, want %v", versions.Versions[0].ValidUntilAt, versions.Versions[1].ValidFromAt, dayAt(dOct05))
	}

	// Shortening the first version when v1 has a start date: give v1 valid_from_at = Oct 01,
	// then move v1 start forward to Oct 04 -> ride on Oct 03 falls into no version and loses its effort!
	dOct04 := fmt.Sprintf("%04d-10-04", year)
	if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_from_at = $2, valid_from = ($2 AT TIME ZONE 'UTC')::date WHERE id = $1`, v1ID, dayAt(dOct01)); err != nil {
		t.Fatal(err)
	}
	if got := s.effortVersionNumber(t, seg.ID, rOct03); got != 1 {
		t.Fatalf("Oct 3 ride before shortening v1 = v%d, want v1", got)
	}
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	var shortened model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v1ID, s.userID,
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, dOct04, zone), http.StatusOK), &shortened); err != nil {
		t.Fatal(err)
	}
	if shortened.RecalculationRunID == nil {
		t.Fatal("shortening v1 did not create recalculation run")
	}
	assertRunWindow(t, s.pool, *shortened.RecalculationRunID, dayAt(dOct01), dayAt(dOct04))
	s.h.processSegmentRecalculationRuns(t.Context())
	if c := s.effortCountForActivity(t, seg.ID, rOct03); c != 0 {
		t.Errorf("Oct 3 ride after moving v1 start past it still has %d effort(s), want 0", c)
	}
	// Moving v1 start back to Oct 01 restores Oct 3 effort in the run.
	var extended model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v1ID, s.userID,
		fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, shortened.State, dOct01, zone), http.StatusOK), &extended); err != nil {
		t.Fatal(err)
	}
	assertRunWindow(t, s.pool, *extended.RecalculationRunID, dayAt(dOct01), dayAt(dOct04))
	s.h.processSegmentRecalculationRuns(t.Context())
	if got := s.effortVersionNumber(t, seg.ID, rOct03); got != 1 {
		t.Errorf("Oct 3 ride after extending v1 back = v%d, want v1", got)
	}
}

func assertRunWindow(t *testing.T, pool *pgxpool.Pool, runID string, wantFrom, wantUntil time.Time) {
	t.Helper()
	var gotFrom, gotUntil *time.Time
	if err := pool.QueryRow(t.Context(), `
		SELECT requested_from_at, requested_until_at
		FROM segment_recalculation_runs
		WHERE id = $1`, runID).Scan(&gotFrom, &gotUntil); err != nil {
		t.Fatalf("load recalculation run %s: %v", runID, err)
	}
	if gotFrom == nil || !gotFrom.Equal(wantFrom) || gotUntil == nil || !gotUntil.Equal(wantUntil) {
		t.Fatalf("run %s window = [%v, %v), want [%v, %v)", runID, gotFrom, gotUntil, wantFrom, wantUntil)
	}
}

// Tests privacy-zone checks over HTTP for public and shared segments.
// Same line and reversed line do not ask; a different line asks and stores
// nothing until privacy_zone_confirmed is sent.
func TestPatchSegmentVersionPrivacyZoneHTTP_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionPatchRoutes()

	insertActivePrivacyZone(t, s.pool, s.userID, "POINT(0.0018 0)", 250)
	guest := insertTestUser(t, s.pool)
	scope, err := s.h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: s.userID, CreatedBy: s.userID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guest, Permission: "view"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	const insideTrack = `{"type":"LineString","coordinates":[[0.0009,0],[0.0027,0]]}`
	const outsideTrack = `{"type":"LineString","coordinates":[[0.0500,0],[0.0520,0]]}`
	d2 := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
	dMove := time.Now().UTC().AddDate(0, 0, -7).Format(time.DateOnly)

	for _, visibility := range []string{"public", "shared"} {
		t.Run(visibility, func(t *testing.T) {
			extraVis := fmt.Sprintf(`"visibility":%q`, visibility)
			if visibility == "shared" {
				extraVis += fmt.Sprintf(`,"access_scope_id":%q`, scope.ID)
			}
			var seg struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID,
				fmt.Sprintf(`{"name":"Zone %s","segment_type":"standard","bidirectional":true,%s,"privacy_zone_confirmed":true,"geojson_track":%q}`,
					visibility, extraVis, insideTrack), http.StatusCreated), &seg); err != nil {
				t.Fatal(err)
			}
			segPath := "/api/v1/segments/" + seg.ID

			// Same line: create v2 and move its start -> no zone prompt.
			s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false,
				fmt.Sprintf(`{"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}}`, d2)), http.StatusOK)
			versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
			v2ID := versions.Versions[1].ID
			s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
				fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"UTC"}`, versions.State, dMove), http.StatusOK)

			// Reversed line: reverse segment (v3) and move v3 start -> no zone prompt.
			versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
			s.request(t, http.MethodPost, segPath+"/reverse", s.userID, fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK)
			versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
			v3ID := versions.Versions[2].ID
			s.request(t, http.MethodPatch, segPath+"/versions/"+v3ID, s.userID,
				fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"UTC"}`, versions.State, d2), http.StatusOK)

			// Different line: give v2 a track outside the zone while v3 stays inside -> moving v3 asks.
			if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET track = ST_SetSRID(ST_GeomFromGeoJSON($2), 4326) WHERE id = $1`, v2ID, outsideTrack); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(t.Context(), `DELETE FROM segment_zone_confirmations WHERE segment_id = $1`, seg.ID); err != nil {
				t.Fatal(err)
			}
			versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
			dMove3 := time.Now().UTC().AddDate(0, 0, -4).Format(time.DateOnly)
			revBefore := s.revisionCount(t, seg.ID)
			raw := s.request(t, http.MethodPatch, segPath+"/versions/"+v3ID, s.userID,
				fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"UTC","note":"Should not persist"}`, versions.State, dMove3), http.StatusConflict)
			if !strings.Contains(string(raw), "segment_publish_privacy_confirmation_required") {
				t.Fatalf("expected zone confirmation, got %s", raw)
			}
			if s.revisionCount(t, seg.ID) != revBefore {
				t.Fatalf("refused zone move wrote a revision")
			}
			afterRefused := s.fetchVersionsBody(t, seg.ID, s.userID, false)
			if afterRefused.Versions[2].Note != nil || !afterRefused.Versions[2].ValidFromAt.Equal(*versions.Versions[2].ValidFromAt) {
				t.Fatalf("refused zone move mutated version: %+v", afterRefused.Versions[2])
			}

			// Confirming succeeds.
			s.request(t, http.MethodPatch, segPath+"/versions/"+v3ID, s.userID,
				fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"UTC","note":"Confirmed","privacy_zone_confirmed":true}`, versions.State, dMove3), http.StatusOK)
		})
	}
}

// Tests moving a version start into a gap (E < B < A), moving later with a gap
// before (E < A < B), and exact boundary successes (first day after previous
// start and last day before own end).
func TestPatchSegmentVersionGapMovesAndBoundaries_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionPatchRoutes()

	ride := lapRide([][2]float64{{0, 0}, {400, 0}})
	const zone = "Europe/Berlin"
	loc, err := timezone.Load(zone)
	if err != nil {
		t.Fatal(err)
	}
	year := time.Now().In(loc).Year() - 1
	dayAt := func(day string) time.Time {
		t.Helper()
		ts, err := timezone.DayStart(day, zone)
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	dayStr := func(month, day int) string {
		return fmt.Sprintf("%04d-%02d-%02d", year, month, day)
	}

	dOct05 := dayStr(10, 5)
	dOct06 := dayStr(10, 6)
	dOct10 := dayStr(10, 10)
	dOct15 := dayStr(10, 15)
	dOct20 := dayStr(10, 20)
	dOct24 := dayStr(10, 24)
	dOct25 := dayStr(10, 25)

	rOct12 := s.rideAt(t, ride, dayAt(dOct10).Add(48*time.Hour))
	rOct17 := s.rideAt(t, ride, dayAt(dOct15).Add(48*time.Hour))

	createThreeVersions := func(t *testing.T, name string) (segID, segPath, v1ID, v2ID string) {
		t.Helper()
		var seg struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID,
			fmt.Sprintf(`{"name":%q,"segment_type":"trail","bidirectional":true,"allowed_predicates":%s,"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`,
				name, cyclingOnly), http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath = "/api/v1/segments/" + seg.ID
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
			`{"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":false}}`,
			dOct20, zone)), http.StatusOK)
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
			`{"segment_type_meta":{"surface":"Pflaster"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":true}}`,
			dOct25, zone)), http.StatusOK)
		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		return seg.ID, segPath, versions.Versions[0].ID, versions.Versions[1].ID
	}

	t.Run("move start into gap recalculates from previous end and restores gap ride", func(t *testing.T) {
		segID, segPath, v1ID, v2ID := createThreeVersions(t, "Gap Into Move")
		// Gap [Oct 10, Oct 20): v1 ends at E=Oct 10, v2 starts at A=Oct 20.
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, v1ID, dayAt(dOct10)); err != nil {
			t.Fatal(err)
		}
		s.recalculate(t, segID)
		s.h.processSegmentRecalculationRuns(t.Context())
		if c := s.effortCountForActivity(t, segID, rOct12); c != 0 {
			t.Fatalf("Oct 12 ride inside gap before move = %d, want 0", c)
		}
		if c := s.effortCountForActivity(t, segID, rOct17); c != 0 {
			t.Fatalf("Oct 17 ride inside gap before move = %d, want 0", c)
		}

		// Move v2 start into the gap to B=Oct 15 (E < B < A).
		// v1 extends from E to B, v2 extends from A back to B.
		// Run window must start at E (Oct 10), not B (Oct 15).
		versions := s.fetchVersionsBody(t, segID, s.userID, false)
		var moved model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, dOct15, zone), http.StatusOK), &moved); err != nil {
			t.Fatal(err)
		}
		if moved.RecalculationRunID == nil {
			t.Fatal("move into gap did not create recalculation run")
		}
		assertRunWindow(t, s.pool, *moved.RecalculationRunID, dayAt(dOct10), dayAt(dOct20))
		s.h.processSegmentRecalculationRuns(t.Context())
		if got := s.effortVersionNumber(t, segID, rOct12); got != 1 {
			t.Errorf("Oct 12 ride in [E, B) = v%d, want v1", got)
		}
		if got := s.effortVersionNumber(t, segID, rOct17); got != 2 {
			t.Errorf("Oct 17 ride in [B, A) = v%d, want v2", got)
		}
	})

	t.Run("move start later with gap before recalculates from previous end and restores gap ride", func(t *testing.T) {
		segID, segPath, v1ID, v2ID := createThreeVersions(t, "Gap Later Move")
		// Set v1.until = E=Oct 10, v2.from = A=Oct 15 (gap [Oct 10, Oct 15)).
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, v1ID, dayAt(dOct10)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_from_at = $2, valid_from = ($2 AT TIME ZONE 'UTC')::date WHERE id = $1`, v2ID, dayAt(dOct15)); err != nil {
			t.Fatal(err)
		}
		s.recalculate(t, segID)
		s.h.processSegmentRecalculationRuns(t.Context())
		if c := s.effortCountForActivity(t, segID, rOct12); c != 0 {
			t.Fatalf("Oct 12 ride inside gap before move = %d, want 0", c)
		}
		if got := s.effortVersionNumber(t, segID, rOct17); got != 2 {
			t.Fatalf("Oct 17 ride before move = v%d, want v2", got)
		}

		// Move v2 start later to B=Oct 20 (E < A < B).
		// v1 extends from E across the gap and [A, B) to B.
		// Run window must start at E (Oct 10), not A (Oct 15).
		versions := s.fetchVersionsBody(t, segID, s.userID, false)
		var moved model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, dOct20, zone), http.StatusOK), &moved); err != nil {
			t.Fatal(err)
		}
		if moved.RecalculationRunID == nil {
			t.Fatal("move later with gap did not create recalculation run")
		}
		assertRunWindow(t, s.pool, *moved.RecalculationRunID, dayAt(dOct10), dayAt(dOct20))
		s.h.processSegmentRecalculationRuns(t.Context())
		if got := s.effortVersionNumber(t, segID, rOct12); got != 1 {
			t.Errorf("Oct 12 ride in former gap [E, A) = v%d, want v1", got)
		}
		if got := s.effortVersionNumber(t, segID, rOct17); got != 1 {
			t.Errorf("Oct 17 ride in [A, B) = v%d, want v1", got)
		}
	})

	t.Run("exact boundary days succeed", func(t *testing.T) {
		segID, segPath, v1ID, v2ID := createThreeVersions(t, "Exact Boundaries")
		// Give v1 start = Oct 05; v2 ends at Oct 25 (v3 start).
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_from_at = $2, valid_from = ($2 AT TIME ZONE 'UTC')::date WHERE id = $1`, v1ID, dayAt(dOct05)); err != nil {
			t.Fatal(err)
		}

		// First allowed day after v1's start: Oct 06 succeeds (Oct 05 is rejected).
		versions := s.fetchVersionsBody(t, segID, s.userID, false)
		s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, dOct05, zone), http.StatusUnprocessableEntity)
		var atMin model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, dOct06, zone), http.StatusOK), &atMin); err != nil {
			t.Fatal(err)
		}
		versions = s.fetchVersionsBody(t, segID, s.userID, false)
		if !versions.Versions[1].ValidFromAt.Equal(dayAt(dOct06)) || !versions.Versions[0].ValidUntilAt.Equal(dayAt(dOct06)) {
			t.Fatalf("at lower boundary: v1.until=%v v2.from=%v, want %v", versions.Versions[0].ValidUntilAt, versions.Versions[1].ValidFromAt, dayAt(dOct06))
		}

		// Last allowed day before v2's end (Oct 25): Oct 24 succeeds (Oct 25 is rejected).
		s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, atMin.State, dOct25, zone), http.StatusUnprocessableEntity)
		var atMax model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, atMin.State, dOct24, zone), http.StatusOK), &atMax); err != nil {
			t.Fatal(err)
		}
		versions = s.fetchVersionsBody(t, segID, s.userID, false)
		if !versions.Versions[1].ValidFromAt.Equal(dayAt(dOct24)) || !versions.Versions[0].ValidUntilAt.Equal(dayAt(dOct24)) {
			t.Fatalf("at upper boundary: v1.until=%v v2.from=%v, want %v", versions.Versions[0].ValidUntilAt, versions.Versions[1].ValidFromAt, dayAt(dOct24))
		}
	})
}

// Tests GET /segments/{id}/versions and GET /segments/{id} for owner,
// admin, shared viewer, and unauthenticated viewer. Verifies per-version way
// details, comparable_with_previous, reversed, note/state privacy, no track or
// user leakage, and strict owner-only PATCH authorization.
func TestGetSegmentVersionsDetailsAndPrivacy_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionPatchRoutes()

	adminID := insertTestUser(t, s.pool)
	sharedUserID := insertTestUser(t, s.pool)
	scope, err := s.h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: s.userID, CreatedBy: s.userID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &sharedUserID, Permission: "view"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	var seg struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Details Trail","segment_type":"trail","bidirectional":true,
		"visibility":"public","segment_type_meta":{"surface":"Schotter (grob)","sac_scale":"T2","mtb_scale":"S1","difficulty_color":"blue"},
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &seg); err != nil {
		t.Fatal(err)
	}
	segPath := "/api/v1/segments/" + seg.ID
	d2 := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	d3 := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)

	// v2: changed surface/difficulty, not comparable, with note.
	s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
		`{"segment_type_meta":{"surface":"Asphalt","sac_scale":"T1","mtb_scale":"S0","difficulty_color":"red"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false,"note":"Owner private note"}}`,
		d2)), http.StatusOK)
	// v3: comparable with v2, different surface.
	s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
		`{"segment_type_meta":{"surface":"Pflaster","sac_scale":"T1","mtb_scale":"S0","difficulty_color":"red"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":true}}`,
		d3)), http.StatusOK)
	// v4: reversed (reversed=true, not comparable with v3).
	versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
	s.request(t, http.MethodPost, segPath+"/reverse", s.userID, fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK)

	// Owner and admin see way details of EACH version, comparable_with_previous, reversed, note and state.
	for _, viewer := range []struct {
		name  string
		id    string
		admin bool
	}{
		{"owner", s.userID, false},
		{"admin", adminID, true},
	} {
		got := s.fetchVersionsBody(t, seg.ID, viewer.id, viewer.admin)
		if got.State == "" {
			t.Errorf("%s: missing state", viewer.name)
		}
		if len(got.Versions) != 4 {
			t.Fatalf("%s: versions = %d, want 4", viewer.name, len(got.Versions))
		}
		v1, v2, v3, v4 := got.Versions[0], got.Versions[1], got.Versions[2], got.Versions[3]
		if v1.Surface != "Schotter (grob)" || v1.SACScale != "T2" || v1.MTBScale != "S1" || v1.DifficultyColor != "blue" || v1.ComparableWithPrevious || v1.Reversed {
			t.Errorf("%s: unexpected v1 = %+v", viewer.name, v1)
		}
		if v2.Surface != "Asphalt" || v2.SACScale != "T1" || v2.MTBScale != "S0" || v2.DifficultyColor != "red" || v2.ComparableWithPrevious || v2.Reversed {
			t.Errorf("%s: unexpected v2 = %+v", viewer.name, v2)
		}
		if v2.Note == nil || *v2.Note != "Owner private note" {
			t.Errorf("%s: v2.Note = %v, want %q", viewer.name, v2.Note, "Owner private note")
		}
		if v3.Surface != "Pflaster" || !v3.ComparableWithPrevious || v3.Reversed {
			t.Errorf("%s: unexpected v3 = %+v", viewer.name, v3)
		}
		if v4.ComparableWithPrevious || !v4.Reversed {
			t.Errorf("%s: unexpected v4 = %+v", viewer.name, v4)
		}
	}

	// Unauthenticated and shared viewers see way details/comparable/reversed,
	// NEVER note (omitted, not null), state, track_geojson, or created_by.
	checkPublicView := func(label string, userID string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, segPath+"/versions", nil)
		if userID != "" {
			req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
		}
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s GET /versions = %d: %s", label, rec.Code, rec.Body.String())
		}
		raw := rec.Body.String()
		for _, forbidden := range []string{"Owner private note", `"note"`, `"state"`, `"track_geojson"`, `"coordinates"`, s.userID} {
			if strings.Contains(raw, forbidden) {
				t.Errorf("%s GET /versions leaked %q: %s", label, forbidden, raw)
			}
		}
		// GET /segments/{id} must not expose the note either.
		segReq := httptest.NewRequest(http.MethodGet, segPath, nil)
		if userID != "" {
			segReq = segReq.WithContext(withUserAndAdmin(segReq.Context(), userID, false))
		}
		segRec := httptest.NewRecorder()
		s.router.ServeHTTP(segRec, segReq)
		if segRec.Code != http.StatusOK || strings.Contains(segRec.Body.String(), "Owner private note") {
			t.Errorf("%s GET /segments/{id} status=%d leaked note: %s", label, segRec.Code, segRec.Body.String())
		}
	}
	checkPublicView("anonymous", "")

	// Switch to shared and verify shared viewer as well.
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	s.request(t, http.MethodPut, segPath, s.userID,
		fmt.Sprintf(`{"state":%q,"visibility":"shared","access_scope_id":%q}`, versions.State, scope.ID), http.StatusOK)
	checkPublicView("shared", sharedUserID)

	// Authorization & check order on PATCH: 404 (not visible / foreign version / retired),
	// 403 (admin on foreign segment even for note-only, shared viewer), 422 missing state, 409 stale state.
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	v2ID := versions.Versions[1].ID
	stranger := insertTestUser(t, s.pool)
	s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, stranger, `{"state":"x","note":"nope"}`, http.StatusNotFound)
	s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, sharedUserID, `{"state":"x","note":"nope"}`, http.StatusForbidden)
	s.requestAs(t, http.MethodPatch, segPath+"/versions/"+v2ID, adminID, true, fmt.Sprintf(`{"state":%q,"note":"admin edit"}`, versions.State), http.StatusForbidden)
	s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID, `{"note":"no state"}`, http.StatusUnprocessableEntity)
	staleRaw := s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID, `{"state":"stale","note":"nope"}`, http.StatusConflict)
	if !strings.Contains(string(staleRaw), "segment_changed") {
		t.Errorf("stale state = %s, want segment_changed", staleRaw)
	}
	// Version not belonging to this segment -> 404.
	s.request(t, http.MethodPatch, segPath+"/versions/"+uuid.NewString(), s.userID, fmt.Sprintf(`{"state":%q,"note":"missing"}`, versions.State), http.StatusNotFound)
	// Retired version -> 404.
	if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET validity_basis = 'rollback_retired' WHERE id = $1`, versions.Versions[2].ID); err != nil {
		t.Fatal(err)
	}
	versionsAfterRetire := s.fetchVersionsBody(t, seg.ID, s.userID, false)
	s.request(t, http.MethodPatch, segPath+"/versions/"+versions.Versions[2].ID, s.userID,
		fmt.Sprintf(`{"state":%q,"note":"retired"}`, versionsAfterRetire.State), http.StatusNotFound)
}

// Tests read-only timelines (no current version, future version) and
// course-type rules (checkpoint course, imported OSM lift, lap course).
func TestPatchSegmentVersionReadOnlyAndCourseTypes_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionPatchRoutes()

	// Expired only version (no version valid today) and future version both report read-only and reject PATCH with 422 segment_versions_read_only.
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"no current version", `UPDATE segment_versions SET valid_until_at = NOW() - interval '1 hour' WHERE segment_id = $1`},
		{"future version exists", `INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, created_by)
			SELECT segment_id, 2, track, (NOW() + interval '5 days')::date, NOW() + interval '5 days', created_by FROM segment_versions WHERE segment_id = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
			if _, err := s.pool.Exec(t.Context(), tc.sql, id); err != nil {
				t.Fatal(err)
			}
			var seg model.Segment
			if err := json.Unmarshal(s.request(t, http.MethodGet, "/api/v1/segments/"+id, s.userID, "", http.StatusOK), &seg); err != nil {
				t.Fatal(err)
			}
			if !seg.VersionsReadOnly {
				t.Fatalf("%s: expected versions_read_only=true", tc.name)
			}
			versions := s.fetchVersionsBody(t, id, s.userID, false)
			raw := s.request(t, http.MethodPatch, "/api/v1/segments/"+id+"/versions/"+versions.Versions[0].ID, s.userID,
				fmt.Sprintf(`{"state":%q,"note":"blocked"}`, versions.State), http.StatusUnprocessableEntity)
			if !strings.Contains(string(raw), "segment_versions_read_only") {
				t.Fatalf("%s: got %s, want segment_versions_read_only", tc.name, raw)
			}
		})
	}

	// Checkpoint course -> 422, imported OSM lift -> 422 segment_lift_managed, lap course -> 200.
	t.Run("checkpoint course rejected", func(t *testing.T) {
		id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
		if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET course_kind = 'checkpoint_sequence' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET matching_contract_key = 'checkpoint_sequence_v1' WHERE segment_id = $1`, id); err != nil {
			t.Fatal(err)
		}
		versions := s.fetchVersionsBody(t, id, s.userID, false)
		s.request(t, http.MethodPatch, "/api/v1/segments/"+id+"/versions/"+versions.Versions[0].ID, s.userID,
			fmt.Sprintf(`{"state":%q,"note":"nope"}`, versions.State), http.StatusUnprocessableEntity)
	})

	t.Run("imported map lift rejected", func(t *testing.T) {
		id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
		if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET segment_type = 'lift', osm_lift_id = $2 WHERE id = $1`, id, time.Now().UnixNano()); err != nil {
			t.Fatal(err)
		}
		versions := s.fetchVersionsBody(t, id, s.userID, false)
		raw := s.request(t, http.MethodPatch, "/api/v1/segments/"+id+"/versions/"+versions.Versions[0].ID, s.userID,
			fmt.Sprintf(`{"state":%q,"note":"nope"}`, versions.State), http.StatusUnprocessableEntity)
		if !strings.Contains(string(raw), "segment_lift_managed") {
			t.Fatalf("imported lift patch = %s, want segment_lift_managed", raw)
		}
	})

	t.Run("lap course allows version start and note edits", func(t *testing.T) {
		var seg struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Loop","segment_type":"lap",
			"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[0.002,0],[0.002,0.002],[0,0.002],[0,0]]}"}`, http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID
		d2 := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
		dMove := time.Now().UTC().AddDate(0, 0, -8).Format(time.DateOnly)
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
			`{"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":true}}`, d2)), http.StatusOK)
		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		v2ID := versions.Versions[1].ID
		s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"UTC","note":"Lap resurfacing"}`, versions.State, dMove), http.StatusOK)
		after := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		if after.Versions[1].Note == nil || *after.Versions[1].Note != "Lap resurfacing" {
			t.Fatalf("lap version note = %v, want %q", after.Versions[1].Note, "Lap resurfacing")
		}
	})
}

// Concurrency tests: two simultaneous start edits on the same version, and a
// start edit racing with a new changed_since version. Exactly one wins and the
// other gets 409 segment_changed, leaving a clean timeline.
func TestPatchSegmentVersionConcurrency_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionPatchRoutes()

	send := func(method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(withUserAndAdmin(req.Context(), s.userID, false))
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		return rec.Code
	}

	dInitial := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	dA := time.Now().UTC().AddDate(0, 0, -15).Format(time.DateOnly)
	dB := time.Now().UTC().AddDate(0, 0, -6).Format(time.DateOnly)
	dNew := time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly)

	t.Run("two concurrent start edits on same version", func(t *testing.T) {
		id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
		segPath := "/api/v1/segments/" + id
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, id, s.userID, false, fmt.Sprintf(
			`{"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}}`, dInitial)), http.StatusOK)
		versions := s.fetchVersionsBody(t, id, s.userID, false)
		v2ID := versions.Versions[1].ID

		codes := make([]int, 2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, day := range []string{dA, dB} {
			wg.Add(1)
			go func(idx int, d string) {
				defer wg.Done()
				<-start
				codes[idx] = send(http.MethodPatch, segPath+"/versions/"+v2ID,
					fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"UTC"}`, versions.State, d))
			}(i, day)
		}
		close(start)
		wg.Wait()
		slices.Sort(codes)
		if !slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}) {
			t.Fatalf("concurrent PATCH statuses = %v, want [200 409]", codes)
		}
		after := s.fetchVersionsBody(t, id, s.userID, false)
		if len(after.Versions) != 2 || !after.Versions[0].ValidUntilAt.Equal(*after.Versions[1].ValidFromAt) {
			t.Fatalf("timeline corrupted after concurrent PATCH: %+v", after.Versions)
		}
	})

	t.Run("concurrent start edit and new version", func(t *testing.T) {
		id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
		segPath := "/api/v1/segments/" + id
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, id, s.userID, false, fmt.Sprintf(
			`{"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}}`, dInitial)), http.StatusOK)
		versions := s.fetchVersionsBody(t, id, s.userID, false)
		v2ID := versions.Versions[1].ID

		codes := make([]int, 2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			codes[0] = send(http.MethodPatch, segPath+"/versions/"+v2ID,
				fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":"UTC"}`, versions.State, dA))
		}()
		go func() {
			defer wg.Done()
			<-start
			codes[1] = send(http.MethodPut, segPath,
				fmt.Sprintf(`{"state":%q,"segment_type_meta":{"surface":"Pflaster"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}}`, versions.State, dNew))
		}()
		close(start)
		wg.Wait()
		slices.Sort(codes)
		if !slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}) {
			t.Fatalf("concurrent PATCH+PUT statuses = %v, want [200 409]", codes)
		}
		after := s.fetchVersionsBody(t, id, s.userID, false)
		for i := 1; i < len(after.Versions); i++ {
			if after.Versions[i-1].ValidUntilAt == nil || after.Versions[i].ValidFromAt == nil ||
				!after.Versions[i-1].ValidUntilAt.Equal(*after.Versions[i].ValidFromAt) {
				t.Fatalf("timeline gap/overlap after concurrent PATCH+PUT: %+v", after.Versions)
			}
		}
	})
}

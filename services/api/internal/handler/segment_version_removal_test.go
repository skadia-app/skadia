package handler

import (
	"context"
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
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

func (s *lapTestServer) mountVersionRemovalRoutes() {
	s.mountVersionPatchRoutes()
	s.router.Delete("/api/v1/segments/{id}/versions/{version}", s.h.DeleteSegmentVersion)
	s.router.Get("/api/v1/segments/{id}/leaderboard", s.h.GetSegmentLeaderboard)
	s.router.Get("/api/v1/segments/{id}/performances", s.h.GetSegmentPerformances)
	s.router.Get("/api/v1/activities/{id}/segments", s.h.GetActivitySegmentEfforts)
	s.router.Get("/api/v1/segment-prs", s.h.GetSegmentPRs)
	s.router.Get("/api/v1/segment-prs/global-top", s.h.GetGlobalTopSegmentEfforts)
	s.router.Post("/api/v1/segments/{id}/recompute", s.h.RecomputeSegment)
}

func (s *lapTestServer) rideForUserAt(t *testing.T, userID, sportType, visibility string, points [][2]float64, startedAt time.Time) string {
	t.Helper()
	coordinates := make([]string, len(points))
	for i, p := range points {
		coordinates[i] = fmt.Sprintf("%.7f %.7f", p[1], p[0])
	}
	id := insertActivityWithTrackAt(t, s.h.DB, userID, sportType, "LINESTRING("+strings.Join(coordinates, ",")+")", points, startedAt)
	if visibility != "" {
		if _, err := s.pool.Exec(t.Context(), `UPDATE activities SET visibility = $2 WHERE id = $1`, id, visibility); err != nil {
			t.Fatalf("set activity visibility: %v", err)
		}
	}
	return id
}

func (s *lapTestServer) groupActivities(t *testing.T, userID, primaryID, secondaryID string) {
	t.Helper()
	groupID := uuid.NewString()
	if _, err := s.pool.Exec(t.Context(), `
		WITH grp AS (
			INSERT INTO recording_groups (id, user_id, primary_activity_id, primary_choice)
			VALUES ($1, $2, $3, 'user')
			RETURNING id
		)
		INSERT INTO recording_group_members (group_id, activity_id)
		SELECT grp.id, m.id
		FROM grp, unnest(ARRAY[$3, $4]::uuid[]) m(id)
	`, groupID, userID, primaryID, secondaryID); err != nil {
		t.Fatalf("insert recording group and members: %v", err)
	}
}

func (s *lapTestServer) createScope(t *testing.T, ownerID string, grants []model.ObjectAccessGrantInput) *model.ObjectAccessScope {
	t.Helper()
	scope, err := s.h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: ownerID,
		CreatedBy:   ownerID,
		ScopeKind:   "manual",
		Grants:      grants,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), `UPDATE segments SET access_scope_id = NULL, visibility = 'private' WHERE access_scope_id = $1`, scope.ID)
		_, _ = s.pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, scope.ID)
	})
	return scope
}

func (s *lapTestServer) findFieldChange(changes []model.SegmentFieldChange, field string) (model.SegmentFieldChange, bool) {
	for _, c := range changes {
		if c.Field == field {
			return c, true
		}
	}
	return model.SegmentFieldChange{}, false
}

// Covers two versions, rides by two users, and two recordings per outing:
// before the recalculation run runs, no effort of the removed version appears
// in leaderboard, ranks, counts, activity efforts, PRs, global top or
// performances; after the run, all outings are back on v1 (one per outing)
// with the original ranks and counts.
func TestDeleteSegmentVersionEffortsAndOutings_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionRemovalRoutes()

	riderB := insertTestUser(t, s.pool)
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
	dOct15 := fmt.Sprintf("%04d-10-15", year)

	// Fast and slow rides along the same 400 m line.
	fastRide := lapRide([][2]float64{{0, 0}, {400, 0}})
	// Half-speed ride: twice as many points at 10s intervals.
	slowPoints := make([][2]float64, 0, len(fastRide)*2)
	for i := 0; i < len(fastRide)-1; i++ {
		a, b := fastRide[i], fastRide[i+1]
		slowPoints = append(slowPoints, a, [2]float64{(a[0] + b[0]) / 2, (a[1] + b[1]) / 2})
	}
	slowPoints = append(slowPoints, fastRide[len(fastRide)-1])

	// Outing 1 (before v2): owner with two recordings (primary + secondary).
	t1 := dayAt(fmt.Sprintf("%04d-10-10", year)).Add(10 * time.Hour)
	ownerOuting1Primary := s.rideForUserAt(t, s.userID, "cycling", "public", slowPoints, t1)
	ownerOuting1Secondary := s.rideForUserAt(t, s.userID, "cycling", "public", slowPoints, t1.Add(15*time.Second))
	s.groupActivities(t, s.userID, ownerOuting1Primary, ownerOuting1Secondary)

	// Outing 2 (after v2): riderB with two recordings (faster than owner).
	t2 := dayAt(fmt.Sprintf("%04d-10-20", year)).Add(10 * time.Hour)
	riderBOutingPrimary := s.rideForUserAt(t, riderB, "cycling", "public", fastRide, t2)
	riderBOutingSecondary := s.rideForUserAt(t, riderB, "cycling", "public", fastRide, t2.Add(15*time.Second))
	s.groupActivities(t, riderB, riderBOutingPrimary, riderBOutingSecondary)

	// Public segment so both users match and appear on the leaderboard.
	var seg struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{
		"name":"Two Outings Climb","segment_type":"trail","bidirectional":true,"visibility":"public",
		"allowed_predicates":`+cyclingOnly+`,
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
	}`, http.StatusCreated), &seg); err != nil {
		t.Fatal(err)
	}
	segPath := "/api/v1/segments/" + seg.ID

	// Baseline with v1 only: both outings count once on v1 (riderB rank 1, owner rank 2).
	if _, _, err := s.h.DB.SeedSegmentRecalculationRun(t.Context(), s.userID, database.SegmentRecalculationScope{
		SegmentID:   seg.ID,
		Audience:    database.SegmentViewers,
		OperationID: uuid.NewString(),
	}, "baseline-all-viewers", nil); err != nil {
		t.Fatalf("seed baseline recalculation: %v", err)
	}
	s.h.processSegmentRecalculationRuns(t.Context())
	if err := s.h.DB.UpdateSegmentEffortRanks(t.Context(), seg.ID); err != nil {
		t.Fatal(err)
	}

	var beforeSeg model.Segment
	if err := json.Unmarshal(s.request(t, http.MethodGet, segPath, s.userID, "", http.StatusOK), &beforeSeg); err != nil {
		t.Fatal(err)
	}
	if beforeSeg.EffortCount != 2 || beforeSeg.AthleteCount != 2 {
		t.Fatalf("baseline counts = (%d, %d), want (2, 2)", beforeSeg.EffortCount, beforeSeg.AthleteCount)
	}

	// Create non-comparable v2 from Oct 15 (moves riderB's outing onto v2).
	s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(
		`{"segment_type_meta":{"surface":"Asphalt"},"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":false,"note":"Fresh tarmac"}}`,
		dOct15, zone)), http.StatusOK)
	s.h.processSegmentRecalculationRuns(t.Context())
	if got := s.effortVersionNumber(t, seg.ID, riderBOutingPrimary); got != 2 {
		t.Fatalf("riderB outing on v2 = v%d, want v2", got)
	}

	versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
	v2ID := versions.Versions[1].ID

	// Remove v2 — do NOT process recalculation runs yet! Check pre-run state thoroughly.
	var removed model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID,
		fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
		t.Fatal(err)
	}
	if removed.RecalculationRunID == nil {
		t.Fatal("expected recalculation_run_id after removal")
	}

	// BEFORE recalculation run:
	// 1. Counts drop to 1 effort / 1 athlete (only owner's v1 outing remains active).
	if removed.EffortCount != 1 || removed.AthleteCount != 1 {
		t.Fatalf("pre-run counts = (%d, %d), want (1, 1)", removed.EffortCount, removed.AthleteCount)
	}
	// 2. Leaderboard has only owner at rank 1; riderB's v2 effort is absent.
	var preLB []model.SegmentEffort
	if err := json.Unmarshal(s.request(t, http.MethodGet, segPath+"/leaderboard", s.userID, "", http.StatusOK), &preLB); err != nil {
		t.Fatal(err)
	}
	if len(preLB) != 1 || preLB[0].UserID != s.userID || preLB[0].RankOverall == nil || *preLB[0].RankOverall != 1 || !preLB[0].IsSegmentRecord {
		t.Fatalf("pre-run leaderboard = %+v, want only owner at rank 1", preLB)
	}
	// 3. Stored rank on owner's v1 effort is already updated to rank 1, record=true.
	var ownerRank int
	var ownerRecord bool
	if err := s.pool.QueryRow(t.Context(), `
		SELECT rank_overall, is_segment_record
		FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND superseded_at IS NULL
	`, seg.ID, ownerOuting1Primary).Scan(&ownerRank, &ownerRecord); err != nil {
		t.Fatalf("pre-run owner stored rank: %v", err)
	}
	if ownerRank != 1 || !ownerRecord {
		t.Fatalf("pre-run stored rank = (%d, record=%v), want (1, true)", ownerRank, ownerRecord)
	}
	// 4. riderB's activity efforts, PRs, global top and segment performances show ZERO v2 efforts.
	var riderBActEfforts []model.SegmentEffort
	if err := json.Unmarshal(s.request(t, http.MethodGet, "/api/v1/activities/"+riderBOutingPrimary+"/segments", riderB, "", http.StatusOK), &riderBActEfforts); err != nil {
		t.Fatal(err)
	}
	if len(riderBActEfforts) != 0 {
		t.Fatalf("pre-run riderB activity efforts = %+v, want 0", riderBActEfforts)
	}
	var riderBPRs struct {
		Efforts []model.SegmentEffort `json:"efforts"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodGet, "/api/v1/segment-prs", riderB, "", http.StatusOK), &riderBPRs); err != nil {
		t.Fatal(err)
	}
	for _, e := range riderBPRs.Efforts {
		if e.SegmentID == seg.ID {
			t.Fatalf("pre-run riderB PRs still contained removed effort: %+v", e)
		}
	}
	var riderBTop struct {
		Efforts []model.SegmentEffort `json:"efforts"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodGet, "/api/v1/segment-prs/global-top", riderB, "", http.StatusOK), &riderBTop); err != nil {
		t.Fatal(err)
	}
	for _, e := range riderBTop.Efforts {
		if e.SegmentID == seg.ID {
			t.Fatalf("pre-run riderB global top still contained removed effort: %+v", e)
		}
	}
	var riderBPerfs struct {
		Performances []model.SegmentPerformance `json:"performances"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodGet, segPath+"/performances", riderB, "", http.StatusOK), &riderBPerfs); err != nil {
		t.Fatal(err)
	}
	if len(riderBPerfs.Performances) != 0 {
		t.Fatalf("pre-run riderB performances = %+v, want 0", riderBPerfs.Performances)
	}
	// Verify retired version row has rollback_retired, cleared note, and manual_rollback superseded efforts.
	var basis string
	var note *string
	if err := s.pool.QueryRow(t.Context(), `SELECT validity_basis, change_note FROM segment_versions WHERE id = $1`, v2ID).Scan(&basis, &note); err != nil {
		t.Fatal(err)
	}
	if basis != "rollback_retired" || note != nil {
		t.Fatalf("retired v2 = (basis=%q, note=%v), want (rollback_retired, nil)", basis, note)
	}
	var supersededManual int
	if err := s.pool.QueryRow(t.Context(), `
		SELECT COUNT(*) FROM segment_efforts
		WHERE segment_version_id = $1 AND superseded_at IS NOT NULL AND superseded_reason = 'manual_rollback'
		  AND superseded_by_recalculation_run_id = $2
	`, v2ID, *removed.RecalculationRunID).Scan(&supersededManual); err != nil {
		t.Fatal(err)
	}
	if supersededManual < 2 {
		t.Fatalf("superseded manual_rollback efforts on v2 = %d, want >= 2 (both recordings)", supersededManual)
	}

	// AFTER recalculation run:
	s.h.processSegmentRecalculationRuns(t.Context())
	if got := s.effortVersionNumber(t, seg.ID, riderBOutingPrimary); got != 1 {
		t.Fatalf("post-run riderB primary = v%d, want v1", got)
	}
	if got := s.effortVersionNumber(t, seg.ID, riderBOutingSecondary); got != 1 {
		t.Fatalf("post-run riderB secondary = v%d, want v1", got)
	}
	var afterSeg model.Segment
	if err := json.Unmarshal(s.request(t, http.MethodGet, segPath, s.userID, "", http.StatusOK), &afterSeg); err != nil {
		t.Fatal(err)
	}
	if afterSeg.EffortCount != 2 || afterSeg.AthleteCount != 2 {
		t.Fatalf("post-run counts = (%d, %d), want (2, 2)", afterSeg.EffortCount, afterSeg.AthleteCount)
	}
	var postLB []model.SegmentEffort
	if err := json.Unmarshal(s.request(t, http.MethodGet, segPath+"/leaderboard", s.userID, "", http.StatusOK), &postLB); err != nil {
		t.Fatal(err)
	}
	if len(postLB) != 2 || postLB[0].UserID != riderB || *postLB[0].RankOverall != 1 || postLB[1].UserID != s.userID || *postLB[1].RankOverall != 2 {
		t.Fatalf("post-run leaderboard = %+v, want [riderB #1, owner #2]", postLB)
	}
}

// Covers type/sport/direction restoration, reversed & symmetric lines,
// cleared surface while preserving name/description/visibility,
// and elevation_kind/climb_type/terrain_type restoration against triggers.
func TestDeleteSegmentVersionSettingsAndDirections_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionRemovalRoutes()

	d2 := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
	rideTime := time.Now().UTC().AddDate(0, 0, -2)

	t.Run("type sports and unidirectional restored bringing dropped rides back", func(t *testing.T) {
		forward := lapRide([][2]float64{{0, 0}, {400, 0}})
		backward := slices.Clone(forward)
		slices.Reverse(backward)

		runRide := s.rideForUserAt(t, s.userID, "running", "public", forward, rideTime)
		revCycle := s.rideForUserAt(t, s.userID, "cycling", "public", backward, rideTime.Add(time.Hour))

		var seg struct{ ID string }
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{
			"name":"Open Trail","segment_type":"standard","bidirectional":true,"sport_group":"generic",
			"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
		}`, http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID

		// v2 narrows to trail, cycling-only, unidirectional -> both rides lose efforts.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type":"trail","allowed_predicates":%s,"bidirectional":false,
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, cyclingOnly, d2)), http.StatusOK)
		s.h.processSegmentRecalculationRuns(t.Context())
		if s.effortCountForActivity(t, seg.ID, runRide) != 0 || s.effortCountForActivity(t, seg.ID, revCycle) != 0 {
			t.Fatalf("expected 0 efforts under narrow v2")
		}

		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		v2 := versions.Versions[1]
		if v2.Removal == nil || v2.Removal.BlockedReason != "" {
			t.Fatalf("v2 removal = %+v, want removable", v2.Removal)
		}
		for _, field := range []string{"segment_type", "allowed_predicates", "bidirectional"} {
			if _, ok := s.findFieldChange(v2.Removal.Changed, field); !ok {
				t.Errorf("removal.changed missing %q: %+v", field, v2.Removal.Changed)
			}
		}

		var removed model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+v2.ID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
			t.Fatal(err)
		}
		if removed.SegmentType != "standard" || !removed.Bidirectional || removed.AllowedPredicates != nil {
			t.Fatalf("restored segment = (type=%q, bidir=%v, preds=%v), want (standard, true, nil)",
				removed.SegmentType, removed.Bidirectional, removed.AllowedPredicates)
		}
		s.h.processSegmentRecalculationRuns(t.Context())
		if s.effortVersionNumber(t, seg.ID, runRide) != 1 || s.effortVersionNumber(t, seg.ID, revCycle) != 1 {
			t.Fatalf("dropped rides were not restored to v1")
		}
	})

	t.Run("reversed version and symmetric line restore direction and climb_type", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			track     string
			ridePts   [][2]float64
			symmetric bool
		}{
			{
				name:    "asymmetric line",
				track:   `{"type":"LineString","coordinates":[[0.0009,0],[0.0027,0]]}`,
				ridePts: lapRide([][2]float64{{0, 0}, {400, 0}}),
			},
			{
				name:      "symmetric out-and-back line",
				track:     `{"type":"LineString","coordinates":[[0.0009,0],[0.0027,0],[0.0009,0]]}`,
				ridePts:   lapRide([][2]float64{{0, 0}, {300, 0}, {0, 0}}),
				symmetric: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				actID := s.rideForUserAt(t, s.userID, "cycling", "public", tc.ridePts, rideTime)
				var seg struct{ ID string }
				if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, fmt.Sprintf(`{
					"name":"Reverse %s","segment_type":"standard","bidirectional":true,
					"climb_type":"bergauf","terrain_type":"standard","geojson_track":%q
				}`, tc.name, tc.track), http.StatusCreated), &seg); err != nil {
					t.Fatal(err)
				}
				segPath := "/api/v1/segments/" + seg.ID
				s.recalculate(t, seg.ID)
				s.h.processSegmentRecalculationRuns(t.Context())
				directionsForSeg := func() []bool {
					t.Helper()
					var effs []model.SegmentEffort
					if err := json.Unmarshal(s.request(t, http.MethodGet, "/api/v1/activities/"+actID+"/segments", s.userID, "", http.StatusOK), &effs); err != nil {
						t.Fatal(err)
					}
					var dirs []bool
					for _, e := range effs {
						if e.SegmentID == seg.ID {
							dirs = append(dirs, e.IsReverse)
						}
					}
					slices.SortFunc(dirs, func(a, b bool) int {
						if a == b {
							return 0
						}
						if !a {
							return -1
						}
						return 1
					})
					return dirs
				}
				beforeDirs := directionsForSeg()
				if len(beforeDirs) == 0 {
					t.Fatalf("%s: expected effort before reverse", tc.name)
				}

				versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
				s.request(t, http.MethodPost, segPath+"/reverse", s.userID, fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK)
				s.h.processSegmentRecalculationRuns(t.Context())

				versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
				v2 := versions.Versions[1]
				if v2.Removal == nil || v2.Removal.BlockedReason != "" {
					t.Fatalf("%s: v2.Removal = %+v, want removable", tc.name, v2.Removal)
				}
				if !tc.symmetric {
					if c, ok := s.findFieldChange(v2.Removal.Changed, "reversed"); !ok || c.Old != true || c.New != false {
						t.Errorf("expected reversed true->false in removal.changed, got %+v", v2.Removal.Changed)
					}
				}
				if c, ok := s.findFieldChange(v2.Removal.Changed, "climb_type"); !ok || c.Old != "bergab" || c.New != "bergauf" {
					t.Errorf("expected climb_type bergab->bergauf in removal.changed, got %+v", v2.Removal.Changed)
				}
				if c, ok := s.findFieldChange(v2.Removal.Changed, "elevation_kind"); !ok || c.Old != "downhill" || c.New != "uphill" {
					t.Errorf("expected elevation_kind downhill->uphill in removal.changed, got %+v", v2.Removal.Changed)
				}

				var removed model.UpdatedSegment
				if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+v2.ID, s.userID,
					fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
					t.Fatal(err)
				}
				if removed.ClimbType == nil || *removed.ClimbType != "bergauf" || removed.ElevationKind != "uphill" {
					t.Fatalf("after remove: climb_type=%v elevation_kind=%q, want bergauf/uphill", removed.ClimbType, removed.ElevationKind)
				}
				s.h.processSegmentRecalculationRuns(t.Context())

				afterDirs := directionsForSeg()
				if !slices.Equal(afterDirs, beforeDirs) {
					t.Errorf("%s: restored effort directions = %v, want %v", tc.name, afterDirs, beforeDirs)
				}
			})
		}
	})

	t.Run("surface added on v2 clears back to empty while name description and visibility stay", func(t *testing.T) {
		var seg struct{ ID string }
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{
			"name":"Original Name","description":"Original Desc","segment_type":"standard","visibility":"private",
			"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
		}`, http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID

		// Add surface on v2, then rename and change description + visibility to shared.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, d2)), http.StatusOK)

		guest := insertTestUser(t, s.pool)
		scope := s.createScope(t, s.userID, []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &guest, Permission: "view"}})
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"name":"Renamed Later","description":"Updated Desc","visibility":"shared","access_scope_id":%q
		}`, scope.ID)), http.StatusOK)

		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		v2 := versions.Versions[1]
		c, ok := s.findFieldChange(v2.Removal.Changed, "surface")
		if !ok || c.Old != "Asphalt" || c.New != nil {
			t.Fatalf("removal.changed surface = (%+v, ok=%v), want Asphalt -> nil", c, ok)
		}

		var removed model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+v2.ID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
			t.Fatal(err)
		}
		if removed.Name != "Renamed Later" || removed.Description == nil || *removed.Description != "Updated Desc" || removed.Visibility != "shared" {
			t.Fatalf("name/description/visibility changed on removal: %+v", removed)
		}
		var meta map[string]any
		if err := json.Unmarshal(removed.SegmentTypeMeta, &meta); err != nil {
			t.Fatal(err)
		}
		if meta["surface"] != nil {
			t.Fatalf("surface was not cleared back to empty: %s", removed.SegmentTypeMeta)
		}
	})

	t.Run("hilly plus bergauf and lift v2 restore all four elevation and profile fields", func(t *testing.T) {
		var seg struct{ ID string }
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{
			"name":"Hilly Climb","segment_type":"standard","climb_type":"standard","terrain_type":"standard","elevation_kind":"flat",
			"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
		}`, http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID

		// A correction to v1 must be included in the settings restored from its snapshot.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false,
			`{"climb_type":"bergauf","terrain_type":"trail","elevation_kind":"hilly","version_change":{"kind":"correction"}}`), http.StatusOK)
		if got := len(s.fetchVersionsBody(t, seg.ID, s.userID, false).Versions); got != 1 {
			t.Fatalf("correction created %d versions, want one", got)
		}

		// Verify v1 stored hilly + bergauf + trail.
		var created model.Segment
		if err := json.Unmarshal(s.request(t, http.MethodGet, segPath, s.userID, "", http.StatusOK), &created); err != nil {
			t.Fatal(err)
		}
		if created.ElevationKind != "hilly" || created.ClimbType == nil || *created.ClimbType != "bergauf" || created.TerrainType == nil || *created.TerrainType != "trail" {
			t.Fatalf("v1 setup = (%q, %v, %v), want (hilly, bergauf, trail)", created.ElevationKind, created.ClimbType, created.TerrainType)
		}

		// Create v2 as a lift (trigger sets terrain_type=lift, climb_type=bergfahrt, elevation_kind=uphill).
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type":"lift","climb_type":"standard",
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, d2)), http.StatusOK)

		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		v2 := versions.Versions[1]
		for _, field := range []string{"segment_type", "elevation_kind", "climb_type", "terrain_type"} {
			if _, ok := s.findFieldChange(v2.Removal.Changed, field); !ok {
				t.Errorf("lift removal.changed missing %q: %+v", field, v2.Removal.Changed)
			}
		}

		var removed model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+v2.ID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
			t.Fatal(err)
		}
		if removed.SegmentType != "standard" || removed.ElevationKind != "hilly" ||
			removed.ClimbType == nil || *removed.ClimbType != "bergauf" ||
			removed.TerrainType == nil || *removed.TerrainType != "trail" {
			t.Fatalf("restored after lift v2 = (type=%q, elev=%q, climb=%v, terrain=%v), want (standard, hilly, bergauf, trail)",
				removed.SegmentType, removed.ElevationKind, removed.ClimbType, removed.TerrainType)
		}

		// Change climb_type when creating the follow-up, keeping the hilly profile.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},"climb_type":"standard","elevation_kind":"hilly",
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, d2)), http.StatusOK)
		versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
		if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+versions.Versions[1].ID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
			t.Fatal(err)
		}
		if removed.ElevationKind != "hilly" || removed.ClimbType == nil || *removed.ClimbType != "bergauf" {
			t.Fatalf("hilly+bergauf after standard v2 = (elev=%q, climb=%v), want (hilly, bergauf)", removed.ElevationKind, removed.ClimbType)
		}
	})
}

// Covers gap before newest version, removing 3->2->1 + not_newest /
// only_version / 404 on retired, and recreating same-day comparable v2.
func TestDeleteSegmentVersionTimelineGapAndOrder_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionRemovalRoutes()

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
	dOct10 := fmt.Sprintf("%04d-10-10", year)
	dOct15 := fmt.Sprintf("%04d-10-15", year)
	dOct20 := fmt.Sprintf("%04d-10-20", year)
	dOct25 := fmt.Sprintf("%04d-10-25", year)

	ridePts := lapRide([][2]float64{{0, 0}, {400, 0}})
	gapRide := s.rideAt(t, ridePts, dayAt(dOct15).Add(12*time.Hour))

	var seg struct{ ID string }
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{
		"name":"Timeline Order","segment_type":"trail","bidirectional":true,
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
	}`, http.StatusCreated), &seg); err != nil {
		t.Fatal(err)
	}
	segPath := "/api/v1/segments/" + seg.ID

	// Create v2 (Oct 20, non-comparable) and v3 (Oct 25).
	s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
		"segment_type_meta":{"surface":"Asphalt"},
		"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":false}
	}`, dOct20, zone)), http.StatusOK)
	s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
		"segment_type_meta":{"surface":"Pflaster"},
		"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":false}
	}`, dOct25, zone)), http.StatusOK)

	versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
	v1ID, v2ID, v3ID := versions.Versions[0].ID, versions.Versions[1].ID, versions.Versions[2].ID
	if versions.Versions[0].Removal != nil || versions.Versions[1].Removal != nil || versions.Versions[2].Removal == nil {
		t.Fatalf("only newest version may carry removal: %+v", versions.Versions)
	}

	// Middle version (v2) -> 422 not_newest.
	raw := s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID,
		fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusUnprocessableEntity)
	var prob struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &prob); err != nil || prob.Code != "segment_version_not_removable" || prob.Reason != "not_newest" {
		t.Fatalf("middle delete = %s, want not_newest", raw)
	}

	// Remove v3 -> succeeds.
	var afterV3 model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+v3ID, s.userID,
		fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &afterV3); err != nil {
		t.Fatal(err)
	}
	// Already retired v3 -> 404.
	s.request(t, http.MethodDelete, segPath+"/versions/"+v3ID, s.userID,
		fmt.Sprintf(`{"state":%q}`, afterV3.State), http.StatusNotFound)

	// Introduce gap [Oct 10, Oct 20) before v2.
	if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, v1ID, dayAt(dOct10)); err != nil {
		t.Fatal(err)
	}
	s.recalculate(t, seg.ID)
	s.h.processSegmentRecalculationRuns(t.Context())
	if s.effortCountForActivity(t, seg.ID, gapRide) != 0 {
		t.Fatalf("expected 0 efforts for ride inside gap")
	}

	// Remove v2 across the gap -> gap closes, run starts at Oct 10 (prev.valid_until_at), gap ride gets effort on v1!
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	var afterV2 model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID,
		fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &afterV2); err != nil {
		t.Fatal(err)
	}
	var runFrom, runUntil *time.Time
	if err := s.pool.QueryRow(t.Context(), `
		SELECT requested_from_at, requested_until_at FROM segment_recalculation_runs WHERE id = $1
	`, *afterV2.RecalculationRunID).Scan(&runFrom, &runUntil); err != nil {
		t.Fatal(err)
	}
	if runFrom == nil || !runFrom.Equal(dayAt(dOct10)) || runUntil != nil {
		t.Fatalf("gap removal run window = [%v, %v), want [%v, nil)", runFrom, runUntil, dayAt(dOct10))
	}
	s.h.processSegmentRecalculationRuns(t.Context())
	if got := s.effortVersionNumber(t, seg.ID, gapRide); got != 1 {
		t.Fatalf("gap ride after removing v2 = v%d, want v1", got)
	}

	// Only version left (v1) -> no removal field, DELETE returns 422 only_version.
	versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if len(versions.Versions) != 1 || versions.Versions[0].Removal != nil {
		t.Fatalf("single version should not have removal: %+v", versions.Versions)
	}
	raw = s.request(t, http.MethodDelete, segPath+"/versions/"+v1ID, s.userID,
		fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusUnprocessableEntity)
	if err := json.Unmarshal(raw, &prob); err != nil || prob.Code != "segment_version_not_removable" || prob.Reason != "only_version" {
		t.Fatalf("only version delete = %s, want only_version", raw)
	}

	// Recreate v2 on the EXACT same day (dOct20) with comparable=true -> shared leaderboard group with v1.
	s.request(t, http.MethodPut, segPath, s.userID, fmt.Sprintf(`{
		"state":%q,"segment_type_meta":{"surface":"Asphalt"},
		"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":true}
	}`, versions.State, dOct20, zone), http.StatusOK)
	afterRecreate := s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if len(afterRecreate.Versions) != 2 || !afterRecreate.Versions[1].ComparableWithPrevious ||
		afterRecreate.Versions[0].LeaderboardGroupID != afterRecreate.Versions[1].LeaderboardGroupID {
		t.Fatalf("recreated same-day comparable v2 did not share group with v1: %+v", afterRecreate.Versions)
	}
}

// Covers authorization, course types, read-only timelines, route versions
// with own version above, privacy zone + imported route versions,
// and HTTP 404 on scope=version leaderboard for retired versions.
func TestDeleteSegmentVersionAuthCourseTypesAndRoutes_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionRemovalRoutes()
	d2 := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)

	t.Run("auth and access rules plus scope=version 404 after removal", func(t *testing.T) {
		adminID := insertTestUser(t, s.pool)
		sharedUserID := insertTestUser(t, s.pool)
		strangerID := insertTestUser(t, s.pool)
		scope := s.createScope(t, s.userID, []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &sharedUserID, Permission: "view"}})

		var seg struct{ ID string }
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, fmt.Sprintf(`{
			"name":"Auth Segment","segment_type":"standard","visibility":"shared","access_scope_id":%q,
			"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
		}`, scope.ID), http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, d2)), http.StatusOK)

		ownerVersions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		v2ID := ownerVersions.Versions[1].ID
		if ownerVersions.Versions[1].Removal == nil {
			t.Fatal("owner should see removal on newest version")
		}

		// Admin, shared viewer and unauthenticated viewer get NO removal field.
		if adminVersions := s.fetchVersionsBody(t, seg.ID, adminID, true); adminVersions.Versions[1].Removal != nil {
			t.Fatalf("admin saw removal on foreign segment: %+v", adminVersions.Versions[1].Removal)
		}
		if sharedVersions := s.fetchVersionsBody(t, seg.ID, sharedUserID, false); sharedVersions.Versions[1].Removal != nil {
			t.Fatalf("shared viewer saw removal: %+v", sharedVersions.Versions[1].Removal)
		}
		// Unauthenticated GET on public segment has no removal; DELETE without user returns 401.
		req := httptest.NewRequest(http.MethodDelete, segPath+"/versions/"+v2ID, strings.NewReader(`{"state":"x"}`))
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated DELETE = %d, want 401", rec.Code)
		}

		// Check order: stranger -> 404, admin -> 403, shared viewer -> 403, empty/missing state -> 422, stale -> 409.
		s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, strangerID, `{"state":"x"}`, http.StatusNotFound)
		s.requestAs(t, http.MethodDelete, segPath+"/versions/"+v2ID, adminID, true, fmt.Sprintf(`{"state":%q}`, ownerVersions.State), http.StatusForbidden)
		s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, sharedUserID, `{"state":"x"}`, http.StatusForbidden)
		s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID, ``, http.StatusUnprocessableEntity)
		s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID, `{}`, http.StatusUnprocessableEntity)
		stale := s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID, `{"state":"stale"}`, http.StatusConflict)
		if !strings.Contains(string(stale), "segment_changed") {
			t.Fatalf("stale DELETE = %s, want segment_changed", stale)
		}

		// Remove v2 as owner, then verify scope=version leaderboard returns 404.
		s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID, fmt.Sprintf(`{"state":%q}`, ownerVersions.State), http.StatusOK)
		s.request(t, http.MethodGet, segPath+"/leaderboard?scope=version&version_id="+v2ID, s.userID, "", http.StatusNotFound)
	})

	t.Run("course types and read-only timelines", func(t *testing.T) {
		// Read-only (no current version and future version): no removal, 422 segment_versions_read_only.
		for _, tc := range []struct {
			name string
			sql  string
		}{
			{"no current version", `UPDATE segment_versions SET valid_until_at = NOW() - interval '1 hour' WHERE segment_id = $1`},
			{"future version", `INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, created_by)
				SELECT segment_id, 2, track, (NOW() + interval '5 days')::date, NOW() + interval '5 days', created_by FROM segment_versions WHERE segment_id = $1`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
				if _, err := s.pool.Exec(t.Context(), tc.sql, id); err != nil {
					t.Fatal(err)
				}
				versions := s.fetchVersionsBody(t, id, s.userID, false)
				for _, v := range versions.Versions {
					if v.Removal != nil {
						t.Fatalf("%s: unexpected removal on read-only timeline: %+v", tc.name, v.Removal)
					}
				}
				raw := s.request(t, http.MethodDelete, "/api/v1/segments/"+id+"/versions/"+versions.Versions[len(versions.Versions)-1].ID, s.userID,
					fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusUnprocessableEntity)
				if !strings.Contains(string(raw), "segment_versions_read_only") {
					t.Fatalf("%s: DELETE = %s, want segment_versions_read_only", tc.name, raw)
				}
			})
		}

		addSecondVersion := func(t *testing.T, id string) {
			t.Helper()
			if _, err := s.pool.Exec(t.Context(), `INSERT INTO segment_versions (segment_id,version_number,track,valid_from,valid_from_at,created_by,matching_contract_key)
				SELECT segment_id,2,track,CURRENT_DATE-1,now()-interval '1 day',created_by,matching_contract_key FROM segment_versions WHERE segment_id=$1`, id); err != nil {
				t.Fatal(err)
			}
		}

		// Checkpoint course: no removal, 422 without segment_version_not_removable.
		t.Run("checkpoint course", func(t *testing.T) {
			id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
			if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET course_kind = 'checkpoint_sequence' WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET matching_contract_key = 'checkpoint_sequence_v1' WHERE segment_id = $1`, id); err != nil {
				t.Fatal(err)
			}
			addSecondVersion(t, id)
			versions := s.fetchVersionsBody(t, id, s.userID, false)
			if len(versions.Versions) != 2 {
				t.Fatalf("expected two versions, got %d", len(versions.Versions))
			}
			if versions.Versions[1].Removal != nil {
				t.Fatalf("checkpoint had removal: %+v", versions.Versions[1].Removal)
			}
			raw := s.request(t, http.MethodDelete, "/api/v1/segments/"+id+"/versions/"+versions.Versions[1].ID, s.userID,
				fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusUnprocessableEntity)
			if strings.Contains(string(raw), "segment_version_not_removable") {
				t.Fatalf("checkpoint returned segment_version_not_removable: %s", raw)
			}
		})

		// Imported map lift: no removal, 422 segment_lift_managed.
		t.Run("imported map lift", func(t *testing.T) {
			id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
			if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET segment_type = 'lift', osm_lift_id = $2 WHERE id = $1`, id, time.Now().UnixNano()); err != nil {
				t.Fatal(err)
			}
			addSecondVersion(t, id)
			versions := s.fetchVersionsBody(t, id, s.userID, false)
			if len(versions.Versions) != 2 {
				t.Fatalf("expected two versions, got %d", len(versions.Versions))
			}
			if versions.Versions[1].Removal != nil {
				t.Fatalf("imported lift had removal: %+v", versions.Versions[1].Removal)
			}
			raw := s.request(t, http.MethodDelete, "/api/v1/segments/"+id+"/versions/"+versions.Versions[1].ID, s.userID,
				fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusUnprocessableEntity)
			if !strings.Contains(string(raw), "segment_lift_managed") {
				t.Fatalf("imported lift DELETE = %s, want segment_lift_managed", raw)
			}
		})

		// Lap course: allowed, carries removal, removes cleanly.
		t.Run("lap course allowed", func(t *testing.T) {
			var seg struct{ ID string }
			if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{
				"name":"Lap Removal","segment_type":"lap",
				"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[0.002,0],[0.002,0.002],[0,0.002],[0,0]]}"
			}`, http.StatusCreated), &seg); err != nil {
				t.Fatal(err)
			}
			segPath := "/api/v1/segments/" + seg.ID
			s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
				"segment_type_meta":{"surface":"Asphalt"},
				"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":true}
			}`, d2)), http.StatusOK)
			versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
			if versions.Versions[1].Removal == nil || versions.Versions[1].Removal.BlockedReason != "" {
				t.Fatalf("lap v2 removal = %+v, want removable", versions.Versions[1].Removal)
			}
			var removed model.UpdatedSegment
			if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+versions.Versions[1].ID, s.userID,
				fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
				t.Fatal(err)
			}
			if removed.SegmentType != "lap" || removed.ElevationKind != "flat" {
				t.Fatalf("lap after removal = (%q, %q), want (lap, flat)", removed.SegmentType, removed.ElevationKind)
			}
		})
	})

	t.Run("route publication version blocked while own version above is removable", func(t *testing.T) {
		routes := routePublicationRouter(s.h)
		routeID := insertTestRoute(t, s.h, s.userID)
		publish := func(snapshotID, more string) *httptest.ResponseRecorder {
			return performRoutePublicationRequest(t, routes, http.MethodPost, "/api/v1/routes/"+routeID+"/publish-course", `{
				"route_snapshot_id":"`+snapshotID+`","source_route_version":1,"equivalence_decision":"version_specific","visibility":"private",`+more+`}`, s.userID)
		}
		firstRec := publish(createRouteSnapshotViaHandler(t, routes, routeID, s.userID, "rm-route-v1"),
			`"publish_policy":"new_course","compatibility_preset":"standard","operation_id":"rm-route-op-1"`)
		var pub1 PublishRouteCourseResponse
		if firstRec.Code != http.StatusCreated || json.Unmarshal(firstRec.Body.Bytes(), &pub1) != nil {
			t.Fatalf("publish v1 = %d: %s", firstRec.Code, firstRec.Body.String())
		}
		secondRec := publish(createRouteSnapshotViaHandler(t, routes, routeID, s.userID, "rm-route-v2"),
			`"publish_policy":"new_version_same_course","compatibility_preset":"standard","operation_id":"rm-route-op-2",
			"target_publication_id":"`+pub1.PublicationID+`","target_course_segment_id":"`+pub1.CourseSegmentID+`",
			"target_course_segment_version_id":"`+pub1.CourseSegmentVersionID+`"`)
		var pub2 PublishRouteCourseResponse
		if secondRec.Code != http.StatusCreated || json.Unmarshal(secondRec.Body.Bytes(), &pub2) != nil {
			t.Fatalf("publish v2 = %d: %s", secondRec.Code, secondRec.Body.String())
		}

		segID := pub1.CourseSegmentID
		segPath := "/api/v1/segments/" + segID
		t.Cleanup(func() {
			_, _ = s.pool.Exec(context.Background(), `DELETE FROM route_course_publications WHERE course_segment_id = $1`, segID)
			_, _ = s.pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segID)
		})

		// v2 came from route publication -> blocked_reason=from_route, DELETE -> 422 from_route.
		versions := s.fetchVersionsBody(t, segID, s.userID, false)
		v2 := versions.Versions[1]
		if v2.Removal == nil || v2.Removal.BlockedReason != "from_route" {
			t.Fatalf("route v2 removal = %+v, want blocked_reason=from_route", v2.Removal)
		}
		raw := s.request(t, http.MethodDelete, segPath+"/versions/"+v2.ID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusUnprocessableEntity)
		var prob struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &prob); err != nil || prob.Code != "segment_version_not_removable" || prob.Reason != "from_route" {
			t.Fatalf("route v2 DELETE = %s, want from_route", raw)
		}

		// Add an own version v3 on top -> v3 IS removable! Shorten v1 before extending v2 earlier.
		shiftBack := time.Now().UTC().AddDate(0, 0, -3)
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, versions.Versions[0].ID, shiftBack); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET valid_from_at = $2, valid_from = ($2 AT TIME ZONE 'UTC')::date WHERE id = $1`, v2.ID, shiftBack); err != nil {
			t.Fatal(err)
		}
		dOwn := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, segID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, dOwn)), http.StatusOK)

		versions = s.fetchVersionsBody(t, segID, s.userID, false)
		v3 := versions.Versions[2]
		if v3.Removal == nil || v3.Removal.BlockedReason != "" {
			t.Fatalf("own v3 above route v2 removal = %+v, want removable", v3.Removal)
		}
		s.request(t, http.MethodDelete, segPath+"/versions/"+v3.ID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK)
	})

	t.Run("privacy zone and imported route versions", func(t *testing.T) {
		insertActivePrivacyZone(t, s.pool, s.userID, "POINT(0.0018 0)", 250)
		const insideTrack = `{"type":"LineString","coordinates":[[0.0009,0],[0.0027,0]]}`
		const differentTrack = `{"type":"LineString","coordinates":[[0.0009,0],[0.0035,0.0005]]}`

		var seg struct{ ID string }
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, fmt.Sprintf(`{
			"name":"Public In Zone","segment_type":"standard","visibility":"public","privacy_zone_confirmed":true,"geojson_track":%q
		}`, insideTrack), http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID

		// An unchanged line needs no new confirmation.
		if _, err := s.pool.Exec(t.Context(), `DELETE FROM segment_zone_confirmations WHERE segment_id = $1`, seg.ID); err != nil {
			t.Fatal(err)
		}

		// Same line v2 -> removes cleanly with NO zone prompt.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, d2)), http.StatusOK)
		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		s.request(t, http.MethodDelete, segPath+"/versions/"+versions.Versions[1].ID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK)

		// Reversed line -> removes cleanly with NO zone prompt.
		versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
		s.request(t, http.MethodPost, segPath+"/reverse", s.userID, fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK)
		versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
		s.request(t, http.MethodDelete, segPath+"/versions/"+versions.Versions[1].ID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK)

		// Simulated imported route version (no route_course_publications row) with a different course.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, d2)), http.StatusOK)
		versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
		vImportedID := versions.Versions[1].ID
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET track = ST_SetSRID(ST_GeomFromGeoJSON($2), 4326) WHERE id = $1`, vImportedID, differentTrack); err != nil {
			t.Fatal(err)
		}
		versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
		removal := versions.Versions[1].Removal
		if removal == nil || removal.BlockedReason != "" {
			t.Fatalf("imported version: %+v", removal)
		}
		var lengths bool
		for _, c := range removal.Changed {
			if c.Field == "course" && c.Concerns == model.SegmentChangeConcernsWay {
				lengths = c.Old.(float64) > 290 && c.New.(float64) > 199 && c.New.(float64) < 202
			}
		}
		if !lengths {
			t.Fatalf("missing course lengths: %+v", removal)
		}
		path := segPath + "/versions/" + vImportedID
		raw := s.request(t, http.MethodDelete, path, s.userID, fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusConflict)
		if !strings.Contains(string(raw), "segment_publish_privacy_confirmation_required") {
			t.Fatalf("zone: %s", raw)
		}
		s.request(t, http.MethodDelete, path, s.userID, fmt.Sprintf(`{"state":%q,"privacy_zone_confirmed":true}`, versions.State), http.StatusOK)
		var confirmed string
		if err := s.pool.QueryRow(t.Context(), `SELECT segment_version_id FROM segment_zone_confirmations WHERE segment_id=$1`, seg.ID).Scan(&confirmed); err != nil || confirmed != versions.Versions[0].ID {
			t.Fatalf("confirmation: %s, %v", confirmed, err)
		}

		// An identical imported course preserves the name and distance.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
            "segment_type_meta":{"surface":"Asphalt"},
            "version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
        }`, d2)), http.StatusOK)
		vImportedID = s.fetchVersionsBody(t, seg.ID, s.userID, false).Versions[1].ID
		if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET track = ST_SetSRID(ST_GeomFromGeoJSON($2), 4326) WHERE id = $1`, vImportedID, insideTrack); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET name = 'Imported Route Name', distance_m = 432.5 WHERE id = $1`, seg.ID); err != nil {
			t.Fatal(err)
		}
		versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
		if versions.Versions[1].Removal == nil || versions.Versions[1].Removal.BlockedReason != "" {
			t.Fatalf("imported route version with identical line = %+v, want removable", versions.Versions[1].Removal)
		}
		var removed model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodDelete, segPath+"/versions/"+vImportedID, s.userID,
			fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
			t.Fatal(err)
		}
		if removed.Name != "Imported Route Name" || removed.DistanceM == nil || *removed.DistanceM != 432.5 {
			t.Fatalf("imported identical-line removal changed name/distance: (%q, %v)", removed.Name, removed.DistanceM)
		}
	})
}

// Covers failed recalculation run + ride before start with active effort on
// removed version, and shared segment access revocation/restoration.
func TestDeleteSegmentVersionFailedRunAndAccessRevocation_DB(t *testing.T) {
	testTimelineRecovery(t, false)
}

func TestSegmentCourseFailedRunAndAccessRevocation_DB(t *testing.T) {
	testTimelineRecovery(t, true)
}

func testTimelineRecovery(t *testing.T, correct bool) {
	s := courseServer(t)
	want := 1
	if correct {
		want = 3
	}
	replace := func(t *testing.T, s *lapTestServer, path, version, state string) model.UpdatedSegment {
		t.Helper()
		method, url, body := timelineReplacement(correct, path, version, state)
		var result model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, method, url, s.userID, body, http.StatusOK), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	const zone = "UTC"
	dOldStart := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	dNewStart := time.Now().UTC().AddDate(0, 0, -4).Format(time.DateOnly)
	tBeforeNewStart := time.Now().UTC().AddDate(0, 0, -7)
	tAfterNewStart := time.Now().UTC().AddDate(0, 0, -2)
	ridePts := lapRide([][2]float64{{0, 0}, {400, 0}})

	t.Run("failed run leaves no v2 effort and earlier failed ride is included in replacement run", func(t *testing.T) {
		earlyRide := s.rideAt(t, ridePts, tBeforeNewStart)
		lateRide := s.rideAt(t, ridePts, tAfterNewStart)

		var seg struct{ ID string }
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{
			"name":"Failed Run Recovery","segment_type":"trail","bidirectional":true,
			"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
		}`, http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID

		// Create v2 from dOldStart -> both rides match v2.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":false}
		}`, dOldStart, zone)), http.StatusOK)
		s.h.processSegmentRecalculationRuns(t.Context())
		if s.effortVersionNumber(t, seg.ID, earlyRide) != 2 || s.effortVersionNumber(t, seg.ID, lateRide) != 2 {
			t.Fatalf("expected both rides on v2 before start move")
		}

		// Move v2 start forward to dNewStart, but simulate that the earlier run
		// FAILED on earlyRide (so earlyRide still has an active effort on v2 even
		// though started_at < v2.valid_from_at).
		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		v2ID := versions.Versions[1].ID
		var moved model.UpdatedSegment
		if err := json.Unmarshal(s.request(t, http.MethodPatch, segPath+"/versions/"+v2ID, s.userID,
			fmt.Sprintf(`{"state":%q,"valid_from_day":%q,"time_zone":%q}`, versions.State, dNewStart, zone), http.StatusOK), &moved); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(t.Context(), `
			UPDATE segment_recalculation_run_activities SET status = 'failed', processed_at = NOW() WHERE run_id = $1
		`, *moved.RecalculationRunID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(t.Context(), `
			UPDATE segment_recalculation_runs SET status = 'failed', completed_at = NOW() WHERE id = $1
		`, *moved.RecalculationRunID); err != nil {
			t.Fatal(err)
		}

		// Retire v2: earlyRide (started BEFORE v2's start!) MUST be seeded into the
		// replacement run AND its v2 effort superseded immediately.
		versions = s.fetchVersionsBody(t, seg.ID, s.userID, false)
		removed := replace(t, s, segPath, v2ID, versions.State)
		var earlyInRun bool
		if err := s.pool.QueryRow(t.Context(), `
			SELECT EXISTS (
				SELECT 1 FROM segment_recalculation_run_activities
				WHERE run_id = $1 AND activity_id = $2
			)
		`, *removed.RecalculationRunID, earlyRide).Scan(&earlyInRun); err != nil {
			t.Fatal(err)
		}
		if !earlyInRun {
			t.Fatal("ride before removed version start with active v2 effort was missing from replacement recalculation run")
		}

		// Simulate lateRide failing in the replacement run while earlyRide completes.
		if _, err := s.pool.Exec(t.Context(), `
			UPDATE segment_recalculation_run_activities
			SET status = 'failed', processed_at = NOW()
			WHERE run_id = $1 AND activity_id = $2
		`, *removed.RecalculationRunID, lateRide); err != nil {
			t.Fatal(err)
		}
		s.h.processSegmentRecalculationRuns(t.Context())

		if got := s.effortVersionNumber(t, seg.ID, earlyRide); got != 1 {
			t.Fatalf("earlyRide after replacement run = v%d, want v1", got)
		}
		if c := s.effortCountForActivity(t, seg.ID, lateRide); c != 0 {
			t.Fatalf("failed lateRide still had %d active effort(s), want 0", c)
		}
		// User triggers own recompute to recover the late ride.
		s.request(t, http.MethodPost, segPath+"/recompute", s.userID,
			fmt.Sprintf(`{"operation_id":%q}`, uuid.NewString()), http.StatusAccepted)
		s.h.processSegmentRecalculationRuns(t.Context())
		if got := s.effortVersionNumber(t, seg.ID, lateRide); got != want {
			t.Fatalf("lateRide after user recompute = v%d, want v%d", got, want)
		}
	})

	t.Run("shared segment access revoked during replacement then restored", func(t *testing.T) {
		s := courseServer(t)
		rider := insertTestUser(t, s.pool)
		riderAct := s.rideForUserAt(t, rider, "cycling", "public", ridePts, tAfterNewStart)
		scope := s.createScope(t, s.userID, []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &rider, Permission: "view"}})
		var seg struct{ ID string }
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, fmt.Sprintf(`{
			"name":"Shared Access Removal","segment_type":"trail","visibility":"shared","access_scope_id":%q,
			"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
		}`, scope.ID), http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":%q,"comparable":false}
		}`, dOldStart, zone)), http.StatusOK)
		s.h.processSegmentRecalculationRuns(t.Context())
		if got := s.effortVersionNumber(t, seg.ID, riderAct); got != 2 {
			t.Fatalf("rider effort before revoke = v%d, want v2", got)
		}

		checkObservation := func(want int) {
			t.Helper()
			var count int
			if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM target_activity_observations
				WHERE subject_id=$1 AND activity_id=$2 AND source_type='segment_effort' AND superseded_at IS NULL`, seg.ID, riderAct).Scan(&count); err != nil || count != want {
				t.Fatalf("active observations: %d, want %d, err=%v", count, want, err)
			}
		}

		// Revoke rider's access by making segment private, then retire v2.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, `{"visibility":"private"}`), http.StatusOK)
		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		v2ID := versions.Versions[1].ID
		checkObservation(1)
		removed := replace(t, s, segPath, v2ID, versions.State)
		checkObservation(0)
		var total int
		if removed.RecalculationRunID == nil {
			t.Fatal("missing replacement run")
		}
		if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM segment_recalculation_run_activities WHERE run_id=$1`, *removed.RecalculationRunID).Scan(&total); err != nil || total != 0 {
			t.Fatalf("replacement run includes activities after revocation: %d, err=%v", total, err)
		}
		s.h.processSegmentRecalculationRuns(t.Context())

		// Rider has ZERO active efforts while without access, and was NOT added to the run.
		if c := s.effortCountForActivity(t, seg.ID, riderAct); c != 0 {
			t.Fatalf("revoked rider still had %d active effort(s), want 0", c)
		}
		// Restore access: still no stale v2 effort; rider's own recompute brings back an effort.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false,
			fmt.Sprintf(`{"visibility":"shared","access_scope_id":%q}`, scope.ID)), http.StatusOK)
		if c := s.effortCountForActivity(t, seg.ID, riderAct); c != 0 {
			t.Fatalf("restored rider saw stale effort before recompute: %d", c)
		}
		s.request(t, http.MethodPost, segPath+"/recompute", rider,
			fmt.Sprintf(`{"operation_id":%q}`, uuid.NewString()), http.StatusAccepted)
		s.h.processSegmentRecalculationRuns(t.Context())
		if got := s.effortVersionNumber(t, seg.ID, riderAct); got != want {
			t.Fatalf("restored rider effort after recompute = v%d, want v%d", got, want)
		}
	})
}

func timelineReplacement(correct bool, path, version, state string) (string, string, string) {
	if correct {
		return http.MethodPut, path + "/course", courseBody(state, courseLine("[0.0009,0],[0.0021,0]"), courseCorrection)
	}
	return http.MethodDelete, path + "/versions/" + version, fmt.Sprintf(`{"state":%q}`, state)
}

// Hold the rows the writers need until every operation has reached its lock.
// A second waiter on the same tuple may be queued behind the first one.
func (s *lapTestServer) blockVersionWriters(t *testing.T, segmentID string, activities ...string) func(int) {
	t.Helper()
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `SELECT id FROM segments WHERE id=$1 FOR UPDATE`, segmentID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM activities WHERE id=ANY($1::uuid[]) ORDER BY id FOR UPDATE`, activities); err != nil {
		t.Fatal(err)
	}
	return func(want int) {
		t.Helper()
		var waiting int
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			err := s.pool.QueryRow(ctx, `WITH RECURSIVE blocked(pid) AS (
				SELECT $1::int
				UNION
				SELECT a.pid FROM pg_stat_activity a JOIN blocked b ON b.pid=ANY(pg_blocking_pids(a.pid))
				WHERE a.datname=current_database() AND a.wait_event_type='Lock'
			) SELECT count(*)-1 FROM blocked`, int64(tx.Conn().PgConn().PID())).Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
			if waiting >= want {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if waiting < want {
			t.Errorf("only %d of %d concurrent writers reached their locks", waiting, want)
		}
	}
}

// Covers delayed retries after reverse+remove, double delete, concurrent remove
// with edit, multi-activity delete, account purge (viewer & non-viewer), and
// running recalculation run.
func TestDeleteSegmentVersionConcurrencyAndRetries_DB(t *testing.T) {
	s := courseServer(t)

	send := func(method, path, userID, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		return rec.Code
	}

	d2 := time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)
	ridePts := lapRide([][2]float64{{0, 0}, {400, 0}})
	rideTime := time.Now().UTC().AddDate(0, 0, -2)

	t.Run("reverse remove delayed reverse retry and double delete return 409", func(t *testing.T) {
		id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
		segPath := "/api/v1/segments/" + id
		initial := s.fetchVersionsBody(t, id, s.userID, false)

		// Reverse using initial state, then remove the reversed version.
		s.request(t, http.MethodPost, segPath+"/reverse", s.userID, fmt.Sprintf(`{"state":%q}`, initial.State), http.StatusOK)
		afterRev := s.fetchVersionsBody(t, id, s.userID, false)
		v2ID := afterRev.Versions[1].ID
		s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID, fmt.Sprintf(`{"state":%q}`, afterRev.State), http.StatusOK)

		// Delayed retry of Reverse with initial state -> 409 segment_changed (not re-creating v2!).
		retryRaw := s.request(t, http.MethodPost, segPath+"/reverse", s.userID, fmt.Sprintf(`{"state":%q}`, initial.State), http.StatusConflict)
		if !strings.Contains(string(retryRaw), "segment_changed") {
			t.Fatalf("delayed reverse retry = %s, want segment_changed", retryRaw)
		}
		// Second DELETE with same afterRev.State -> 409 segment_changed (not 404 or removing v1!).
		secondDel := s.request(t, http.MethodDelete, segPath+"/versions/"+v2ID, s.userID, fmt.Sprintf(`{"state":%q}`, afterRev.State), http.StatusConflict)
		if !strings.Contains(string(secondDel), "segment_changed") {
			t.Fatalf("double delete = %s, want segment_changed", secondDel)
		}
		after := s.fetchVersionsBody(t, id, s.userID, false)
		if len(after.Versions) != 1 {
			t.Fatalf("versions after retries = %d, want 1", len(after.Versions))
		}
	})

	race := func(t *testing.T, correct, edit bool) {
		id := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})
		segPath := "/api/v1/segments/" + id
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, id, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, d2)), http.StatusOK)
		versions := s.fetchVersionsBody(t, id, s.userID, false)
		v2ID := versions.Versions[1].ID

		method, path, body := timelineReplacement(correct, segPath, v2ID, versions.State)
		release := s.blockVersionWriters(t, id)
		codes := make([]int, 2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			codes[0] = send(method, path, s.userID, body)
		}()
		go func() {
			defer wg.Done()
			<-start
			if !edit {
				codes[1] = send(http.MethodDelete, segPath+"/versions/"+v2ID, s.userID, fmt.Sprintf(`{"state":%q}`, versions.State))
				return
			}
			codes[1] = send(http.MethodPut, segPath, s.userID, fmt.Sprintf(`{
				"state":%q,"segment_type_meta":{"surface":"Pflaster"},"version_change":{"kind":"correction"}
			}`, versions.State))
		}()
		close(start)
		release(2)
		wg.Wait()
		slices.Sort(codes)
		if !slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}) {
			t.Fatalf("concurrent write statuses = %v, want [200 409]", codes)
		}
	}
	t.Run("remove and edit", func(t *testing.T) { race(t, false, true) })
	t.Run("correct and edit", func(t *testing.T) { race(t, true, true) })
	t.Run("correct and remove", func(t *testing.T) { race(t, true, false) })

	cleanup := func(t *testing.T, correct bool) {
		viewerRider := insertTestUser(t, s.pool)
		revokedRider := insertTestUser(t, s.pool)
		scope := s.createScope(t, s.userID, []model.ObjectAccessGrantInput{
			{PrincipalKind: "user", PrincipalUserID: &viewerRider, Permission: "view"},
			{PrincipalKind: "user", PrincipalUserID: &revokedRider, Permission: "view"},
		})

		// Create several activities for owner, viewerRider and revokedRider.
		ownerActs := []string{
			s.rideForUserAt(t, s.userID, "cycling", "public", ridePts, rideTime.AddDate(0, 0, -10)),
			s.rideForUserAt(t, s.userID, "cycling", "public", ridePts, rideTime.AddDate(0, 0, -9)),
			s.rideForUserAt(t, s.userID, "cycling", "public", ridePts, rideTime.Add(2*time.Hour)),
		}
		viewerAct := s.rideForUserAt(t, viewerRider, "cycling", "public", ridePts, rideTime.Add(3*time.Hour))
		revokedAct := s.rideForUserAt(t, revokedRider, "cycling", "public", ridePts, rideTime.Add(4*time.Hour))

		var seg struct{ ID string }
		if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, fmt.Sprintf(`{
			"name":"Concurrent Cleanup","segment_type":"trail","visibility":"shared","access_scope_id":%q,
			"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
		}`, scope.ID), http.StatusCreated), &seg); err != nil {
			t.Fatal(err)
		}
		segPath := "/api/v1/segments/" + seg.ID
		s.recalculate(t, seg.ID) // Establish v1 efforts before the window of the follow-up.
		s.request(t, http.MethodPut, segPath, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
			"segment_type_meta":{"surface":"Asphalt"},
			"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
		}`, d2)), http.StatusOK)
		s.h.processSegmentRecalculationRuns(t.Context())
		if s.effortVersionNumber(t, seg.ID, revokedAct) != 2 || s.effortVersionNumber(t, seg.ID, viewerAct) != 2 {
			t.Fatalf("expected active v2 efforts before concurrent operations")
		}

		// Revoke revokedRider's access so they are a non-viewer with an active v2 effort.
		if _, err := s.pool.Exec(t.Context(), `
			UPDATE object_access_grants SET revoked_at = NOW()
			WHERE access_scope_id = $1 AND principal_user_id = $2
		`, scope.ID, revokedRider); err != nil {
			t.Fatal(err)
		}
		// The multi-delete targets two v1 rides outside the removal window.
		for _, id := range ownerActs[:2] {
			if got := s.effortVersionNumber(t, seg.ID, id); got != 1 {
				t.Fatalf("outside ride: v%d, want v1", got)
			}
		}
		runID, total, err := s.h.DB.SeedSegmentRecalculationRun(t.Context(), s.userID, database.SegmentRecalculationScope{
			SegmentID: seg.ID, Audience: database.SegmentUser(s.userID), OperationID: uuid.NewString(), FromAt: &rideTime,
		}, "concurrent recalculation", nil)
		if err != nil || total != 1 {
			t.Fatalf("seed concurrent run: total=%d err=%v", total, err)
		}
		claim, err := s.h.DB.ClaimNextSegmentRecalculationActivity(t.Context(), s.h.DB.WorkerID(), 5*time.Minute)
		if err != nil || claim == nil || claim.RunID != runID || claim.ActivityID != ownerActs[2] {
			t.Fatalf("claim concurrent run: %+v err=%v", claim, err)
		}

		// Soft-delete both rider accounts so DeleteUserData can purge them concurrently.
		if _, err := s.pool.Exec(t.Context(), `UPDATE users SET deleted_at = NOW() WHERE id = ANY($1::uuid[])`, []string{viewerRider, revokedRider}); err != nil {
			t.Fatal(err)
		}

		versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
		v2ID := versions.Versions[1].ID

		release := s.blockVersionWriters(t, seg.ID, ownerActs[0], ownerActs[1], viewerAct, revokedAct)
		start := make(chan struct{})
		errs := make(chan error, 5)
		var wg sync.WaitGroup
		wg.Add(5)
		go func() {
			defer wg.Done()
			<-start
			method, path, body := timelineReplacement(correct, segPath, v2ID, versions.State)
			if code := send(method, path, s.userID, body); code != http.StatusOK {
				errs <- fmt.Errorf("timeline edit returned %d, want 200", code)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			if deleted, err := s.h.DB.DeleteActivities(t.Context(), s.userID, ownerActs[:2]); err != nil || deleted != 2 {
				errs <- fmt.Errorf("DeleteActivities: deleted=%d err=%v", deleted, err)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			if err := s.h.DB.DeleteUserData(t.Context(), viewerRider, nil); err != nil {
				errs <- fmt.Errorf("DeleteUserData viewer: %w", err)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			if err := s.h.DB.DeleteUserData(t.Context(), revokedRider, nil); err != nil {
				errs <- fmt.Errorf("DeleteUserData non-viewer: %w", err)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			s.h.processSegmentRecalculationActivity(t.Context(), *claim)
		}()
		close(start)
		release(5)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}

		// Finish any newly queued recalculation work and verify clean final state.
		s.h.processSegmentRecalculationRuns(t.Context())
		want := 1
		if correct {
			want = 3
		}
		if got := s.effortVersionNumber(t, seg.ID, ownerActs[2]); got != want {
			t.Fatalf("remaining owner ride = v%d, want v%d", got, want)
		}
		var activeOnV2 int
		if err := s.pool.QueryRow(t.Context(), `
			SELECT COUNT(*) FROM segment_efforts WHERE segment_version_id = $1 AND superseded_at IS NULL
		`, v2ID).Scan(&activeOnV2); err != nil {
			t.Fatal(err)
		}
		if activeOnV2 != 0 {
			t.Fatalf("active efforts on removed v2 after concurrent race = %d, want 0", activeOnV2)
		}
	}
	t.Run("remove during activity deletion, account purge and recalculation", func(t *testing.T) { cleanup(t, false) })
	t.Run("correct during activity deletion, account purge and recalculation", func(t *testing.T) { cleanup(t, true) })
}

// An older ride outside the removal window can be locked while its missing
// observation is rebuilt. The committed removal must still start its worker.
func TestDeleteSegmentVersionWithLockedObservation_DB(t *testing.T) {
	s := newLapTestServer(t)
	s.mountVersionRemovalRoutes()
	ctx := t.Context()
	points := lapRide([][2]float64{{0, 0}, {400, 0}})
	now := time.Now().UTC()
	early := s.rideForUserAt(t, s.userID, "cycling", "public", points, now.AddDate(0, 0, -8))
	late := s.rideForUserAt(t, s.userID, "cycling", "public", points, now.AddDate(0, 0, -2))
	var seg struct{ ID string }
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{
		"name":"Observation refresh","segment_type":"trail","visibility":"public",
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"
	}`, http.StatusCreated), &seg); err != nil {
		t.Fatal(err)
	}
	s.recalculate(t, seg.ID)
	path := "/api/v1/segments/" + seg.ID
	s.request(t, http.MethodPut, path, s.userID, withSegmentStateJSON(t, s.h, seg.ID, s.userID, false, fmt.Sprintf(`{
		"segment_type_meta":{"surface":"Asphalt"},
		"version_change":{"kind":"changed_since","valid_from_day":%q,"time_zone":"UTC","comparable":false}
	}`, now.AddDate(0, 0, -5).Format(time.DateOnly))), http.StatusOK)
	s.h.processSegmentRecalculationRuns(ctx)
	versions := s.fetchVersionsBody(t, seg.ID, s.userID, false)
	if s.effortVersionNumber(t, seg.ID, early) != 1 || s.effortVersionNumber(t, seg.ID, late) != 2 {
		t.Fatal("expected rides on both versions")
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM target_activity_observations
		WHERE subject_id=$1 AND activity_id=$2 AND source_type='segment_effort' AND superseded_at IS NULL`, seg.ID, early)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove one observation: %v, %v", tag, err)
	}
	holder, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background()) //nolint:errcheck
	if _, err := holder.Exec(ctx, `SELECT id FROM activities WHERE id=$1 FOR UPDATE`, early); err != nil {
		t.Fatal(err)
	}

	// Only the DELETE may start the worker. Do not drain the queue manually.
	shutdown.Reset()
	t.Cleanup(shutdown.Reset)
	var removed model.UpdatedSegment
	if err := json.Unmarshal(s.request(t, http.MethodDelete, path+"/versions/"+versions.Versions[1].ID, s.userID,
		fmt.Sprintf(`{"state":%q}`, versions.State), http.StatusOK), &removed); err != nil {
		t.Fatal(err)
	}
	if removed.ID != seg.ID || removed.RecalculationRunID == nil || removed.EffortCount != 1 {
		t.Fatalf("missing segment, count or run in removal response: %+v", removed)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	var status string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := s.pool.QueryRow(ctx, `SELECT status FROM segment_recalculation_runs WHERE id=$1`, *removed.RecalculationRunID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "completed" || status == "failed" {
			break
		}
	}
	if status != "completed" {
		t.Fatalf("automatically started run: %s", status)
	}
	var observations, matched int
	if err := s.pool.QueryRow(ctx, `SELECT count(*),count(DISTINCT se.rank_overall)
		FROM target_activity_observations o
		LEFT JOIN segment_efforts se ON se.id::text=o.source_id AND se.superseded_at IS NULL
		  AND se.segment_version_id=$2 AND se.activity_id=o.activity_id AND se.rank_overall IN (1,2)
		WHERE o.subject_id=$1 AND o.source_type='segment_effort' AND o.superseded_at IS NULL`, seg.ID, versions.Versions[0].ID).Scan(&observations, &matched); err != nil || observations != 2 || matched != 2 {
		t.Fatalf("active observations=%d, matching v1 ranks=%d, want 2 each: %v", observations, matched, err)
	}
}

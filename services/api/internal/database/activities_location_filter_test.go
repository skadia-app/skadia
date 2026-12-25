package database

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestBuildFilterSQLParenthesisesMissingLocation(t *testing.T) {
	hasLocation := false
	clause, args := buildFilterSQL(model.ActivityFilters{
		SportTypes:  []string{"hiking"},
		HasLocation: &hasLocation,
		Search:      "summit",
	}, 1)

	if !strings.Contains(clause, "((location_lat IS NULL OR location_lng IS NULL))") {
		t.Fatalf("missing-location condition is not parenthesised: %q", clause)
	}
	if !strings.HasPrefix(clause, "AND (sport_type = ANY($2)) AND (") {
		t.Fatalf("conditions are not individually wrapped: %q", clause)
	}
	if len(args) != 2 || args[1] != "summit" {
		t.Fatalf("args = %#v, want sport types and search term", args)
	}
}

func TestBuildFilterSQLWrapsEveryCondition(t *testing.T) {
	hasLocation := true
	isIndoor := false
	clause, _ := buildFilterSQL(model.ActivityFilters{
		HasLocation:    &hasLocation,
		IsIndoor:       &isIndoor,
		ExcludeDevices: []uuid.UUID{uuid.New()},
	}, 1)

	want := "AND (is_indoor = $2) AND (location_lat IS NOT NULL AND location_lng IS NOT NULL) AND ((recording_device_id IS NULL"
	if !strings.HasPrefix(clause, want) {
		t.Fatalf("clause = %q, want prefix %q", clause, want)
	}
}

// TestListActivitiesMissingLocationFilterStaysUserScoped guards the
// has_location=false filter: its OR must not escape the user_id and
// visibility predicates of the list and count queries, on the first page
// and on every cursor path.
func TestListActivitiesMissingLocationFilterStaysUserScoped(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	userA := insertTestUser(t, db)
	userB := insertTestUser(t, db)

	token := "locfilter-" + uuid.NewString()[:8]
	type activitySeed struct {
		userID         string
		sportType      string
		label          string
		lat, lng       *float64
		distanceM      *float64
		parentID       *string
		groupSecondary bool
	}
	insertActivity := func(s activitySeed) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities
				(user_id, sport_type, title, started_at, location_lat, location_lng,
				 distance_m, parent_id, is_group_secondary)
			VALUES ($1, $2, $3, now(), $4, $5, $6, $7, $8)
			RETURNING id`,
			s.userID, s.sportType, token+" "+s.label, s.lat, s.lng,
			s.distanceM, s.parentID, s.groupSecondary,
		).Scan(&id); err != nil {
			t.Fatalf("insert activity %q: %v", s.label, err)
		}
		return id
	}
	lat, lng, distance := 46.5, 8.0, 1000.0

	// User A, visible and without a location: expected in every result.
	aNoLoc := insertActivity(activitySeed{userID: userA, sportType: "hiking", label: "a-no-location", distanceM: &distance})
	aCyclingNoLoc := insertActivity(activitySeed{userID: userA, sportType: "cycling", label: "a-cycling-lat-only", lat: &lat})
	aRunningNoLoc := insertActivity(activitySeed{userID: userA, sportType: "running", label: "a-running-no-location"})
	// User A, visible but located: excluded by the filter.
	aMerged := insertActivity(activitySeed{userID: userA, sportType: "hiking", label: "a-fusion-merged", lat: &lat, lng: &lng})
	// User A, hidden and without a location (lng IS NULL, so an unscoped OR
	// branch would return them): a multisport part, a group secondary and a
	// fusion source.
	insertActivity(activitySeed{userID: userA, sportType: "hiking", label: "a-part", parentID: &aNoLoc})
	insertActivity(activitySeed{userID: userA, sportType: "hiking", label: "a-group-secondary", groupSecondary: true})
	aFusionSource := insertActivity(activitySeed{userID: userA, sportType: "hiking", label: "a-fusion-source"})
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3)`, aMerged, aFusionSource, userA); err != nil {
		t.Fatalf("insert fusion membership: %v", err)
	}
	// User B, without a location: must never reach user A.
	insertActivity(activitySeed{userID: userB, sportType: "hiking", label: "b-no-location"})
	insertActivity(activitySeed{userID: userB, sportType: "hiking", label: "b-lat-only", lat: &lat})

	describe := func(activities []model.Activity) []string {
		out := make([]string, 0, len(activities))
		for _, a := range activities {
			title := ""
			if a.Title != nil {
				title = *a.Title
			}
			out = append(out, a.ID+" ("+title+")")
		}
		return out
	}
	assertIDs := func(t *testing.T, got []model.Activity, want []string) {
		t.Helper()
		ids := make([]string, 0, len(got))
		for _, a := range got {
			ids = append(ids, a.ID)
		}
		slices.Sort(ids)
		want = slices.Clone(want)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("activities = %v, want ids %v", describe(got), want)
		}
	}

	hasLocation := false
	allNoLoc := []string{aNoLoc, aCyclingNoLoc, aRunningNoLoc}
	cases := []struct {
		name    string
		filters model.ActivityFilters
		want    []string
	}{
		{
			name:    "alone",
			filters: model.ActivityFilters{HasLocation: &hasLocation},
			want:    allNoLoc,
		},
		{
			name:    "with preceding sport filter",
			filters: model.ActivityFilters{HasLocation: &hasLocation, SportTypes: []string{"hiking"}},
			want:    []string{aNoLoc},
		},
		{
			name:    "with following search filter",
			filters: model.ActivityFilters{HasLocation: &hasLocation, Search: token},
			want:    allNoLoc,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			list, err := db.ListActivities(ctx, userA, "", 100, "started_at", "desc", tc.filters)
			if err != nil {
				t.Fatalf("ListActivities: %v", err)
			}
			assertIDs(t, list.Activities, tc.want)
			if list.Total != len(tc.want) {
				t.Fatalf("total = %d, want %d", list.Total, len(tc.want))
			}
		})
	}

	// Page through with limit 1. started_at covers the timestamp cursor;
	// distance_m (one value, two NULLs, NULLS LAST) covers the numeric and
	// the NULL cursor.
	for _, sortBy := range []string{"started_at", "distance_m"} {
		t.Run("cursor pages sorted by "+sortBy, func(t *testing.T) {
			filters := model.ActivityFilters{HasLocation: &hasLocation}
			var seen []model.Activity
			var totals []int
			cursor := ""
			for page := 0; ; page++ {
				if page > len(allNoLoc) {
					t.Fatalf("more pages than expected activities; seen %v", describe(seen))
				}
				list, err := db.ListActivities(ctx, userA, cursor, 1, sortBy, "desc", filters)
				if err != nil {
					t.Fatalf("ListActivities page %d: %v", page, err)
				}
				seen = append(seen, list.Activities...)
				totals = append(totals, list.Total)
				if list.NextCursor == "" {
					break
				}
				cursor = list.NextCursor
			}
			assertIDs(t, seen, allNoLoc)
			for page, total := range totals {
				if total != len(allNoLoc) {
					t.Fatalf("page %d total = %d, want %d", page, total, len(allNoLoc))
				}
			}
		})
	}
}

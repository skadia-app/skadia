package dataimport

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// An export from before legs were kept out of recording groups must still
// import completely: the leg stays with its multisport activity and leaves the
// group, whether or not enough other recordings remain in it.
func TestImportReleasesMultisportLegsFromGroups(t *testing.T) {
	for _, tc := range []struct {
		name        string
		others      []string
		legPrimary  bool
		choice      string
		wantMembers int
	}{
		{name: "group stays", others: []string{"first", "second"}, choice: "user", wantMembers: 2},
		{name: "group dissolves", others: []string{"first"}, choice: "user", wantMembers: 0},
		{name: "leg was the primary", others: []string{"first", "second"}, legPrimary: true, choice: "user", wantMembers: 2},
		{name: "automatic primary", others: []string{"first"}, choice: "auto", wantMembers: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := testDB(t)
			userID := createTestUser(t, pool)
			srcUser, group, parent, leg, bike := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			start := time.Date(2026, 5, 9, 6, 0, 0, 0, time.UTC)
			activity := func(id, title string, parentID any, secondary bool) map[string]any {
				return map[string]any{
					"id": id, "user_id": srcUser, "title": title, "sport_type": "cycling", "parent_id": parentID,
					"is_group_secondary": secondary, "distance_m": 1000,
					"started_at": start.Format(time.RFC3339), "ended_at": start.Add(time.Hour).Format(time.RFC3339),
				}
			}
			activities := []map[string]any{activity(parent, "parent", nil, false), activity(leg, "leg", parent, !tc.legPrimary)}
			members := []map[string]any{{"group_id": group, "activity_id": leg, "is_fused": false}}
			assign := func(id string) map[string]any {
				return map[string]any{"id": uuid.NewString(), "user_id": srcUser, "activity_id": id, "gear_id": bike,
					"role_key": "primary", "source": "import"}
			}
			assignments := []map[string]any{assign(leg)}
			var primary string
			for _, title := range tc.others {
				id := uuid.NewString()
				if primary == "" {
					primary = id
				}
				activities = append(activities, activity(id, title, nil, tc.legPrimary || len(activities) > 2))
				members = append(members, map[string]any{"group_id": group, "activity_id": id, "is_fused": false})
				assignments = append(assignments, assign(id))
			}
			if tc.legPrimary {
				primary = leg
			}
			src := openZipSource(t, buildExportZip(t, zipBuildOpts{
				columns: map[string][]string{
					"gear":                      {"id", "user_id", "name", "type", "scope", "status", "total_distance_m"},
					"recording_groups":          {"id", "user_id", "sport_type", "primary_activity_id", "primary_choice"},
					"activities":                {"id", "user_id", "title", "sport_type", "started_at", "ended_at", "parent_id", "is_group_secondary", "distance_m"},
					"activity_gear_assignments": {"id", "user_id", "activity_id", "gear_id", "role_key", "source"},
					"recording_group_members":   {"group_id", "activity_id", "is_fused"},
				},
				gear: []map[string]any{{"id": bike, "user_id": srcUser, "name": "bike", "type": "bike", "scope": "bike",
					"status": "active", "total_distance_m": 1000}},
				activities: activities,
				extraFiles: map[string][]byte{
					"data/recording_groups.json": mustMarshalJSON(t, []map[string]any{{
						"id": group, "user_id": srcUser, "sport_type": "cycling",
						"primary_activity_id": primary, "primary_choice": tc.choice,
					}}),
					"data/recording_group_members.json":   mustMarshalJSON(t, members),
					"data/activity_gear_assignments.json": mustMarshalJSON(t, assignments),
				},
			}))
			result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: src, TargetUserID: userID})
			if err != nil {
				t.Fatalf("RunImport: %v", err)
			}
			if !slices.ContainsFunc(result.Warnings, func(w string) bool {
				return strings.Contains(w, "part of a multisport activity: 1.")
			}) {
				t.Errorf("warnings = %q, want the released leg", result.Warnings)
			}
			// The import leaves the counting to the job it starts.
			db := &database.DB{Pool: pool}
			if job, err := db.ClaimUserLeaseJob(t.Context(), "test-worker", userID, []string{database.JobTypeCountingRefresh}, time.Minute); err != nil || job == nil {
				t.Fatalf("counting refresh job = %v, %v; want one", job, err)
			}
			batch, err := db.LoadCountingBatch(t.Context(), userID, 100)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.RefreshCountingGear(t.Context(), userID, batch); err != nil {
				t.Fatal(err)
			}
			var parentTitle string
			var gearDistance float64
			var legSecondary bool
			var legMemberships, memberCount, counted, queued int
			if err := pool.QueryRow(t.Context(), `
				SELECT p.title, l.is_group_secondary,
				       (SELECT count(*) FROM recording_group_members m WHERE m.activity_id = l.id),
				       (SELECT count(*) FROM recording_group_members m JOIN activities a ON a.id = m.activity_id WHERE a.user_id = $1),
				       (SELECT count(*) FROM skadia_activity_recordings r WHERE r.user_id = $1 AND NOT r.is_secondary),
				       (SELECT count(*) FROM activity_derived_recompute_queue q JOIN activities a ON a.id = q.activity_id WHERE a.user_id = $1 AND q.recheck_totals),
				       (SELECT total_distance_m FROM gear WHERE user_id = $1)
				  FROM activities l JOIN activities p ON p.id = l.parent_id
				 WHERE l.user_id = $1 AND l.title = 'leg'`, userID,
			).Scan(&parentTitle, &legSecondary, &legMemberships, &memberCount, &counted, &queued, &gearDistance); err != nil {
				t.Fatalf("load imported leg: %v", err)
			}
			if parentTitle != "parent" || legSecondary || legMemberships != 0 || memberCount != tc.wantMembers || counted != 3 {
				t.Errorf("leg of %q, secondary %v, in %d groups; %d members, %d counted recordings; want parent, false, 0, %d, 3",
					parentTitle, legSecondary, legMemberships, memberCount, counted, tc.wantMembers)
			}
			// The export counted one recording of the group, now the leg counts too.
			if gearDistance != 2000 {
				t.Errorf("gear distance = %v, want 2000", gearDistance)
			}
			if want := len(tc.others) + 1; queued != want {
				t.Errorf("%d queued re-checks, want %d: the leg and its former group", queued, want)
			}
		})
	}
}

// An export from before one virtual leg was no longer enough carries multisport
// activities that are virtual although a leg was outdoors. The import corrects
// them; a whole of only virtual legs and a single activity stay as they are.
func TestImportCorrectsMixedVirtualMultisport(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	srcUser, mixed, virtual := uuid.NewString(), uuid.NewString(), uuid.NewString()
	start := time.Date(2026, 5, 9, 6, 0, 0, 0, time.UTC).Format(time.RFC3339)
	activity := func(id, title string, parentID any, isVirtual bool) map[string]any {
		return map[string]any{
			"id": id, "user_id": srcUser, "title": title, "sport_type": "cycling", "started_at": start,
			"parent_id": parentID, "is_virtual": isVirtual, "exclude_from_heatmap": isVirtual,
		}
	}
	src := openZipSource(t, buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at", "parent_id", "is_virtual", "exclude_from_heatmap"},
		},
		activities: []map[string]any{
			activity(mixed, "mixed", nil, true),
			activity(uuid.NewString(), "mixed outdoor leg", mixed, false),
			activity(uuid.NewString(), "mixed virtual leg", mixed, true),
			activity(virtual, "all virtual", nil, true),
			activity(uuid.NewString(), "all virtual leg", virtual, true),
			activity(uuid.NewString(), "single virtual", nil, true),
		},
	}))
	if _, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	for title, want := range map[string]bool{
		"mixed": false, "mixed outdoor leg": false, "mixed virtual leg": true,
		"all virtual": true, "all virtual leg": true, "single virtual": true,
	} {
		var isVirtual, excluded bool
		if err := pool.QueryRow(t.Context(), `SELECT is_virtual, exclude_from_heatmap FROM activities
			WHERE user_id = $1 AND title = $2`, userID, title).Scan(&isVirtual, &excluded); err != nil {
			t.Fatalf("load %q: %v", title, err)
		}
		if isVirtual != want || excluded != want {
			t.Errorf("%s: virtual %v, left out of the heatmap %v; want %v for both", title, isVirtual, excluded, want)
		}
	}
}

// A fusion source points at its result through parent_id like a leg does, but
// a merge inside a group keeps it as a member. The automatic rule, which runs
// again for the imported group, does not choose it.
func TestImportKeepsFusionSourcesInGroups(t *testing.T) {
	for _, choice := range []string{"user", "auto"} {
		t.Run(choice, func(t *testing.T) {
			pool := testDB(t)
			userID := createTestUser(t, pool)
			srcUser, group, merged, source, other := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			start := time.Date(2026, 5, 9, 6, 0, 0, 0, time.UTC).Format(time.RFC3339)
			activity := func(id, title string, parentID, heartRate any) map[string]any {
				return map[string]any{"id": id, "user_id": srcUser, "title": title, "sport_type": "cycling", "started_at": start, "parent_id": parentID, "avg_heart_rate": heartRate}
			}
			member := func(id string) map[string]any {
				return map[string]any{"group_id": group, "activity_id": id, "is_fused": id == merged}
			}
			src := openZipSource(t, buildExportZip(t, zipBuildOpts{
				columns: map[string][]string{
					"recording_groups":            {"id", "user_id", "sport_type", "primary_activity_id", "primary_choice"},
					"activities":                  {"id", "user_id", "title", "sport_type", "started_at", "parent_id", "avg_heart_rate"},
					"recording_group_members":     {"group_id", "activity_id", "is_fused"},
					"activity_fusion_memberships": {"merged_id", "source_id", "field_key", "user_id"},
				},
				activities: []map[string]any{activity(merged, "merged", nil, nil), activity(source, "source", merged, 140), activity(other, "other", nil, nil)},
				extraFiles: map[string][]byte{
					"data/recording_groups.json": mustMarshalJSON(t, []map[string]any{{"id": group, "user_id": srcUser,
						"sport_type": "cycling", "primary_activity_id": merged, "primary_choice": choice}}),
					"data/recording_group_members.json": mustMarshalJSON(t, []map[string]any{member(merged), member(source), member(other)}),
					"data/activity_fusion_memberships.json": mustMarshalJSON(t, []map[string]any{
						{"merged_id": merged, "source_id": source, "field_key": "gps", "user_id": srcUser}}),
				},
			}))
			if _, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: src, TargetUserID: userID}); err != nil {
				t.Fatalf("RunImport: %v", err)
			}
			var linked, isMember, isPrimary bool
			if err := pool.QueryRow(t.Context(), `SELECT parent_id IS NOT NULL,
				EXISTS (SELECT 1 FROM recording_group_members m WHERE m.activity_id = a.id),
				EXISTS (SELECT 1 FROM recording_groups g WHERE g.primary_activity_id = a.id)
				FROM activities a WHERE user_id = $1 AND title = 'source'`, userID).Scan(&linked, &isMember, &isPrimary); err != nil {
				t.Fatal(err)
			}
			if !linked || !isMember || isPrimary {
				t.Errorf("source linked to its result = %v, member = %v, primary = %v; want true, true, false", linked, isMember, isPrimary)
			}
		})
	}
}

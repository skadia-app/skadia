package handler

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The only recording that is not part of a fusion belongs to a trip that was
// fused before it was imported. It joins the group of the fused activity, or
// forms one with it. A partial recording is only offered in the queue.
func TestFusionQueue_LateRecordingJoinsFusedTrip(t *testing.T) {
	start := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	for _, grouped := range []bool{true, false} {
		for _, partial := range []bool{false, true} {
			t.Run(fmt.Sprintf("grouped=%v partial=%v", grouped, partial), func(t *testing.T) {
				h, db, userID := fusionIncrementalSetup(t)
				ctx := context.Background()
				track := func() string {
					return insertGPSActivityWithTrack(t, db, userID, start, start.Add(time.Hour), 47, 11)
				}
				merged, sourceA, sourceB := track(), track(), track()
				for _, source := range []string{sourceA, sourceB} {
					execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
						VALUES ($1, $2, $3, $4)`, merged, source, map[string]string{sourceA: "gps", sourceB: "heart_rate"}[source], userID)
				}
				before := []string{}
				if grouped {
					before = []string{merged, sourceA, sourceB}
					if _, err := db.CreateRecordingGroup(ctx, userID, before, merged, ""); err != nil {
						t.Fatal(err)
					}
				}
				if found, err := db.HasFusionPartners(ctx, userID); err != nil || found {
					t.Fatalf("a finished fusion alone has partners = %v, %v", found, err)
				}

				var late string
				if partial {
					late = insertPartialRecording(t, db, userID, start, start.Add(30*time.Minute), 47, 11)
				} else {
					// Longer and with more data than the fused activity.
					late = insertGPSActivityWithTrack(t, db, userID, start.Add(-30*time.Second), start.Add(time.Hour), 47, 11)
					execFusionTestSQL(t, db, `UPDATE activities SET avg_temperature_c = 12 WHERE id = $1`, late)
				}
				if found, err := db.HasFusionPartners(ctx, userID); err != nil || !found {
					t.Fatalf("late recording has partners = %v, %v", found, err)
				}
				state, err := db.GetFusionCacheState(ctx, userID)
				if err != nil || !state.Stale {
					t.Fatalf("cache state = %+v, %v, want stale", state, err)
				}
				if synced, err := db.SyncEmptyFusionCandidatesIfUnchanged(ctx, userID, state.InvalidationSeq); err != nil || synced {
					t.Fatalf("cache of a late recording counts as computed without a pass = %v, %v", synced, err)
				}
				runFusionJob(t, h, userID)
				assertFusionCandidatesComplete(t, db, userID, "late recording")

				candidates := storedFusionCandidates(t, db, userID)
				if _, ok := candidates[fusionPairKey(merged, late)]; !ok || len(candidates) != 1 {
					t.Fatalf("candidates = %v, want only the fused activity with the late recording", candidates)
				}
				want := slices.Clone(before)
				if !partial {
					want = append(want, late)
					if !grouped {
						want = append(want, merged)
					}
				}
				group, err := db.GetRecordingGroupForActivity(ctx, merged)
				if err != nil {
					t.Fatal(err)
				}
				got := []string{}
				if group != nil {
					rows, err := db.Pool.Query(ctx, `SELECT activity_id::text FROM recording_group_members WHERE group_id = $1`, group.ID)
					if err != nil {
						t.Fatal(err)
					}
					if got, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
						t.Fatal(err)
					}
					if *group.PrimaryActivityID != merged {
						t.Errorf("primary = %s, want the fused activity", *group.PrimaryActivityID)
					}
					var hidden bool
					if err := db.Pool.QueryRow(ctx, `SELECT is_group_secondary FROM activities WHERE id = $1`, merged).Scan(&hidden); err != nil || hidden {
						t.Errorf("the fused activity is hidden = %v, %v", hidden, err)
					}
				}
				slices.Sort(want)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("group members = %v, want %v", got, want)
				}
				memberships, err := db.GetFusionMembershipsForMerged(ctx, merged)
				if err != nil || len(memberships) != 2 {
					t.Errorf("fusion memberships = %v, %v, want the two sources", memberships, err)
				}
				if grouped && !partial {
					if _, err := db.ReleaseRecordings(ctx, userID, group.ID, got, []string{late}); err != nil {
						t.Fatal(err)
					}
					runFusionJob(t, h, userID)
					if again, err := db.GetRecordingGroupForActivity(ctx, late); err != nil || again != nil {
						t.Fatalf("released recording regrouped: %v %v", again, err)
					}
					if !storedFusionCandidates(t, db, userID)[fusionPairKey(merged, late)].Dismissed {
						t.Fatal("released pair reopened")
					}
				}
			})
		}
	}
}

// A dismissal concerns the trip, not only the two files: a recording that was
// dismissed for a source does not get into a group with the result.
func TestFusionQueue_DismissalOutlivesMerge(t *testing.T) {
	start := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	h, db, userID := fusionIncrementalSetup(t)
	ctx := context.Background()
	track := func() string {
		return insertGPSActivityWithTrack(t, db, userID, start, start.Add(time.Hour), 47, 11)
	}
	a, b, other := track(), track(), track()
	runFusionJob(t, h, userID)
	group, err := db.GetRecordingGroupForActivity(ctx, other)
	if err != nil || group == nil {
		t.Fatalf("group = %v, %v", group, err)
	}
	if err := db.DissolveRecordingGroup(ctx, userID, group.ID); err != nil {
		t.Fatal(err)
	}

	merged := track()
	for source, field := range map[string]string{a: "gps", b: "heart_rate"} {
		execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			VALUES ($1, $2, $3, $4)`, merged, source, field, userID)
		if err := db.DeleteFusionCandidatesForActivity(ctx, source); err != nil {
			t.Fatal(err)
		}
	}
	runFusionJob(t, h, userID)
	if group, err := db.GetRecordingGroupForActivity(ctx, other); err != nil || group != nil {
		t.Errorf("the dismissed recording was grouped with the result: %+v, %v", group, err)
	}
	queue, err := db.GetCachedFusionCandidates(ctx, userID, 10)
	if err != nil || len(queue) != 1 || fusionPairKey(queue[0].ActivityIDA, queue[0].ActivityIDB) != fusionPairKey(merged, other) {
		t.Errorf("queue = %+v, %v, want the pair for the user to decide", queue, err)
	}

	// The dismissal concerns this pair only: a further recording of the trip is
	// grouped, with one of the two.
	further := track()
	runFusionJob(t, h, userID)
	groups, err := db.GetRecordingGroupsForActivities(ctx, []string{merged, other, further})
	if err != nil || groups[further] == nil {
		t.Fatalf("the further recording is in no group: %v, %v", groups, err)
	}
	if groups[merged] != nil && groups[other] != nil {
		t.Errorf("groups = %+v, want only one of the dismissed pair with the further recording", groups)
	}
}

package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// primaryRuleActivity describes a synthetic activity for the automatic
// primary rule. spanS < 0 means no ended_at (no covered time).
type primaryRuleActivity struct {
	spanS     int
	distanceM float64
	richness  int // number of the six richness fields that are set (0..6)
	createdAt time.Duration
}

// primaryChoiceTestDB opens the test database. Group mutations schedule
// detached gear and heatmap refreshes (shutdown.Go); the cleanup cancels and
// waits for them before the pool closes.
func primaryChoiceTestDB(t *testing.T) *DB {
	t.Helper()
	db := groupRefreshTestDB(t)
	t.Cleanup(shutdown.Reset)
	return db
}

var primaryRuleBase = time.Date(2026, 3, 14, 8, 0, 0, 0, time.UTC)

// insertPrimaryRuleActivity inserts one synthetic activity. The richness
// fields are set in a fixed order so richness n sets the first n of them.
func insertPrimaryRuleActivity(t *testing.T, db *DB, userID string, a primaryRuleActivity) string {
	t.Helper()
	id := uuid.NewString()
	var endedAt *time.Time
	if a.spanS >= 0 {
		e := primaryRuleBase.Add(time.Duration(a.spanS) * time.Second)
		endedAt = &e
	}
	set := func(i int) bool { return a.richness > i }
	val := func(i int, v float64) *float64 {
		if !set(i) {
			return nil
		}
		return &v
	}
	if _, err := db.Pool.Exec(context.Background(), `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, distance_m,
		                        avg_heart_rate, avg_power_w, has_gps, avg_temperature_c,
		                        avg_cadence, elevation_gain_m, created_at)
		VALUES ($1, $2, 'cycling', $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		id, userID, primaryRuleBase, endedAt, a.distanceM,
		val(0, 140), val(1, 180), set(2), val(3, 18), val(4, 85), val(5, 400),
		primaryRuleBase.Add(a.createdAt),
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return id
}

func pickPrimary(t *testing.T, db *DB, ids []string) string {
	t.Helper()
	var got string
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT fn_recording_group_pick_primary($1::uuid[])::text`, ids,
	).Scan(&got); err != nil {
		t.Fatalf("fn_recording_group_pick_primary: %v", err)
	}
	return got
}

// TestRecordingGroupPrimaryRule covers the automatic rule: covered time first
// (with a tolerance of max(10 %, 120 s)), then field richness, then the longer
// span, then created_at and id. Distance never decides.
func TestRecordingGroupPrimaryRule(t *testing.T) {
	db := primaryChoiceTestDB(t)
	userID := insertGroupRefreshTestUser(t, db)

	cases := []struct {
		name string
		acts []primaryRuleActivity
		want int
	}{
		{
			name: "partial recording with more fields loses to the long recording",
			acts: []primaryRuleActivity{
				{spanS: 600 * 60, distanceM: 20000, richness: 6},
				{spanS: 900 * 60, distanceM: 150000, richness: 3},
			},
			want: 1,
		},
		{
			name: "richer recording at the tolerance limit wins",
			acts: []primaryRuleActivity{
				{spanS: 3600, richness: 3},
				{spanS: 3240, richness: 5}, // 3600 - 10 %
			},
			want: 1,
		},
		{
			name: "richer recording one second beyond the tolerance loses",
			acts: []primaryRuleActivity{
				{spanS: 3600, richness: 3},
				{spanS: 3239, richness: 5},
			},
			want: 0,
		},
		{
			name: "short recordings use the 120 s floor",
			acts: []primaryRuleActivity{
				{spanS: 1000, richness: 3},
				{spanS: 880, richness: 5},
			},
			want: 1,
		},
		{
			name: "short recording beyond the 120 s floor loses",
			acts: []primaryRuleActivity{
				{spanS: 1000, richness: 3},
				{spanS: 879, richness: 5},
			},
			want: 0,
		},
		{
			name: "recording without covered time is not eligible",
			acts: []primaryRuleActivity{
				{spanS: -1, richness: 6},
				{spanS: 3600, richness: 1},
			},
			want: 1,
		},
		{
			name: "without any covered time every member is eligible",
			acts: []primaryRuleActivity{
				{spanS: -1, richness: 2},
				{spanS: -1, richness: 4},
			},
			want: 1,
		},
		{
			name: "equal richness: longer span wins",
			acts: []primaryRuleActivity{
				{spanS: 3500, richness: 4},
				{spanS: 3600, richness: 4},
			},
			want: 1,
		},
		{
			name: "equal richness and span: older row wins",
			acts: []primaryRuleActivity{
				{spanS: 3600, richness: 4, createdAt: time.Hour},
				{spanS: 3600, richness: 4},
			},
			want: 1,
		},
		{
			name: "same duration: a far larger distance does not decide",
			acts: []primaryRuleActivity{
				{spanS: 3600, distanceM: 20000, richness: 4},
				{spanS: 3600, distanceM: 200000, richness: 4, createdAt: time.Minute},
			},
			want: 0,
		},
		{
			name: "slightly longer span wins over a far larger distance",
			acts: []primaryRuleActivity{
				{spanS: 3500, distanceM: 200000, richness: 4},
				{spanS: 3600, distanceM: 20000, richness: 4, createdAt: time.Minute},
			},
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ids := make([]string, len(tc.acts))
			for i, a := range tc.acts {
				ids[i] = insertPrimaryRuleActivity(t, db, userID, a)
			}
			if got := pickPrimary(t, db, ids); got != ids[tc.want] {
				t.Fatalf("picked %s, want member %d (%s)", got, tc.want, ids[tc.want])
			}
		})
	}

	t.Run("ended_at before started_at counts as missing", func(t *testing.T) {
		broken := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 0, richness: 6})
		if _, err := db.Pool.Exec(context.Background(),
			`UPDATE activities SET ended_at = started_at - INTERVAL '1 hour' WHERE id = $1`, broken,
		); err != nil {
			t.Fatalf("break ended_at: %v", err)
		}
		valid := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 600, richness: 1})
		if got := pickPrimary(t, db, []string{broken, valid}); got != valid {
			t.Fatalf("picked %s, want the member with a valid span %s", got, valid)
		}
	})

	t.Run("equal everything: lower id wins", func(t *testing.T) {
		a := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 3600, richness: 2})
		b := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 3600, richness: 2})
		want := min(b, a)
		if got := pickPrimary(t, db, []string{a, b}); got != want {
			t.Fatalf("picked %s, want lower id %s", got, want)
		}
	})
}

type groupPrimaryState struct {
	primary string
	choice  string
}

func loadGroupPrimaryState(t *testing.T, db *DB, groupID string) groupPrimaryState {
	t.Helper()
	var s groupPrimaryState
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT primary_activity_id::text, primary_choice FROM recording_groups WHERE id = $1`, groupID,
	).Scan(&s.primary, &s.choice); err != nil {
		t.Fatalf("load group primary: %v", err)
	}
	return s
}

// assertGroupFlags checks that exactly primary is not a group secondary among
// members.
func assertGroupFlags(t *testing.T, db *DB, primary string, members ...string) {
	t.Helper()
	for _, id := range members {
		want := id != primary
		if got := activitySecondaryFlag(t, db, id); got != want {
			t.Errorf("activity %s is_group_secondary = %v, want %v", id, got, want)
		}
	}
}

// shortRich and longPoor build the typical case: a partial recording with
// more data fields and a long recording with fewer.
var (
	shortRich = primaryRuleActivity{spanS: 600 * 60, distanceM: 20000, richness: 6}
	longPoor  = primaryRuleActivity{spanS: 900 * 60, distanceM: 150000, richness: 3}
	longest   = primaryRuleActivity{spanS: 1100 * 60, distanceM: 190000, richness: 2}
)

func TestCreateRecordingGroup_AutoPrimaryUsesRule(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	short := insertPrimaryRuleActivity(t, db, userID, shortRich)
	long := insertPrimaryRuleActivity(t, db, userID, longPoor)

	g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long}, "", "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if g.PrimaryActivityID == nil || *g.PrimaryActivityID != long {
		t.Fatalf("returned primary = %v, want %s", g.PrimaryActivityID, long)
	}
	if g.PrimaryChoice != PrimaryChoiceAuto {
		t.Fatalf("returned primary_choice = %q, want auto", g.PrimaryChoice)
	}
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{long, PrimaryChoiceAuto}) {
		t.Fatalf("stored state = %+v", s)
	}
	assertGroupFlags(t, db, long, short, long)
}

func TestCreateRecordingGroup_ExplicitPrimaryIsUserChoice(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	short := insertPrimaryRuleActivity(t, db, userID, shortRich)
	long := insertPrimaryRuleActivity(t, db, userID, longPoor)

	g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long}, short, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{short, PrimaryChoiceUser}) {
		t.Fatalf("stored state = %+v, want explicit primary as user choice", s)
	}
	assertGroupFlags(t, db, short, short, long)
}

// A member joining a group chooses again only for an automatic primary.
func TestAddRecordingGroupMember_RechoosesOnlyAutoPrimary(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()

	for _, tc := range []struct {
		choice      string
		wantNewBest bool
	}{
		{PrimaryChoiceAuto, true},
		{PrimaryChoiceUser, false},
		{PrimaryChoiceLegacy, false},
	} {
		t.Run(tc.choice, func(t *testing.T) {
			userID := insertGroupRefreshTestUser(t, db)
			short := insertPrimaryRuleActivity(t, db, userID, shortRich)
			long := insertPrimaryRuleActivity(t, db, userID, longPoor)
			g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long}, "", "")
			if err != nil {
				t.Fatalf("CreateRecordingGroup: %v", err)
			}
			before := long
			switch tc.choice {
			case PrimaryChoiceUser:
				if err := db.SetRecordingGroupPrimary(ctx, userID, g.ID, short); err != nil {
					t.Fatalf("SetRecordingGroupPrimary: %v", err)
				}
				before = short
			case PrimaryChoiceLegacy:
				// A group from before the origin column: its primary is the
				// one the old field-count rule chose.
				if _, err := db.Pool.Exec(ctx,
					`UPDATE recording_groups SET primary_activity_id = $2, primary_choice = 'legacy' WHERE id = $1`,
					g.ID, short,
				); err != nil {
					t.Fatalf("seed legacy group: %v", err)
				}
				before = short
			}
			if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{before, tc.choice}) {
				t.Fatalf("state before join = %+v", s)
			}

			newest := insertPrimaryRuleActivity(t, db, userID, longest)
			if _, err := db.JoinRecordingGroup(ctx, userID, g.ID, newest); err != nil {
				t.Fatalf("JoinRecordingGroup: %v", err)
			}

			want := groupPrimaryState{before, tc.choice}
			if tc.wantNewBest {
				want.primary = newest
			}
			if s := loadGroupPrimaryState(t, db, g.ID); s != want {
				t.Fatalf("state after join = %+v, want %+v", s, want)
			}
			assertGroupFlags(t, db, want.primary, short, long, newest)
		})
	}
}

// Handing the choice back applies the rule to the current members at once, and
// the primary follows it from then on.
func TestSetRecordingGroupPrimaryAuto(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()

	for _, choice := range []string{PrimaryChoiceAuto, PrimaryChoiceUser, PrimaryChoiceLegacy} {
		t.Run(choice, func(t *testing.T) {
			userID := insertGroupRefreshTestUser(t, db)
			short := insertPrimaryRuleActivity(t, db, userID, shortRich)
			long := insertPrimaryRuleActivity(t, db, userID, longPoor)
			g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long}, "", "")
			if err != nil {
				t.Fatalf("CreateRecordingGroup: %v", err)
			}
			if choice != PrimaryChoiceAuto {
				if _, err := db.Pool.Exec(ctx,
					`UPDATE recording_groups SET primary_activity_id = $2, primary_choice = $3 WHERE id = $1`,
					g.ID, short, choice,
				); err != nil {
					t.Fatalf("seed %s primary: %v", choice, err)
				}
			}

			if err := db.SetRecordingGroupPrimaryAuto(ctx, userID, g.ID); err != nil {
				t.Fatalf("SetRecordingGroupPrimaryAuto: %v", err)
			}
			if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{long, PrimaryChoiceAuto}) {
				t.Fatalf("state = %+v, want %s (auto)", s, long)
			}
			assertGroupFlags(t, db, long, short, long)

			newest := insertPrimaryRuleActivity(t, db, userID, longest)
			if _, err := db.JoinRecordingGroup(ctx, userID, g.ID, newest); err != nil {
				t.Fatalf("JoinRecordingGroup: %v", err)
			}
			if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{newest, PrimaryChoiceAuto}) {
				t.Fatalf("state after join = %+v, want %s (auto)", s, newest)
			}
		})
	}
}

func TestSetRecordingGroupPrimaryAuto_OtherUser(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	short := insertPrimaryRuleActivity(t, db, userID, shortRich)
	long := insertPrimaryRuleActivity(t, db, userID, longPoor)
	g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long}, short, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if err := db.SetRecordingGroupPrimaryAuto(ctx, insertGroupRefreshTestUser(t, db), g.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{short, PrimaryChoiceUser}) {
		t.Fatalf("state = %+v, want %s (user)", s, short)
	}
}

func TestSetRecordingGroupPrimary_StoresUserChoice(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	short := insertPrimaryRuleActivity(t, db, userID, shortRich)
	long := insertPrimaryRuleActivity(t, db, userID, longPoor)
	g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long}, "", "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}

	if err := db.SetRecordingGroupPrimary(ctx, userID, g.ID, short); err != nil {
		t.Fatalf("SetRecordingGroupPrimary: %v", err)
	}
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{short, PrimaryChoiceUser}) {
		t.Fatalf("state = %+v", s)
	}
	assertGroupFlags(t, db, short, short, long)

	// Confirming the automatic choice is a user choice as well.
	if err := db.SetRecordingGroupPrimary(ctx, userID, g.ID, long); err != nil {
		t.Fatalf("SetRecordingGroupPrimary: %v", err)
	}
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{long, PrimaryChoiceUser}) {
		t.Fatalf("state = %+v", s)
	}
	assertGroupFlags(t, db, long, short, long)
}

func TestSetRecordingGroupPrimaryTx_StoresUserChoice(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	short := insertPrimaryRuleActivity(t, db, userID, shortRich)
	long := insertPrimaryRuleActivity(t, db, userID, longPoor)
	g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long}, "", "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}

	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return db.SetRecordingGroupPrimaryTx(ctx, tx, g.ID, short)
	})
	if err != nil {
		t.Fatalf("SetRecordingGroupPrimaryTx: %v", err)
	}
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{short, PrimaryChoiceUser}) {
		t.Fatalf("state = %+v", s)
	}
	assertGroupFlags(t, db, short, short, long)

	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return db.SetRecordingGroupPrimaryTx(ctx, tx, g.ID, uuid.NewString())
	})
	if !errors.Is(err, ErrNotGroupMember) {
		t.Fatalf("non-member primary: err = %v, want ErrNotGroupMember", err)
	}
}

// Deleting the primary recording lets the trigger choose again with the same
// rule, even when the deleted primary was a user choice.
func TestDeletePrimaryActivity_RechoosesWithRuleAsAuto(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	short := insertPrimaryRuleActivity(t, db, userID, shortRich)
	long := insertPrimaryRuleActivity(t, db, userID, longPoor)
	chosen := insertPrimaryRuleActivity(t, db, userID, longest)
	g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long, chosen}, "", "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if err := db.SetRecordingGroupPrimary(ctx, userID, g.ID, chosen); err != nil {
		t.Fatalf("SetRecordingGroupPrimary: %v", err)
	}

	if err := db.DeleteActivity(ctx, userID, chosen); err != nil {
		t.Fatalf("DeleteActivity: %v", err)
	}

	// The former field-count rule would choose the short recording; the
	// coverage rule chooses the long one.
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{long, PrimaryChoiceAuto}) {
		t.Fatalf("state after delete = %+v, want long recording as auto", s)
	}
	assertGroupFlags(t, db, long, short, long)
}

// A primary that leaves the group while it still exists is replaced by the
// rule, and the origin becomes auto.
func TestRemovePrimaryMember_RechoosesWithRuleAsAuto(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	short := insertPrimaryRuleActivity(t, db, userID, shortRich)
	long := insertPrimaryRuleActivity(t, db, userID, longPoor)
	chosen := insertPrimaryRuleActivity(t, db, userID, longest)
	g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long, chosen}, chosen, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}

	if err := db.RemoveRecordingGroupMember(ctx, g.ID, chosen); err != nil {
		t.Fatalf("RemoveRecordingGroupMember: %v", err)
	}
	if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{long, PrimaryChoiceAuto}) {
		t.Fatalf("state after removal = %+v, want long recording as auto", s)
	}
	assertGroupFlags(t, db, long, short, long)
	if activitySecondaryFlag(t, db, chosen) {
		t.Fatalf("removed recording still flagged as group secondary")
	}
}

// TestRemoveSecondaryMember_RechoosesOnlyAutoPrimary: removing a member that
// is not the primary can change the rule's result (a shorter longest span
// widens the eligible set). An automatic primary follows the rule; a user's
// choice stays.
func TestRemoveSecondaryMember_RechoosesOnlyAutoPrimary(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()

	for _, tc := range []struct {
		choice     string
		wantRicher bool
	}{
		{PrimaryChoiceAuto, true},
		{PrimaryChoiceUser, false},
	} {
		t.Run(tc.choice, func(t *testing.T) {
			userID := insertGroupRefreshTestUser(t, db)
			// longestPoor sets the bound (200 min, eligible from 180 min):
			// primary is the richer of the two eligible recordings. Without
			// it the bound is 190 min (eligible from 171 min) and the
			// richest recording becomes eligible.
			longestPoor := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 200 * 60, richness: 1})
			primary := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 190 * 60, richness: 2})
			richest := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 175 * 60, richness: 6})
			g, err := db.CreateRecordingGroup(ctx, userID, []string{longestPoor, primary, richest}, "", "")
			if err != nil {
				t.Fatalf("CreateRecordingGroup: %v", err)
			}
			if tc.choice == PrimaryChoiceUser {
				if err := db.SetRecordingGroupPrimary(ctx, userID, g.ID, primary); err != nil {
					t.Fatalf("SetRecordingGroupPrimary: %v", err)
				}
			}
			if s := loadGroupPrimaryState(t, db, g.ID); s != (groupPrimaryState{primary, tc.choice}) {
				t.Fatalf("state before removal = %+v", s)
			}

			if err := db.RemoveRecordingGroupMember(ctx, g.ID, longestPoor); err != nil {
				t.Fatalf("RemoveRecordingGroupMember: %v", err)
			}

			want := groupPrimaryState{primary, tc.choice}
			if tc.wantRicher {
				want.primary = richest
			}
			if s := loadGroupPrimaryState(t, db, g.ID); s != want {
				t.Fatalf("state after removal = %+v, want %+v", s, want)
			}
			assertGroupFlags(t, db, want.primary, primary, richest)
			if activitySecondaryFlag(t, db, longestPoor) {
				t.Fatalf("removed recording still flagged as group secondary")
			}
		})
	}
}

func TestRecordingGroupPrimaryChoice_RejectsUnknownOrigin(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)
	short := insertPrimaryRuleActivity(t, db, userID, shortRich)
	long := insertPrimaryRuleActivity(t, db, userID, longPoor)
	g, err := db.CreateRecordingGroup(ctx, userID, []string{short, long}, "", "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if _, err := db.Pool.Exec(ctx,
		`UPDATE recording_groups SET primary_choice = 'manual' WHERE id = $1`, g.ID,
	); err == nil {
		t.Fatalf("unknown primary_choice accepted")
	}
}

// waitForLockWait polls until the backend pid waits for a heavyweight lock.
// It waits for a condition, not for a guessed duration.
func waitForLockWait(t *testing.T, db *DB, pid uint32, what string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var waiting bool
		if err := db.Pool.QueryRow(context.Background(),
			`SELECT COALESCE(wait_event_type = 'Lock', false) FROM pg_stat_activity WHERE pid = $1`, int64(pid),
		).Scan(&waiting); err != nil {
			t.Fatalf("%s: read pg_stat_activity: %v", what, err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: backend %d did not wait for a lock within 30 s", what, pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Two transactions add a member each to the same automatic group and commit
// at the same time. The membership trigger of the second must choose from
// all members, including the one the first committed; otherwise it chooses
// from its own snapshot and two members end up not secondary.
//
// The interleaving is forced with row locks: a third transaction locks the
// joiner X, so the first commit's trigger stops at its flag update for X
// after it has chosen X. The second commit is started only then, and the
// blocker is released only once the second commit waits for a lock too.
// With the group row lock the second trigger waits before it counts the
// members; without it, it chooses from a snapshot without X and then waits
// for a member flag row the first trigger already updated.
func TestRecordingGroupPrimary_ConcurrentJoinsChooseFromAllMembers(t *testing.T) {
	db := primaryChoiceTestDB(t)
	ctx := context.Background()
	userID := insertGroupRefreshTestUser(t, db)

	// a wins over b and y; x covers far more time and wins over all.
	a := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 600 * 60, richness: 6})
	b := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 590 * 60, richness: 5})
	x := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 900 * 60, richness: 2})
	y := insertPrimaryRuleActivity(t, db, userID, primaryRuleActivity{spanS: 300 * 60, richness: 1})

	g, err := db.CreateRecordingGroup(ctx, userID, []string{a, b}, "", "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if s := loadGroupPrimaryState(t, db, g.ID); s.primary != a || s.choice != PrimaryChoiceAuto {
		t.Fatalf("initial primary = %s (%s), want %s (auto)", s.primary, s.choice, a)
	}

	begin := func(what string) (pgx.Tx, uint32) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin: %v", what, err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		var pid uint32
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatalf("%s: backend pid: %v", what, err)
		}
		return tx, pid
	}
	join := func(tx pgx.Tx, member string) {
		if _, err := tx.Exec(ctx,
			`INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2)`, g.ID, member,
		); err != nil {
			t.Fatalf("join %s: %v", member, err)
		}
	}
	commitAsync := func(tx pgx.Tx) <-chan error {
		done := make(chan error, 1)
		go func() { done <- tx.Commit(ctx) }()
		return done
	}

	blocker, _ := begin("blocker")
	tx1, pid1 := begin("join x")
	tx2, pid2 := begin("join y")
	join(tx1, x)
	join(tx2, y)
	if _, err := blocker.Exec(ctx, `SELECT 1 FROM activities WHERE id = $1 FOR NO KEY UPDATE`, x); err != nil {
		t.Fatalf("blocker: lock x: %v", err)
	}

	done1 := commitAsync(tx1)
	waitForLockWait(t, db, pid1, "first commit")
	done2 := commitAsync(tx2)
	waitForLockWait(t, db, pid2, "second commit")
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("blocker: rollback: %v", err)
	}
	if err := <-done1; err != nil {
		t.Fatalf("first commit: %v", err)
	}
	if err := <-done2; err != nil {
		t.Fatalf("second commit: %v", err)
	}

	s := loadGroupPrimaryState(t, db, g.ID)
	if s.primary != x || s.choice != PrimaryChoiceAuto {
		t.Errorf("primary = %s (%s), want %s (auto), the rule's choice for all four members", s.primary, s.choice, x)
	}
	var notSecondary int
	if err := db.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM activities a
		  JOIN recording_group_members m ON m.activity_id = a.id
		 WHERE m.group_id = $1 AND NOT a.is_group_secondary`, g.ID,
	).Scan(&notSecondary); err != nil {
		t.Fatalf("count non-secondary members: %v", err)
	}
	if notSecondary != 1 {
		t.Errorf("%d members are not secondary, want exactly the primary", notSecondary)
	}
	assertGroupFlags(t, db, s.primary, a, b, x, y)
}

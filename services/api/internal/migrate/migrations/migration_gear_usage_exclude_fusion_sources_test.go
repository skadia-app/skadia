package migrations_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_GearUsageExcludeFusionSources_OwnerRoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	up := readGearFusionUsageMigrationSQL(t, "*_gear_usage_exclude_fusion_sources.up.sql")
	down := readGearFusionUsageMigrationSQL(t, "*_gear_usage_exclude_fusion_sources.down.sql")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	type usage struct {
		distance        float64
		moving, elapsed int64
		gain, loss      float64
		activities      int64
	}
	type counters struct {
		table, id string
		columns   string
	}
	const totalColumns = "total_distance_m, total_moving_time_s, total_time_s, total_elevation_gain_m, total_elevation_loss_m, total_activities"
	const assignmentColumns = "distance_m, moving_time_s, time_s, elevation_gain_m, elevation_loss_m, activities_count"
	set := func(c counters, value usage) {
		t.Helper()
		exec("UPDATE "+c.table+" SET ("+c.columns+")=($2,$3,$4,$5,$6,$7) WHERE id=$1",
			c.id, value.distance, value.moving, value.elapsed, value.gain, value.loss, value.activities)
	}
	check := func(label string, c counters, want usage) {
		t.Helper()
		var got usage
		err := tx.QueryRow(ctx, "SELECT "+c.columns+" FROM "+c.table+" WHERE id=$1", c.id).
			Scan(&got.distance, &got.moving, &got.elapsed, &got.gain, &got.loss, &got.activities)
		if err != nil || got != want {
			t.Fatalf("%s %s: got %+v (%v), want %+v", label, c.table, got, err, want)
		}
	}

	owner := func() string {
		t.Helper()
		id := uuid.NewString()
		name := "mig_gear_history_" + id[:8]
		exec("INSERT INTO users (id, username, email, password_hash) VALUES ($1,$2,$3,'hash')", id, name, name+"@example.test")
		return id
	}
	gear := func(user string) counters {
		t.Helper()
		id := uuid.NewString()
		exec("INSERT INTO gear (id,user_id,name,type,scope) VALUES ($1,$2,'Fixture bike','bike','bike')", id, user)
		return counters{"gear", id, totalColumns}
	}
	ownerA, ownerB := owner(), owner()
	a, q, b := gear(ownerA), gear(ownerA), gear(ownerB)
	t0 := time.Date(2026, 1, 3, 10, 0, 0, 0, time.UTC)
	activity := func(user, sport string, hour int, amount usage, parent string, secondary bool) string {
		t.Helper()
		id := uuid.NewString()
		exec("INSERT INTO activities (id,user_id,sport_type,started_at,distance_m,moving_time_s,elapsed_time_s,elevation_gain_m,elevation_loss_m,parent_id,is_group_secondary) "+
			"VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,'')::uuid,$11)",
			id, user, sport, t0.Add(time.Duration(hour)*time.Hour), amount.distance, amount.moving, amount.elapsed, amount.gain, amount.loss, parent, secondary)
		return id
	}
	assign := func(user, act string, g counters) {
		t.Helper()
		exec("INSERT INTO activity_gear_assignments (user_id,activity_id,gear_id,role_key,source) VALUES ($1,$2,$3,'primary','user')",
			user, act, g.id)
	}
	membership := func(result, source, field string) {
		t.Helper()
		exec("INSERT INTO activity_fusion_memberships (merged_id,source_id,field_key,user_id) VALUES ($1,$2,$3,$4)",
			result, source, field, ownerA)
	}
	result := activity(ownerA, "cycling", 2, usage{100, 14, 15, 10, 8, 1}, "", false)
	exec("UPDATE activities SET source='fusion', exclude_lift_subtraction=false, lift_distance_m=10, lift_ascent_m=3, lift_descent_m=2 WHERE id=$1", result)
	assign(ownerA, result, a)
	exec("UPDATE activity_gear_assignments SET distance_m_override=60,moving_time_s_override=12 WHERE user_id=$1 AND activity_id=$2", ownerA, result)

	source := activity(ownerA, "cycling", 1, usage{40, 8, 10, 5, 4, 1}, result, false)
	assign(ownerA, source, a)
	membership(result, source, "gps")
	membership(result, source, "hr")

	fusedParent := activity(ownerA, "multisport", 3, usage{}, result, false)
	membership(result, fusedParent, "_")
	secondaryParent := activity(ownerA, "multisport", 4, usage{}, "", true)
	visibleParent := activity(ownerA, "multisport", 5, usage{}, "", false)
	assign(ownerA, activity(ownerA, "cycling", 3, usage{30, 6, 9, 4, 3, 1}, fusedParent, false), a)
	assign(ownerA, activity(ownerA, "cycling", 4, usage{20, 5, 7, 3, 2, 1}, secondaryParent, false), a)
	visibleRide := activity(ownerA, "cycling", 5, usage{10, 3, 4, 2, 1, 1}, visibleParent, false)
	assign(ownerA, visibleRide, a)
	assign(ownerA, activity(ownerA, "cycling", -1, usage{5, 2, 3, 1, 1, 1}, "", false), a)

	noGearResult := activity(ownerA, "cycling", 6, usage{}, "", false)
	exec("UPDATE activities SET source='fusion' WHERE id=$1", noGearResult)
	onlyHidden := activity(ownerA, "cycling", 6, usage{17, 4, 8, 2, 1, 1}, noGearResult, false)
	assign(ownerA, onlyHidden, q)
	membership(noGearResult, onlyHidden, "gps")
	bRide := activity(ownerB, "cycling", 2, usage{9, 3, 4, 3, 1, 1}, "", false)
	assign(ownerB, bRide, b)
	// An unrelated owner's pending decision is not a reason to block this repair.
	exec("UPDATE activities SET rule_pending_gear_ids=ARRAY[$1::uuid] WHERE id=$2 AND user_id=$3", b.id, bRide, ownerB)

	component := func(name, status string, removed *time.Time) (counters, counters) {
		t.Helper()
		componentID, assignmentID := uuid.NewString(), uuid.NewString()
		exec("INSERT INTO gear_components (id,gear_id,name,type,installed_at,status,removed_at) VALUES ($1,$2,$3,'component',$4,$5,$6)",
			componentID, a.id, name, t0.Add(-2*time.Hour), status, removed)
		exec("INSERT INTO component_assignments (id,component_id,gear_id,installed_at,removed_at) VALUES ($1,$2,$3,$4,$5)",
			assignmentID, componentID, a.id, t0, removed)
		return counters{"gear_components", componentID, totalColumns}, counters{"component_assignments", assignmentID, assignmentColumns}
	}
	active, open := component("Current chain", "active", nil)
	closedAt := t0.Add(time.Hour)
	frozen, closed := component("Stored chain", "stored", &closedAt)
	group := uuid.NewString()
	exec("INSERT INTO chain_rotation_groups (id,user_id,gear_id,name,created_at) VALUES ($1,$2,$3,'Fixture rotation',$4)", group, ownerA, a.id, t0)
	swapped := counters{"chain_rotation_members", uuid.NewString(), totalColumns}
	never := counters{"chain_rotation_members", uuid.NewString(), totalColumns}
	exec("INSERT INTO chain_rotation_members (id,group_id,component_id,position,is_active,last_swapped_at) "+
		"VALUES ($1,$2,$3,1,false,$4),($5,$2,$6,2,NULL,NULL)",
		swapped.id, group, active.id, t0.Add(150*time.Minute), never.id, frozen.id)

	frozenValues := []struct {
		c counters
		v usage
	}{
		{b, usage{91, 21, 22, 23, 24, 4}},
		{frozen, usage{92, 24, 25, 26, 27, 5}},
		{closed, usage{93, 26, 27, 28, 29, 6}},
		{never, usage{94, 28, 29, 30, 31, 7}},
	}
	for _, row := range frozenValues {
		set(row.c, row.v)
	}
	set(a, usage{165, 36, 48, 22, 17, 6})
	set(active, usage{160, 34, 45, 21, 16, 5})
	set(open, usage{160, 34, 45, 21, 16, 5})
	set(swapped, usage{60, 14, 20, 9, 6, 3})
	set(q, usage{17, 4, 8, 2, 1, 1})

	assignments := func() string {
		t.Helper()
		var state string
		err := tx.QueryRow(ctx, "SELECT COALESCE(jsonb_agg(to_jsonb(aga) ORDER BY aga.id),'[]'::jsonb)::text "+
			"FROM activity_gear_assignments aga WHERE aga.user_id IN ($1,$2)", ownerA, ownerB).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	checkProtected := func(label, expectedAssignments string) {
		t.Helper()
		if assignments() != expectedAssignments {
			t.Fatalf("%s: migration modified activity gear assignments", label)
		}
		var noPrimary bool
		err := tx.QueryRow(ctx, "SELECT NOT EXISTS(SELECT 1 FROM activity_gear_assignments "+
			"WHERE user_id=$1 AND activity_id=$2 AND role_key='primary')", ownerA, noGearResult).Scan(&noPrimary)
		if err != nil || !noPrimary {
			t.Fatalf("%s: historically unassigned fusion result was not preserved (%v)", label, err)
		}
		for _, row := range frozenValues {
			check(label+" frozen", row.c, row.v)
		}
	}
	checkProjected := func(label string, item, current, rotation, hiddenOnly usage) {
		t.Helper()
		check(label, a, item)
		check(label, active, current)
		check(label, open, current)
		check(label, swapped, rotation)
		check(label, q, hiddenOnly)
	}

	// The production rollout separately requires a quiesced write lane and
	// read-only preflight. This checks only the in-transaction migration guard.
	snapshot := func(t *testing.T) string {
		t.Helper()
		var state string
		err := tx.QueryRow(ctx, `
SELECT jsonb_build_array(
    (SELECT jsonb_agg(to_jsonb(g) ORDER BY g.id) FROM gear g WHERE g.user_id IN ($1, $2)),
    (SELECT jsonb_agg(to_jsonb(gc) ORDER BY gc.id) FROM gear_components gc
        JOIN gear g ON g.id=gc.gear_id WHERE g.user_id IN ($1, $2)),
    (SELECT jsonb_agg(to_jsonb(ca) ORDER BY ca.id) FROM component_assignments ca
        JOIN gear g ON g.id=ca.gear_id WHERE g.user_id IN ($1, $2)),
    (SELECT jsonb_agg(to_jsonb(crg) ORDER BY crg.id) FROM chain_rotation_groups crg
        WHERE crg.user_id IN ($1, $2)),
    (SELECT jsonb_agg(to_jsonb(cm) ORDER BY cm.id) FROM chain_rotation_members cm
        JOIN chain_rotation_groups crg ON crg.id=cm.group_id WHERE crg.user_id IN ($1, $2)),
    (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM activities a WHERE a.user_id IN ($1, $2)),
    (SELECT jsonb_agg(to_jsonb(aga) ORDER BY aga.id) FROM activity_gear_assignments aga
        WHERE aga.user_id IN ($1, $2)),
    (SELECT jsonb_agg(to_jsonb(fm) ORDER BY fm.merged_id, fm.source_id, fm.field_key)
        FROM activity_fusion_memberships fm WHERE fm.user_id IN ($1, $2))
)::text`, ownerA, ownerB).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	checkAffectedPending := func(direction, migration string) {
		t.Helper()
		// Gear A is eligible for repair; register its pending decision on an
		// ordinary same-owner activity outside the hidden-source set.
		if !t.Run(direction+"_rejects_affected_pending_gear", func(t *testing.T) {
			tag, err := tx.Exec(ctx, "UPDATE activities SET rule_pending_gear_ids=ARRAY[$1::uuid] "+
				"WHERE id=$2 AND user_id=$3", a.id, visibleRide, ownerA)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("seed affected pending gear: %v (%d rows)", err, tag.RowsAffected())
			}
			before := snapshot(t)

			savepoint, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, migrationErr := savepoint.Exec(ctx, migration)
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatalf("roll back migration savepoint: %v", err)
			}
			var pgErr *pgconn.PgError
			const want = "Gear fusion usage repair cannot run while an affected gear decision is pending"
			if !errors.As(migrationErr, &pgErr) || pgErr.Code != "P0001" || pgErr.Message != want {
				t.Fatalf("wanted affected pending Gear rejection; got %v", migrationErr)
			}
			var retained bool
			err = tx.QueryRow(ctx, "SELECT rule_pending_gear_ids=ARRAY[$1::uuid] "+
				"FROM activities WHERE id=$2 AND user_id=$3", a.id, visibleRide, ownerA).Scan(&retained)
			if err != nil || !retained {
				t.Fatalf("pending gear registration was not retained: %v", err)
			}
			if got := snapshot(t); got != before {
				t.Fatal("rejected migration changed derived counters or source rows")
			}
			// Remove only the test's added marker. The unrelated B marker
			// remains so the successful path also verifies narrow scoping.
			tag, err = tx.Exec(ctx, "UPDATE activities SET rule_pending_gear_ids='{}' "+
				"WHERE id=$2 AND user_id=$3 AND rule_pending_gear_ids=ARRAY[$1::uuid]", a.id, visibleRide, ownerA)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("clear test marker: %v (%d rows)", err, tag.RowsAffected())
			}
		}) {
			t.FailNow()
		}
	}

	checkAffectedPending("up", up)
	before := assignments()
	for _, label := range []string{"up", "repeat up"} {
		exec(up)
		checkProjected(label, usage{75, 17, 22, 10, 8, 3}, usage{70, 15, 19, 9, 7, 2}, usage{10, 3, 4, 2, 1, 1}, usage{})
		checkProtected(label, before)
	}

	// Preserve a real post-up source edit; neither rollback nor re-up can
	// restore stale aggregate values or an older assignment snapshot.
	exec("UPDATE activity_gear_assignments SET distance_m_override=67,moving_time_s_override=14 "+
		"WHERE user_id=$1 AND activity_id=$2 AND role_key='primary' AND source='user'", ownerA, result)
	afterEdit := assignments()
	if afterEdit == before {
		t.Fatal("later user override edit did not change the fixture")
	}
	checkAffectedPending("down", down)
	exec(down)
	checkProjected("down", usage{172, 38, 48, 22, 17, 6}, usage{167, 36, 45, 21, 16, 5}, usage{60, 14, 20, 9, 6, 3}, usage{17, 4, 8, 2, 1, 1})
	checkProtected("down", afterEdit)
	exec(up)
	checkProjected("re-up", usage{82, 19, 22, 10, 8, 3}, usage{77, 17, 19, 9, 7, 2}, usage{10, 3, 4, 2, 1, 1}, usage{})
	checkProtected("re-up", afterEdit)
}

func readGearFusionUsageMigrationSQL(t *testing.T, pattern string) string {
	t.Helper()
	paths, err := filepath.Glob(pattern)
	if err != nil || len(paths) != 1 {
		t.Fatalf("migration SQL matches: %v, %v", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMigration_GearUsageExcludeFusionSources_VisibilityAndWindows(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, gear, untouchedGear := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`, owner, "gear-window-"+owner, owner+"@example.com")
	exec(`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $3, 'Window Bike', 'bike', 'bike'), ($2, $3, 'Visible Source Bike', 'bike', 'bike')`, gear, untouchedGear, owner)
	t0 := time.Date(2026, 1, 3, 10, 0, 0, 0, time.UTC)
	type usage struct {
		distance        float64
		moving, elapsed int64
		gain, loss      float64
		count           int64
	}
	activity := func(at time.Time, values usage, parent, assignedGear string, secondary bool) string {
		t.Helper()
		id := uuid.NewString()
		exec(`INSERT INTO activities (id, user_id, sport_type, started_at, distance_m, moving_time_s, elapsed_time_s, elevation_gain_m, elevation_loss_m, parent_id, is_group_secondary)
            VALUES ($1, $2, 'cycling', $3, $4, $5, $6, $7, $8, NULLIF($9, '')::uuid, $10)`, id, owner, at, values.distance, values.moving, values.elapsed, values.gain, values.loss, parent, secondary)
		if assignedGear != "" {
			exec(`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
                VALUES ($1, $2, $3, 'primary', 'user')`, owner, id, assignedGear)
		}
		return id
	}
	membership := func(result, source string) {
		t.Helper()
		exec(`INSERT INTO activity_fusion_memberships (user_id, merged_id, source_id, field_key) VALUES ($1, $2, $3, 'hr')`, owner, result, source)
	}
	result := activity(t0, usage{}, "", "", false)
	lower := activity(t0, usage{10, 2, 3, 4, 6, 1}, "", gear, false)
	exec(`UPDATE activities SET exclude_lift_subtraction = false, lift_distance_m = 20, lift_ascent_m = 7, lift_descent_m = 2 WHERE id = $1`, lower)
	exec(`UPDATE activity_gear_assignments SET distance_m_override = 7, moving_time_s_override = 9 WHERE activity_id = $1`, lower)
	upper := activity(t0.Add(time.Hour), usage{20, 4, 6, 8, 10, 1}, "", gear, false)
	exec(`UPDATE activities SET exclude_lift_subtraction = false, lift_distance_m = 5, lift_ascent_m = 2, lift_descent_m = 7 WHERE id = $1`, upper)
	// Membership provenance alone does not hide a currently selected primary.
	visiblePrimary := activity(t0.Add(30*time.Minute), usage{3, 1, 2, 2, 4, 1}, "", gear, false)
	membership(result, visiblePrimary)
	unrelatedParent := activity(t0, usage{}, "", "", false)
	mismatched := activity(t0.Add(40*time.Minute), usage{5, 2, 3, 1, 5, 1}, unrelatedParent, gear, false)
	membership(result, mismatched)
	activity(t0.Add(45*time.Minute), usage{6, 3, 4, 3, 6, 1}, visiblePrimary, gear, false)
	clamped := activity(t0.Add(50*time.Minute), usage{2, 0, 0, 1, 2, 1}, "", gear, false)
	exec(`UPDATE activities SET exclude_lift_subtraction = false, lift_distance_m = 20, lift_ascent_m = 10, lift_descent_m = 20 WHERE id = $1`, clamped)
	hidden := activity(t0.Add(10*time.Minute), usage{99, 11, 12, 13, 14, 1}, result, gear, false)
	membership(result, hidden)
	hiddenParent := activity(t0, usage{}, result, "", false)
	membership(result, hiddenParent)
	activity(t0.Add(20*time.Minute), usage{88, 10, 11, 12, 13, 1}, hiddenParent, gear, false)
	secondaryParent := activity(t0, usage{}, "", "", true)
	activity(t0.Add(25*time.Minute), usage{77, 9, 10, 11, 12, 1}, secondaryParent, gear, false)
	activity(t0.Add(15*time.Minute), usage{66, 8, 9, 10, 11, 1}, "", gear, true)
	// This gear has only visible provenance and must not enter the target set.
	unrelated := activity(t0, usage{1, 1, 1, 1, 1, 1}, "", untouchedGear, false)
	membership(result, unrelated)
	exec(`UPDATE gear SET total_distance_m=123, total_activities=7 WHERE id=$1`, untouchedGear)
	exec(`UPDATE activities SET rule_pending_gear_ids=ARRAY[$1::uuid] WHERE id=$2`, untouchedGear, unrelated)

	currentComponent, openAssignment := uuid.NewString(), uuid.NewString()
	closedComponent, group, member := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO gear_components (id, gear_id, name, type, installed_at, removed_at, status)
        VALUES ($1, $3, 'Current chain', 'component', $4, NULL, 'active'),
               ($2, $3, 'Previous chain', 'component', $4, $5, 'stored')`, currentComponent, closedComponent, gear, t0, t0.Add(time.Hour))
	exec(`INSERT INTO component_assignments (id, component_id, gear_id, installed_at)
        VALUES ($1, $2, $3, $4)`, openAssignment, currentComponent, gear, t0)
	exec(`UPDATE gear_components SET total_distance_m=444, total_activities=4 WHERE id=$1`, closedComponent)
	exec(`INSERT INTO chain_rotation_groups (id, user_id, gear_id, name, created_at)
        VALUES ($1, $2, $3, 'Window rotation', $4)`, group, owner, gear, t0)
	exec(`INSERT INTO chain_rotation_members (id, group_id, component_id, position, is_active, last_swapped_at)
        VALUES ($1, $2, $3, 1, false, $4)`, member, group, closedComponent, t0)

	sourceState := func() string {
		t.Helper()
		var state string
		err := tx.QueryRow(ctx, `SELECT jsonb_build_array(
            (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM activities a WHERE a.user_id=$1),
            (SELECT jsonb_agg(to_jsonb(aga) ORDER BY aga.id) FROM activity_gear_assignments aga WHERE aga.user_id=$1),
            (SELECT jsonb_agg(to_jsonb(fm) ORDER BY fm.merged_id, fm.source_id, fm.field_key) FROM activity_fusion_memberships fm WHERE fm.user_id=$1)
        )::text`, owner).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	initialSources := sourceState()
	check := func(label string, expected, expectedRotation usage) {
		t.Helper()
		for _, row := range []struct {
			table, id, columns string
			want               usage
		}{
			{"gear", gear, "total_distance_m,total_moving_time_s,total_time_s,total_elevation_gain_m,total_elevation_loss_m,total_activities", expected},
			{"gear_components", currentComponent, "total_distance_m,total_moving_time_s,total_time_s,total_elevation_gain_m,total_elevation_loss_m,total_activities", expected},
			{"component_assignments", openAssignment, "distance_m,moving_time_s,time_s,elevation_gain_m,elevation_loss_m,activities_count", expected},
			{"chain_rotation_members", member, "total_distance_m,total_moving_time_s,total_time_s,total_elevation_gain_m,total_elevation_loss_m,total_activities", expectedRotation},
		} {
			var got usage
			err := tx.QueryRow(ctx, "SELECT "+row.columns+" FROM "+row.table+" WHERE id=$1", row.id).Scan(&got.distance, &got.moving, &got.elapsed, &got.gain, &got.loss, &got.count)
			if err != nil || got != row.want {
				t.Fatalf("%s %s: got %+v (%v), want %+v", label, row.table, got, err, row.want)
			}
		}
		var untouched, frozen bool
		if err := tx.QueryRow(ctx, `SELECT (SELECT total_distance_m=123 AND total_activities=7 FROM gear WHERE id=$1),
            (SELECT total_distance_m=444 AND total_activities=4 FROM gear_components WHERE id=$2)`, untouchedGear, closedComponent).Scan(&untouched, &frozen); err != nil || !untouched || !frozen {
			t.Fatalf("%s changed untargeted gear/closed component: %t/%t (%v)", label, untouched, frozen, err)
		}
		if sourceState() != initialSources {
			t.Fatalf("%s modified source data or assignments", label)
		}
	}
	up := readGearFusionUsageMigrationSQL(t, "*_gear_usage_exclude_fusion_sources.up.sql")
	down := readGearFusionUsageMigrationSQL(t, "*_gear_usage_exclude_fusion_sources.down.sql")
	exec(up)
	check("up", usage{36, 19, 18, 12, 22, 6}, usage{21, 15, 12, 6, 19, 5})
	exec(down)
	check("down", usage{300, 49, 51, 48, 61, 9}, usage{285, 45, 45, 42, 58, 8})
	exec(up)
	check("re-up", usage{36, 19, 18, 12, 22, 6}, usage{21, 15, 12, 6, 19, 5})
}

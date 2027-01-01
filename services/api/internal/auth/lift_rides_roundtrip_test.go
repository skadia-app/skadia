package auth

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/dataimport"
)

// Every lift ride comes back from an export with the decision of the user, also
// while its meters are due. Whether they were due on the exporting installation
// says nothing about the restored ride, which starts as due.
func TestLiftRidesExportRestore(t *testing.T) {
	ctx := t.Context()
	pool := openGearExportDB(t)
	source, target := createUserForGearTest(t, pool), createUserForGearTest(t, pool)
	activity := insertActivityForGear(t, pool, source)
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m,
			confidence, confirmed, rejected_by_user, meters_due_at)
		SELECT a.id, a.started_at + r.n * interval '10 minutes', a.started_at + r.n * interval '10 minutes' + interval '5 minutes',
		       300, 100 + r.n, 0, 600, 'high', r.confirmed, r.rejected, r.due
		FROM activities a, (VALUES
			(0, true,  false, '-infinity'::timestamptz),
			(1, false, true,  '-infinity'),
			(2, false, false, '-infinity'),
			(3, true,  false, now() + interval '1 hour'),
			(4, false, true,  NULL)) r(n, confirmed, rejected, due)
		WHERE a.id = $1`, activity); err != nil {
		t.Fatal(err)
	}
	src, err := dataimport.NewZipSource(runExportForUser(t, pool, source))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	engine := &dataimport.Engine{DB: pool, ShadowFS: newRoundtripShadowFS()}
	result, err := engine.RunImport(ctx, dataimport.ImportInput{Source: src, TargetUserID: target})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) != 0 {
		t.Errorf("restore errors: %v", result.Errors)
	}
	var rides, decided, due int
	if err := pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE (c.ascent_m, c.confirmed, c.rejected_by_user) IN
		           ((100, true, false), (101, false, true), (102, false, false), (103, true, false), (104, false, true))),
		       count(*) FILTER (WHERE c.meters_due_at <= now())
		FROM activity_lift_candidates c JOIN activities a ON a.id = c.activity_id
		WHERE a.user_id = $1`, target).Scan(&rides, &decided, &due); err != nil {
		t.Fatal(err)
	}
	if rides != 5 || decided != 5 || due != 5 {
		t.Errorf("restored %d rides, %d with their decision, %d due; want 5 each", rides, decided, due)
	}
}

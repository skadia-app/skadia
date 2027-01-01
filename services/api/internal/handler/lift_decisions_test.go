package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// liftDecisionEnv holds an activity that rides one lift from map data.
type liftDecisionEnv struct {
	h                  *Handler
	owner              *pgxpool.Pool
	ctx                context.Context
	userID, activityID string
	startedAt          time.Time
}

func newLiftDecisionEnv(t *testing.T) *liftDecisionEnv {
	t.Helper()
	const osmID, line = int64(9_000_000_005_101), "LINESTRING(6 31.5, 6.004 31.5)"
	owner := testdb.Open(t)
	pool, accounts := strict.Open(t)
	seedActivityStopsTestWay(t, owner) // lifts from map data need an imported map
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	e := &liftDecisionEnv{
		h:      &Handler{DB: &database.DB{Pool: pool, Accounts: accounts}, Config: &HandlerConfig{DeploymentProfile: "full"}},
		owner:  owner,
		userID: insertTestUser(t, owner),
	}
	e.ctx = withUserAndAdmin(dbaccount.As(t.Context(), e.userID), e.userID, false)
	fixture := &database.DB{Pool: owner}
	e.activityID = insertMinimalActivity(t, fixture, e.userID)
	if err := owner.QueryRow(t.Context(), `SELECT started_at FROM activities WHERE id = $1`, e.activityID).Scan(&e.startedAt); err != nil {
		t.Fatal(err)
	}
	var points []model.StreamPoint
	for i := range 3 {
		points = append(points, model.StreamPoint{
			Time: e.startedAt.Add(time.Duration(i) * 30 * time.Second),
			Lat:  new(31.5), Lng: new(6 + float64(i)*0.002), AltitudeM: new(1000 + float64(i)*25),
		})
	}
	insertStreams(t, fixture, e.activityID, points)
	if err := fixture.EnsureActivityTrack(t.Context(), e.activityID); err != nil {
		t.Fatal(err)
	}
	segment := insertTestSegment(t, owner, e.userID, TestSegmentOpts{Track: line, SegmentType: "lift"})
	t.Cleanup(func() {
		_, _ = owner.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segment)
		_, _ = owner.Exec(context.Background(), `DELETE FROM osm_lifts WHERE osm_id = $1`, osmID)
	})
	e.exec(t, `INSERT INTO osm_lifts (osm_id, name, geom) VALUES ($1, 'synthetic lift', ST_GeomFromText($2, 4326))`, osmID, line)
	e.exec(t, `UPDATE segments SET osm_lift_id = $2 WHERE id = $1`, segment, osmID)
	return e
}

func (e *liftDecisionEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.owner.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// process detects the lifts like a processing of the activity.
func (e *liftDecisionEnv) process(t *testing.T) {
	t.Helper()
	if err := enrichment.RunStreamEnrichment(e.ctx, e.h.DB, e.userID, e.activityID, enrichment.StreamEnrichmentSettings{
		EnableLiftDetection: true, ReplaceLifts: true, FailOnModuleError: true,
	}); err != nil {
		t.Fatalf("detection: %v", err)
	}
}

func (e *liftDecisionEnv) call(t *testing.T, handle http.HandlerFunc, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handle(rec, injectChiURLParam(httptest.NewRequestWithContext(e.ctx, http.MethodPost, "/", nil), "id", id))
	return rec
}

type storedLift struct {
	ID                             string
	Confirmed, Rejected, HasEffort bool
}

func (e *liftDecisionEnv) lifts(t *testing.T) []storedLift {
	t.Helper()
	rows, err := e.owner.Query(t.Context(), `
		SELECT id::text, confirmed, rejected_by_user, segment_effort_id IS NOT NULL
		FROM activity_lift_candidates WHERE activity_id = $1 ORDER BY started_at`, e.activityID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []storedLift
	for rows.Next() {
		var l storedLift
		if err := rows.Scan(&l.ID, &l.Confirmed, &l.Rejected, &l.HasEffort); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	return out
}

func (e *liftDecisionEnv) counted(t *testing.T) int {
	t.Helper()
	return liftCount(t, &database.DB{Pool: e.owner}, e.activityID)
}

// decide gives the activity a confirmed and a rejected lift and a finished review.
func (e *liftDecisionEnv) decide(t *testing.T) {
	t.Helper()
	e.process(t)
	if err := e.h.DB.ConfirmAllLiftCandidates(e.ctx, e.userID, e.activityID); err != nil {
		t.Fatal(err)
	}
	fixture := &database.DB{Pool: e.owner}
	setRejected(t, fixture, insertHeuristicUnconfirmed(t, fixture, e.activityID, e.startedAt.Add(10*time.Minute)))
	if got := e.lifts(t); len(got) != 2 || !got[0].Confirmed || !got[1].Rejected || e.counted(t) != 1 {
		t.Fatalf("lifts before = %+v, %d counted", got, e.counted(t))
	}
}

// recalculate asks for a new detection and returns how its job ended.
func (e *liftDecisionEnv) recalculate(t *testing.T) string {
	t.Helper()
	if rec := e.call(t, e.h.RecalculateActivityLifts, e.activityID); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var job string
	if err := e.owner.QueryRow(t.Context(), `SELECT id FROM background_jobs WHERE entity_id = $1 AND job_type = 'lift_recompute'`, e.activityID).Scan(&job); err != nil {
		t.Fatal(err)
	}
	return waitForJobEnd(t, e.h.DB.Pool, job)
}

// A lift from map data that was rejected loses its ride with the next
// processing. Once restored, it counts again as soon as it is confirmed.
func TestRestoredLiftFromMapDataCountsAgain(t *testing.T) {
	e := newLiftDecisionEnv(t)
	lift := e.rejectProcessed(t)
	if rec := e.call(t, e.h.RestoreLiftCandidate, lift); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := e.lifts(t); len(got) != 1 || got[0].Rejected || got[0].Confirmed || !got[0].HasEffort {
		t.Errorf("lifts after the restoration = %+v, want one open lift with its ride", got)
	}
	if err := e.h.DB.ConfirmAllLiftCandidates(e.ctx, e.userID, e.activityID); err != nil {
		t.Fatal(err)
	}
	if n := e.counted(t); n != 1 {
		t.Errorf("%d lifts counted after the confirmation, want 1", n)
	}
}

// Where the lifts from map data cannot be detected, a restored one stays,
// although nothing can store its ride.
func TestRestoredLiftStaysWithoutADetection(t *testing.T) {
	for name, turnOff := range map[string]func(*testing.T, *liftDecisionEnv){
		"all detection off": func(t *testing.T, e *liftDecisionEnv) {
			e.exec(t, `UPDATE user_enrichment_settings SET enable_lift_detection = false WHERE user_id = $1`, e.userID)
		},
		"map lifts off for the activity": func(t *testing.T, e *liftDecisionEnv) {
			e.exec(t, `UPDATE activities SET lift_detection_osm_override = false WHERE id = $1`, e.activityID)
		},
		"no map data": func(_ *testing.T, e *liftDecisionEnv) { e.h.Config.DeploymentProfile = "core" },
	} {
		t.Run(name, func(t *testing.T) {
			e := newLiftDecisionEnv(t)
			lift := e.rejectProcessed(t)
			turnOff(t, e)
			if rec := e.call(t, e.h.RestoreLiftCandidate, lift); rec.Code != http.StatusNoContent {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if got := e.lifts(t); len(got) != 1 || got[0].ID != lift || got[0].Rejected {
				t.Errorf("lifts = %+v, want the restored one", got)
			}
		})
	}
}

// rows returns the stored lifts except one, with all their columns.
func (e *liftDecisionEnv) rows(t *testing.T, except string) []string {
	t.Helper()
	rows, err := e.owner.Query(t.Context(), `SELECT to_jsonb(c)::text FROM activity_lift_candidates c WHERE activity_id = $1 AND id::text <> $2 ORDER BY id`, e.activityID, except)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// rejectProcessed rejects the lift from map data and processes the activity,
// which removes its ride, and returns the id of the lift.
func (e *liftDecisionEnv) rejectProcessed(t *testing.T) string {
	t.Helper()
	e.process(t)
	if err := e.h.DB.RejectAllLiftCandidates(e.ctx, e.userID, e.activityID); err != nil {
		t.Fatal(err)
	}
	e.process(t)
	got := e.lifts(t)
	if len(got) != 1 || !got[0].Rejected || got[0].HasEffort {
		t.Fatalf("lifts after the processing = %+v, want the rejected one without a ride", got)
	}
	return got[0].ID
}

// liftMeters returns the lift totals of the activity and the ascent of its ride.
func (e *liftDecisionEnv) liftMeters(t *testing.T) (out [3]float64) {
	t.Helper()
	if err := e.owner.QueryRow(t.Context(), `
		SELECT a.lift_ascent_m, a.lift_descent_m, (SELECT SUM(elevation_gain_m) FROM segment_efforts WHERE activity_id = a.id AND superseded_at IS NULL)
		FROM activities a WHERE a.id = $1`, e.activityID).Scan(&out[0], &out[1], &out[2]); err != nil {
		t.Fatal(err)
	}
	return out
}

// A later detection can find the ride of a rejected lift with other times and
// store it as a new lift. Once the rejected one is restored, both belong to this
// ride, and its meters still count once.
func TestRestoredLiftOfAnotherDetectionCountsOnce(t *testing.T) {
	e := newLiftDecisionEnv(t)
	lift := e.rejectProcessed(t)
	e.exec(t, `UPDATE activity_lift_candidates SET started_at = started_at + interval '8 seconds' WHERE id = $1`, lift)
	e.process(t)
	if got := e.lifts(t); len(got) != 2 || got[0].Rejected || !got[0].HasEffort || got[1].ID != lift || got[1].HasEffort {
		t.Fatalf("thin fixture: lifts = %+v", got)
	}
	if err := e.h.DB.ConfirmAllLiftCandidates(e.ctx, e.userID, e.activityID); err != nil {
		t.Fatal(err)
	}
	before := e.liftMeters(t)
	if before[0] < 40 || before[2] != before[0] {
		t.Fatalf("thin fixture: meters = %v", before)
	}
	if rec := e.call(t, e.h.RestoreLiftCandidate, lift); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	for _, step := range []string{"restored", "confirmed"} {
		if got := e.lifts(t); len(got) != 2 || !got[1].HasEffort || e.counted(t) != 1 {
			t.Errorf("%s: lifts = %+v, %d counted; want two lifts of one ride", step, got, e.counted(t))
		}
		if got := e.liftMeters(t); got != before {
			t.Errorf("%s: meters = %v, want %v", step, got, before)
		}
		if err := e.h.DB.ConfirmAllLiftCandidates(e.ctx, e.userID, e.activityID); err != nil {
			t.Fatal(err)
		}
	}
}

// A restored lift gets the meters of its ride, also if an earlier version
// calculated them.
func TestRestoredLiftGetsItsMeters(t *testing.T) {
	e := newLiftDecisionEnv(t)
	lift := e.rejectProcessed(t)
	e.exec(t, `UPDATE activity_lift_candidates SET ascent_m = 999, meters_due_at = NULL WHERE id = $1`, lift)
	if rec := e.call(t, e.h.RestoreLiftCandidate, lift); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if err := e.h.DB.ConfirmAllLiftCandidates(e.ctx, e.userID, e.activityID); err != nil {
		t.Fatal(err)
	}
	if got := e.liftMeters(t); got[0] < 40 || got[0] > 50 || got[2] != got[0] {
		t.Errorf("meters = %v, want the 50 m of the recording", got)
	}
}

// Restoring a lift only stores the ride of this one. A detection of today would
// not find the others again: one was found by the heuristic, which is off now,
// one is on a lift the map no longer has, and one is open.
func TestRestoringALiftChangesNoOther(t *testing.T) {
	for name, tc := range map[string]struct {
		change string
		stored bool
	}{
		"heuristic off":       {`UPDATE user_enrichment_settings SET enable_lift_detection_heuristic = false WHERE user_id = $1`, true},
		"lift not in the map": {`UPDATE osm_lifts SET geom = ST_Translate(geom, 0.5, 0.5) WHERE osm_id = 9000000005101 AND $1::uuid IS NOT NULL`, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLiftDecisionEnv(t)
			lift := e.rejectProcessed(t)
			fixture := &database.DB{Pool: e.owner}
			confirmed := insertHeuristicUnconfirmed(t, fixture, e.activityID, e.startedAt.Add(10*time.Minute))
			e.exec(t, `UPDATE activity_lift_candidates SET confirmed = true WHERE id = $1`, confirmed)
			insertHeuristicUnconfirmed(t, fixture, e.activityID, e.startedAt.Add(20*time.Minute))
			gone := insertTestSegment(t, e.owner, e.userID, TestSegmentOpts{Track: "LINESTRING(6 31.6, 6.004 31.6)", SegmentType: "lift"})
			t.Cleanup(func() { _, _ = e.owner.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, gone) })
			e.exec(t, `UPDATE segments SET osm_lift_id = 9000000005102 WHERE id = $1`, gone)
			e.exec(t, `INSERT INTO segment_efforts (id, activity_id, segment_id, segment_version_id, user_id, started_at, elapsed_time_s, distance_m, elevation_gain_m, sport_type, in_leaderboard, is_lift_segment_match)
				SELECT '00000000-0000-4000-8000-000000005102', $1, $2, v.id, $3, $4, 120, 380, 60, 'alpine_skiing', false, true FROM segment_versions v WHERE v.segment_id = $2`,
				e.activityID, gone, e.userID, e.startedAt.Add(30*time.Minute))
			e.exec(t, `INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, source, confirmed, segment_effort_id)
				VALUES ($1, $2, $3, 120, 60, 0, 380, 'high', 'osm', true, '00000000-0000-4000-8000-000000005102')`,
				e.activityID, e.startedAt.Add(30*time.Minute), e.startedAt.Add(32*time.Minute))
			if err := e.h.DB.RecomputeLiftStats(e.ctx, e.userID, e.activityID); err != nil {
				t.Fatal(err)
			}
			if n := e.counted(t); n != 2 {
				t.Fatalf("thin fixture: %d lifts counted", n)
			}
			e.exec(t, `UPDATE activity_lift_candidates SET meters_due_at = NULL WHERE activity_id = $1 AND id <> $2`, e.activityID, lift)
			e.exec(t, tc.change, e.userID)
			before := e.rows(t, lift)

			if rec := e.call(t, e.h.RestoreLiftCandidate, lift); rec.Code != http.StatusNoContent {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if after := e.rows(t, lift); !slices.Equal(after, before) {
				t.Errorf("the other lifts changed:\n%v\n%v", before, after)
			}
			got := e.lifts(t)
			if len(got) != 4 || got[0].ID != lift || got[0].Rejected || got[0].Confirmed || got[0].HasEffort != tc.stored {
				t.Errorf("restored lift = %+v, want it open, with its ride: %t", got, tc.stored)
			}
			if n := e.counted(t); n != 2 {
				t.Errorf("%d lifts counted, want 2", n)
			}
			if err := e.h.DB.ConfirmLiftCandidate(e.ctx, e.userID, lift, e.activityID); err != nil {
				t.Fatal(err)
			}
			if n, want := e.counted(t), map[bool]int{true: 3, false: 2}[tc.stored]; n != want {
				t.Errorf("%d lifts counted after the confirmation, want %d", n, want)
			}
		})
	}
}

// A restored lift whose ride could not be stored can be restored once more. A
// confirmation in between counts then.
func TestRestoringALiftCanBeRepeated(t *testing.T) {
	e := newLiftDecisionEnv(t)
	lift := e.rejectProcessed(t)
	fn := "refuse_ride_" + randomHex(6)
	e.exec(t, `CREATE FUNCTION public.`+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic failure'; END $$`)
	t.Cleanup(func() { _, _ = e.owner.Exec(context.Background(), `DROP FUNCTION IF EXISTS public.`+fn+`() CASCADE`) })
	e.exec(t, `CREATE TRIGGER `+fn+` BEFORE UPDATE OF segment_effort_id ON activity_lift_candidates FOR EACH ROW
		WHEN (NEW.activity_id = '`+e.activityID+`') EXECUTE FUNCTION public.`+fn+`()`)
	if rec := e.call(t, e.h.RestoreLiftCandidate, lift); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := e.lifts(t); len(got) != 1 || got[0].Rejected || got[0].HasEffort {
		t.Fatalf("lifts after the failure = %+v, want the open one without a ride", got)
	}
	if err := e.h.DB.ConfirmLiftCandidate(e.ctx, e.userID, lift, e.activityID); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `DROP FUNCTION public.`+fn+`() CASCADE`)
	if n := e.counted(t); n != 0 {
		t.Fatalf("%d lifts counted without a ride", n)
	}
	if rec := e.call(t, e.h.RestoreLiftCandidate, lift); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := e.lifts(t); len(got) != 1 || !got[0].Confirmed || !got[0].HasEffort || e.counted(t) != 1 {
		t.Errorf("lifts = %+v, %d counted; want the confirmed one with its ride", got, e.counted(t))
	}
	if rec := e.call(t, e.h.RestoreLiftCandidate, lift); rec.Code != http.StatusNotFound {
		t.Errorf("status %d with nothing to restore, want 404", rec.Code)
	}
}

// While a new detection runs, which will discard the decisions, no decision is
// accepted.
func TestNoLiftDecisionDuringADetection(t *testing.T) {
	e := newLiftDecisionEnv(t)
	e.decide(t)
	stored := e.lifts(t)
	before := e.rows(t, "")
	e.exec(t, `UPDATE activities SET lifts_acknowledged_at = NULL WHERE id = $1`, e.activityID)
	e.exec(t, `INSERT INTO background_jobs (user_id, job_type, entity_id, status, progress_total) VALUES ($1, 'lift_recompute', $2, 'running', 1)`, e.userID, e.activityID)
	for name, decide := range map[string]struct {
		handle   http.HandlerFunc
		id, lift string
	}{
		"confirm":     {e.h.ConfirmLiftCandidate, e.activityID, stored[0].ID},
		"unconfirm":   {e.h.UnconfirmLiftCandidate, e.activityID, stored[0].ID},
		"reject":      {e.h.RejectLiftCandidate, e.activityID, stored[0].ID},
		"restore":     {e.h.RestoreLiftCandidate, stored[1].ID, ""},
		"confirm all": {e.h.ConfirmAllLiftCandidates, e.activityID, ""},
		"reject all":  {e.h.RejectAllLiftCandidates, e.activityID, ""},
		"acknowledge": {e.h.AcknowledgeLifts, e.activityID, ""},
	} {
		r := injectChiURLParam(httptest.NewRequestWithContext(e.ctx, http.MethodPost, "/", nil), "id", decide.id)
		if decide.lift != "" {
			chi.RouteContext(r.Context()).URLParams.Add("cid", decide.lift)
		}
		rec := httptest.NewRecorder()
		decide.handle(rec, r)
		if code := problemCode(t, rec); rec.Code != http.StatusConflict || code != "LIFT_RECOMPUTE_RUNNING" {
			t.Errorf("%s: status %d, code %q", name, rec.Code, code)
		}
	}
	if after := e.rows(t, ""); !slices.Equal(after, before) {
		t.Errorf("the lifts changed:\n%v\n%v", before, after)
	}
	if at := liftAcknowledgedAt(t, &database.DB{Pool: e.owner}, e.activityID); at != nil {
		t.Error("the review is finished")
	}
}

// If only lifts from map data are to be detected and there is no map data, the
// request is refused with this reason, and the lifts stay.
func TestRecalculationWithoutMapData(t *testing.T) {
	for name, remove := range map[string]func(*testing.T, *liftDecisionEnv){
		"feature missing": func(_ *testing.T, e *liftDecisionEnv) { e.h.Config.DeploymentProfile = "core" },
		"no lifts imported": func(t *testing.T, e *liftDecisionEnv) {
			e.exec(t, `DELETE FROM osm_lifts`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLiftDecisionEnv(t)
			e.decide(t)
			if _, err := e.h.DB.SetLiftDetectionOverride(e.ctx, e.userID, e.activityID, nil, new(false)); err != nil {
				t.Fatal(err)
			}
			remove(t, e)
			rec := e.call(t, e.h.RecalculateActivityLifts, e.activityID)
			if code := problemCode(t, rec); rec.Code != http.StatusConflict || code != "LIFT_MAP_DATA_MISSING" {
				t.Errorf("status %d, code %q", rec.Code, code)
			}
			if got := e.lifts(t); len(got) != 2 || e.counted(t) != 1 {
				t.Errorf("lifts = %+v, %d counted", got, e.counted(t))
			}
		})
	}
}

// A new detection forgets the decisions of the user together with storing the
// lifts it finds.
func TestRecalculationForgetsTheDecisions(t *testing.T) {
	e := newLiftDecisionEnv(t)
	e.decide(t)
	if status := e.recalculate(t); status != "completed" {
		t.Fatalf("job %s", status)
	}
	if got := e.lifts(t); len(got) != 1 || got[0].Confirmed || got[0].Rejected || !got[0].HasEffort || e.counted(t) != 0 {
		t.Errorf("lifts = %+v, %d counted; want one open lift", got, e.counted(t))
	}
	if at := liftAcknowledgedAt(t, &database.DB{Pool: e.owner}, e.activityID); at != nil {
		t.Errorf("review still finished at %s", at)
	}
}

// If the new detection cannot run or fails, the lifts and the decisions stay.
func TestFailedRecalculationKeepsTheDecisions(t *testing.T) {
	for name, breakIt := range map[string]func(*testing.T, *liftDecisionEnv){
		"no recording": func(t *testing.T, e *liftDecisionEnv) {
			e.exec(t, `DELETE FROM activity_streams WHERE activity_id = $1`, e.activityID)
		},
		"failure while storing": func(t *testing.T, e *liftDecisionEnv) {
			fn := "refuse_lift_" + randomHex(6)
			e.exec(t, `CREATE FUNCTION public.`+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic failure'; END $$`)
			t.Cleanup(func() { _, _ = e.owner.Exec(context.Background(), `DROP FUNCTION public.`+fn+`() CASCADE`) })
			e.exec(t, `CREATE TRIGGER `+fn+` BEFORE INSERT ON activity_lift_candidates FOR EACH ROW
				WHEN (NEW.activity_id = '`+e.activityID+`') EXECUTE FUNCTION public.`+fn+`()`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLiftDecisionEnv(t)
			e.decide(t)
			breakIt(t, e)
			before := e.lifts(t)
			if status := e.recalculate(t); status != "failed" {
				t.Errorf("job %s, want failed", status)
			}
			if after := e.lifts(t); !slices.Equal(after, before) {
				t.Errorf("lifts = %+v, want %+v", after, before)
			}
			if n := e.counted(t); n != 1 {
				t.Errorf("%d lifts counted, want 1", n)
			}
			if liftAcknowledgedAt(t, &database.DB{Pool: e.owner}, e.activityID) == nil {
				t.Error("the finished review is lost")
			}
		})
	}
}

// Without a detection in the settings there is nothing to detect again. Only
// switching it off for the activity itself removes the lifts.
func TestRecalculationWithoutADetection(t *testing.T) {
	e := newLiftDecisionEnv(t)
	e.decide(t)
	for _, off := range []string{"enable_lift_detection = false", "enable_lift_detection = true, enable_lift_detection_osm = false, enable_lift_detection_heuristic = false"} {
		e.exec(t, `UPDATE user_enrichment_settings SET `+off+` WHERE user_id = $1`, e.userID)
		rec := e.call(t, e.h.RecalculateActivityLifts, e.activityID)
		if code := problemCode(t, rec); rec.Code != http.StatusConflict || code != "LIFT_DETECTION_OFF" {
			t.Errorf("%s: status %d, code %q", off, rec.Code, code)
		}
		if got := e.lifts(t); len(got) != 2 || e.counted(t) != 1 {
			t.Errorf("%s: lifts = %+v, %d counted", off, got, e.counted(t))
		}
	}

	if _, err := e.h.DB.SetLiftDetectionOverride(e.ctx, e.userID, e.activityID, new(false), new(false)); err != nil {
		t.Fatal(err)
	}
	if status := e.recalculate(t); status != "completed" {
		t.Errorf("job %s", status)
	}
	if got := e.lifts(t); len(got) != 0 || e.counted(t) != 0 {
		t.Errorf("lifts of the activity without detection = %+v, %d counted", got, e.counted(t))
	}
}

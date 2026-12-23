package database

import (
	"encoding/json"
	"testing"
	"time"
)

type takeoverFixture struct {
	db       *DB
	owner    string
	gear     string
	activity string
}

// newTakeoverFixture creates an account with one bike and one ride.
func newTakeoverFixture(t *testing.T, db *DB) takeoverFixture {
	t.Helper()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	activity := insertActivityForUsageTest(t, db, owner, gear, 12000, 60, 90, 25, 20)
	return takeoverFixture{db: db, owner: owner, gear: gear, activity: activity}
}

func (f takeoverFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f takeoverFixture) operations(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM workshop_operations WHERE user_id=$1`, f.owner).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f takeoverFixture) takenOver(t *testing.T) bool {
	t.Helper()
	var active bool
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM workshop_accounts WHERE user_id=$1 AND taken_over_at IS NOT NULL)`, f.owner).Scan(&active); err != nil {
		t.Fatal(err)
	}
	return active
}

type takeoverCheckRow struct {
	outcome, reason, zone, zoneSource string
	details, reconciliation           map[string]any
	revision                          *int64
	attempts                          int
	retry                             *time.Time
}

// check returns the stored outcome; a pending row holds none.
func (f takeoverFixture) check(t *testing.T) (takeoverCheckRow, bool) {
	t.Helper()
	var c takeoverCheckRow
	err := f.db.Pool.QueryRow(t.Context(), `SELECT outcome,reason,zone,zone_source,details,coalesce(reconciliation,'{}'),checked_revision,attempts,next_attempt_at
 FROM workshop_takeover_checks WHERE user_id=$1`, f.owner).Scan(&c.outcome, &c.reason, &c.zone, &c.zoneSource, &c.details, &c.reconciliation, &c.revision, &c.attempts, &c.retry)
	if err != nil || c.outcome == "pending" {
		return c, false
	}
	return c, true
}

// skips returns the number of attempts that stopped without an outcome and
// whether the sweep waits for the account.
func (f takeoverFixture) skips(t *testing.T) (int, bool) {
	t.Helper()
	var n int
	var waiting bool
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT skips, coalesce(skipped_until>now(),false) FROM workshop_takeover_checks WHERE user_id=$1`, f.owner).Scan(&n, &waiting); err != nil {
		t.Fatal(err)
	}
	return n, waiting
}

// overflowingTotals stores two part totals whose sum no count can hold, so
// that the legacy data does not reconcile. It returns one of the parts.
func (f takeoverFixture) overflowingTotals(t *testing.T) string {
	t.Helper()
	var part string
	for range 2 {
		if err := f.db.Pool.QueryRow(t.Context(), `INSERT INTO gear_components(user_id,name,type,status,total_distance_m) VALUES($1,'Wheel','bike.wheel','stored',1e308) RETURNING id`, f.owner).Scan(&part); err != nil {
			t.Fatal(err)
		}
	}
	return part
}

func (f takeoverFixture) takeoverState(t *testing.T) *WorkshopTakeoverState {
	t.Helper()
	view, err := f.db.WorkshopView(t.Context(), f.owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if view.Takeover == nil {
		t.Fatal("view without takeover state")
	}
	return view.Takeover
}

func TestWorkshopTakeoverStateJSON(t *testing.T) {
	raw, err := json.Marshal(WorkshopView{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["takeover"]; ok {
		t.Fatal("a view without state names the takeover")
	}
	raw, err = json.Marshal(WorkshopTakeoverState{State: WorkshopTakeoverStateChecking})
	if err != nil || string(raw) != `{"state":"checking"}` {
		t.Fatalf("minimal state %s: %v", raw, err)
	}
}

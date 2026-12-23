package database

import (
	"encoding/json"
	"testing"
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

package database

import (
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

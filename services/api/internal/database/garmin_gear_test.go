package database

import (
	"encoding/json"
	"testing"
	"time"
)

// takenOverMergeTest returns an account whose equipment is kept in the
// workshop history since the given time.
func takenOverMergeTest(t *testing.T, at time.Time) workshopMergeTest {
	t.Helper()
	db, owner := gearTestDB(t)
	x := workshopMergeTest{t, db, owner}
	x.commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	return x
}

func (x workshopMergeTest) typeOf(gearID string) (gearType string, settled bool) {
	x.t.Helper()
	if err := x.db.Pool.QueryRow(x.t.Context(), `SELECT type,garmin_type_settled FROM gear WHERE id=$1`, gearID).Scan(&gearType, &settled); err != nil {
		x.t.Fatal(err)
	}
	return gearType, settled
}

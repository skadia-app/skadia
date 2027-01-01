package tools

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A commit can report an error although the change was saved. The follow-up work
// belongs to the saved change, so it starts once, whether the first attempt was
// saved or undone.
func TestFollowUpWorkAfterLostCommit(t *testing.T) {
	for _, undone := range []bool{false, true} {
		for _, tool := range []string{"set_activity_gear", "batch_set_activity_gear"} {
			t.Run(fmt.Sprintf("%s/undone=%t", tool, undone), func(t *testing.T) {
				fx := newGearToolFixture(t)
				ride := fx.insertActivity(t, 1000, 600, 10, 10, 0, 0, 0)
				commit := &testdb.LostCommit{After: "pg_current_xact_id()", Undo: undone}
				b := newBoundTools(t, fx, commit)
				// Only the stored confirmations take part in the transaction.
				confirm := agent.NewConfirmationManagerWithPool(fx.pool, time.Minute)
				t.Cleanup(confirm.Close)
				b.gateway.Deps.Confirm = confirm
				started := 0
				b.gateway.launchSaved = func(work func()) {
					started++
					work()
				}
				var selected []string
				args := fmt.Sprintf(`{"gear_id":"%s","role_key":"primary"}`, fx.gearID)
				if tool == "batch_set_activity_gear" {
					selected = []string{ride}
				} else {
					args = fmt.Sprintf(`{"activity_id":"%s","gear_id":"%s","role_key":"primary"}`, ride, fx.gearID)
				}
				b.runOn(selected, tool, args, `count(*)=1 FROM activity_gear_assignments WHERE activity_id=$1 AND gear_id=$2 AND role_key='primary'`, ride, fx.gearID)
				commit.Require(t)
				if started != 1 {
					t.Errorf("follow-up work started %d times, want once", started)
				}
			})
		}
	}
}

// Only the attempt whose own transaction was saved starts the work, even if its
// caller has left. After a rollback another call made the change.
func TestFollowUpWorkBelongsToItsTransaction(t *testing.T) {
	fx := newGearToolFixture(t)
	e := newBoundTools(t, fx).gateway.ExecutionEnvelope
	ctx := dbaccount.As(t.Context(), fx.userID)
	for _, committed := range []bool{true, false} {
		started := 0
		e.launchSaved = func(work func()) { started++ }
		attempt := completedWrite{saved: savedActions{call: dbaccount.AsAgent(ctx), hooks: []func(context.Context){func(context.Context) {}}}}
		tx, err := fx.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), `SELECT pg_current_xact_id()::text`).Scan(&attempt.transaction); err != nil {
			t.Fatal(err)
		}
		if committed {
			err = tx.Commit(t.Context())
		} else {
			err = tx.Rollback(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
		left, cancel := context.WithCancel(ctx)
		cancel()
		e.startUnreported(left, attempt)
		if want := map[bool]int{true: 1}[committed]; started != want {
			t.Errorf("committed=%t: started %d times, want %d", committed, started, want)
		}
	}
}

package enrichment

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Only Exec is implemented: cleanup must not own the transaction lifecycle.
type liftCleanupTestTx struct {
	pgx.Tx
	calls   []string
	args    [][]any
	failAt  int
	failure error
}

func (tx *liftCleanupTestTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.calls = append(tx.calls, sql)
	tx.args = append(tx.args, args)
	if len(tx.calls) == tx.failAt {
		return pgconn.CommandTag{}, tx.failure
	}
	return pgconn.CommandTag{}, nil
}

func TestCleanupLiftDetectionTxOrderAndErrors(t *testing.T) {
	failure := errors.New("synthetic failure")
	for _, bothOff := range []bool{false, true} {
		labels := []string{"delete candidates", "null-out rejected audit segment_effort_id", "delete lift segment_efforts"}
		prefix := "enrichStreamLifts: "
		if bothOff {
			prefix += "both-off "
			labels[1] = "null-out rejected segment_effort_id"
		}
		for failAt := 0; failAt <= 3; failAt++ {
			t.Run(fmt.Sprintf("bothOff=%t/failAt=%d", bothOff, failAt), func(t *testing.T) {
				tx := &liftCleanupTestTx{failAt: failAt, failure: failure}
				err := cleanupLiftDetectionTx(t.Context(), tx, "owner", "activity", bothOff)
				wantCalls := 3
				if failAt == 0 {
					if err != nil {
						t.Fatal(err)
					}
				} else {
					wantCalls = failAt
					want := prefix + labels[failAt-1] + ": " + failure.Error()
					if !errors.Is(err, failure) || err.Error() != want {
						t.Fatalf("error=%v want %s", err, want)
					}
				}
				if len(tx.calls) != wantCalls {
					t.Fatalf("calls=%d want %d", len(tx.calls), wantCalls)
				}
				statements := []string{"DELETE FROM activity_lift_candidates", "UPDATE activity_lift_candidates", "DELETE FROM segment_efforts"}
				for i, sql := range tx.calls {
					if !strings.Contains(sql, statements[i]) || !strings.Contains(sql, "a.user_id = $2") || !reflect.DeepEqual(tx.args[i], []any{"activity", "owner"}) {
						t.Fatalf("statement %d or owner arguments changed: %s %v", i, sql, tx.args[i])
					}
				}
			})
		}
	}
}

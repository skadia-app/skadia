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

// Only Exec and Query are implemented: cleanup must not own the transaction
// lifecycle.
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

// Query answers the lookup of the affected lifts, which has to follow the locks.
func (tx *liftCleanupTestTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if len(tx.calls) != 2 {
		return nil, fmt.Errorf("query after %d statements: %s", len(tx.calls), sql)
	}
	return noRows{}, nil
}

type noRows struct{ pgx.Rows }

func (noRows) Next() bool { return false }
func (noRows) Close()     {}
func (noRows) Err() error { return nil }

func TestCleanupLiftDetectionTxOrderAndErrors(t *testing.T) {
	failure := errors.New("synthetic failure")
	for _, bothOff := range []bool{false, true} {
		labels := []string{"lock privacy zones", "lock segment effort replacement", "delete candidates", "null-out rejected audit segment_effort_id", "delete lift segment_efforts"}
		prefix := "enrichStreamLifts: "
		if bothOff {
			prefix += "both-off "
			labels[3] = "null-out rejected segment_effort_id"
		}
		for failAt := 0; failAt <= 5; failAt++ {
			t.Run(fmt.Sprintf("bothOff=%t/failAt=%d", bothOff, failAt), func(t *testing.T) {
				tx := &liftCleanupTestTx{failAt: failAt, failure: failure}
				_, err := cleanupLiftDetectionTx(t.Context(), tx, "owner", "activity", bothOff)
				wantCalls := 5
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
				// The zones come first: a zone change must not wait for the efforts.
				if !strings.Contains(tx.calls[0], "skadia_lock_privacy_zones") || !reflect.DeepEqual(tx.args[0], []any{"owner", false}) {
					t.Fatalf("first statement: %s %v", tx.calls[0], tx.args[0])
				}
				for i, sql := range tx.calls[min(2, len(tx.calls)):] {
					if !strings.Contains(sql, statements[i]) || !strings.Contains(sql, "a.user_id = $2") || !reflect.DeepEqual(tx.args[i+2], []any{"activity", "owner"}) {
						t.Fatalf("statement %d or owner arguments changed: %s %v", i, sql, tx.args[i+2])
					}
				}
			})
		}
	}
}

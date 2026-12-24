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

	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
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

// Query answers the lookup of the affected lifts, which has to follow the locks
// of the activity.
func (tx *liftCleanupTestTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if len(tx.calls) != 3 {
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
		labels := []string{"lock activity of segment efforts", "lock privacy zones", "lock segment effort replacement", "lock segments of efforts", "delete candidates", "null-out rejected audit segment_effort_id", "delete lift segment_efforts"}
		prefix := "enrichStreamLifts: "
		if bothOff {
			prefix += "both-off "
			labels[5] = "null-out rejected segment_effort_id"
		}
		for failAt := 0; failAt <= 7; failAt++ {
			t.Run(fmt.Sprintf("bothOff=%t/failAt=%d", bothOff, failAt), func(t *testing.T) {
				tx := &liftCleanupTestTx{failAt: failAt, failure: failure}
				_, err := cleanupLiftDetectionTx(t.Context(), tx, "owner", "activity", bothOff, []lifts.OSMLiftCandidate{{SegmentID: "lift"}})
				wantCalls := 7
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
				if !strings.Contains(tx.calls[0], "FROM activities") || !reflect.DeepEqual(tx.args[0], []any{"activity"}) {
					t.Fatalf("first statement: %s %v", tx.calls[0], tx.args[0])
				}
				statements := []string{"DELETE FROM activity_lift_candidates", "UPDATE activity_lift_candidates", "DELETE FROM segment_efforts"}
				// The zones come first: a zone change must not wait for the efforts.
				if len(tx.calls) > 1 && (!strings.Contains(tx.calls[1], "skadia_lock_privacy_zones") || !reflect.DeepEqual(tx.args[1], []any{"owner", false})) {
					t.Fatalf("second statement: %s %v", tx.calls[1], tx.args[1])
				}
				// Efforts are stored on the candidates later on.
				if len(tx.calls) > 3 && (!strings.Contains(tx.calls[3], "FROM segments") || !reflect.DeepEqual(tx.args[3], []any{[]string{"lift"}})) {
					t.Fatalf("lock of the lifts: %s %v", tx.calls[3], tx.args[3])
				}
				for i, sql := range tx.calls[min(4, len(tx.calls)):] {
					if !strings.Contains(sql, statements[i]) || !strings.Contains(sql, "a.user_id = $2") || !reflect.DeepEqual(tx.args[i+4], []any{"activity", "owner"}) {
						t.Fatalf("statement %d or owner arguments changed: %s %v", i, sql, tx.args[i+4])
					}
				}
			})
		}
	}
}

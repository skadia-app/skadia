package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
)

// recordQuerier records the arguments of Exec and fails the first fails
// calls.
type recordQuerier struct {
	fails int
	args  [][]any
}

func (q *recordQuerier) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	q.args = append(q.args, args)
	if len(q.args) <= q.fails {
		return pgconn.CommandTag{}, errors.New("db down")
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (q *recordQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("not used")
}

func (q *recordQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

func TestRecordGeodataSegmentBuild(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured func(string) bool
		want       string
	}{
		{"with the capability", func(string) bool { return true }, "true"},
		{"without it", func(c string) bool { return c != capabilities.KeyBRouterSegmentBuild }, "false"},
	} {
		q := &recordQuerier{fails: 2}
		recordGeodataSegmentBuild(context.Background(), q, tc.configured, time.Millisecond)
		if len(q.args) != 3 || q.args[2][1] != tc.want {
			t.Errorf("%s: calls %v, want 3 with value %s", tc.name, q.args, tc.want)
		}
	}

	// A stopped context ends the retries.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	q := &recordQuerier{fails: 100}
	recordGeodataSegmentBuild(ctx, q, func(string) bool { return true }, time.Hour)
	if len(q.args) != 1 {
		t.Errorf("after stop: %d calls", len(q.args))
	}
}

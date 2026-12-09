package database

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestListTimescaleJobs_ReadsJobsWithStats(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	var present bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('timescaledb_information.jobs') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	if !present {
		t.Skip("TimescaleDB views not available in the test database")
	}
	jobs, err := (&DB{Pool: pool}).ListTimescaleJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) == 0 {
		t.Fatal("expected the built-in database jobs")
	}
	var policy *TimescaleJob
	for i, j := range jobs {
		if j.Name == "" || j.ProcName == "" || j.ScheduleIntervalS <= 0 {
			t.Errorf("incomplete job %+v", j)
		}
		if i > 0 && jobs[i-1].JobID >= j.JobID {
			t.Errorf("not ordered by job id: %d then %d", jobs[i-1].JobID, j.JobID)
		}
		if j.ProcName == "policy_compression" {
			policy = &jobs[i]
		}
	}
	if policy == nil {
		t.Skip("no compression policy in the test database")
	}
	// NextStart stays NULL until the TimescaleDB job scheduler has scheduled the job, so it is not asserted.
	if policy.HypertableName == nil || *policy.HypertableName == "" {
		t.Errorf("compression policy lacks hypertable: %+v", *policy)
	}
}

// fakeJobsQuerier answers the view guard with a fixed value and fails on any
// further query.
type fakeJobsQuerier struct {
	present bool
	queried bool
}

type fakeBoolRow struct{ v bool }

func (r fakeBoolRow) Scan(dest ...any) error {
	*(dest[0].(*bool)) = r.v
	return nil
}

func (f *fakeJobsQuerier) QueryRow(context.Context, string, ...any) pgx.Row {
	return fakeBoolRow{v: f.present}
}

func (f *fakeJobsQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	f.queried = true
	return nil, context.Canceled
}

func TestListTimescaleJobs_EmptyWithoutViews(t *testing.T) {
	q := &fakeJobsQuerier{present: false}
	jobs, err := listTimescaleJobs(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if jobs == nil || len(jobs) != 0 {
		t.Fatalf("want non-nil empty list, got %#v", jobs)
	}
	if q.queried {
		t.Fatal("must not query the views when they are missing")
	}
}

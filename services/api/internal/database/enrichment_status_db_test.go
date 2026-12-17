package database

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGetEnrichmentModuleStatus_IterationError(t *testing.T) {
	for _, tc := range []struct {
		name string
		data [][2]string
	}{
		{name: "before first row"},
		{name: "after partial result", data: [][2]string{{"summits", "lookup failed"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := &enrichmentStatusTestRows{data: tc.data, iterationErr: context.Canceled}
			q := &enrichmentStatusTestQueryer{t: t, rows: rows}

			got, err := getEnrichmentModuleStatus(context.Background(), q, "test-activity")
			if !errors.Is(err, context.Canceled) {
				t.Errorf("want iterator error, got %v", err)
			}
			if got != nil {
				t.Errorf("must not return status from incomplete rows, got %+v", got)
			}
			if q.presenceQueries != 0 {
				t.Errorf("must stop before presence query, got %d queries", q.presenceQueries)
			}
			if !rows.closed {
				t.Error("error rows were not closed")
			}
		})
	}
}

func TestGetEnrichmentModuleStatus_CompleteRows(t *testing.T) {
	rows := &enrichmentStatusTestRows{data: [][2]string{{"summits", "lookup failed"}}}
	q := &enrichmentStatusTestQueryer{
		t: t, rows: rows, counts: [10]int{2, 0, 3}, gastronomy: true,
	}

	got, err := getEnrichmentModuleStatus(context.Background(), q, "test-activity")
	if err != nil {
		t.Fatal(err)
	}
	want := []model.EnrichmentModuleStatus{
		{Name: "summits", Status: "error", Count: 2, Error: "lookup failed"},
		{Name: "lifts", Status: "no_data"},
		{Name: "settlements", Status: "no_data"},
		{Name: "borders", Status: "no_data"},
		{Name: "water", Status: "completed", Count: 3},
		{Name: "forests", Status: "no_data"},
		{Name: "surfaces", Status: "no_data"},
		{Name: "stops", Status: "completed"},
		{Name: "intervals", Status: "no_data"},
		{Name: "ascents", Status: "no_data"},
		{Name: "embeddings", Status: "no_data"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("status = %+v, want %+v", got, want)
	}
	if q.presenceQueries != 1 || !rows.closed {
		t.Errorf("presence queries = %d, rows closed = %v", q.presenceQueries, rows.closed)
	}
}

func TestGetEnrichmentModuleStatus_ScanError(t *testing.T) {
	wantErr := errors.New("cannot scan module")
	rows := &enrichmentStatusTestRows{data: [][2]string{{"summits", "lookup failed"}}, scanErr: wantErr}
	q := &enrichmentStatusTestQueryer{t: t, rows: rows}

	got, err := getEnrichmentModuleStatus(context.Background(), q, "test-activity")
	if !errors.Is(err, wantErr) || got != nil {
		t.Errorf("want nil result and scan error, got %+v, %v", got, err)
	}
	if q.presenceQueries != 0 || !rows.closed {
		t.Errorf("presence queries = %d, rows closed = %v", q.presenceQueries, rows.closed)
	}
}

type enrichmentStatusTestQueryer struct {
	t               *testing.T
	rows            *enrichmentStatusTestRows
	counts          [10]int
	gastronomy      bool
	presenceQueries int
}

func (q *enrichmentStatusTestQueryer) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	q.checkActivityID(args)
	return q.rows, nil
}

func (q *enrichmentStatusTestQueryer) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	q.checkActivityID(args)
	q.presenceQueries++
	return enrichmentStatusTestPresenceRow{counts: q.counts, gastronomy: q.gastronomy}
}

func (q *enrichmentStatusTestQueryer) checkActivityID(args []any) {
	q.t.Helper()
	if len(args) != 1 || args[0] != "test-activity" {
		q.t.Fatalf("unexpected query arguments: %v", args)
	}
}

type enrichmentStatusTestPresenceRow struct {
	counts     [10]int
	gastronomy bool
}

func (r enrichmentStatusTestPresenceRow) Scan(dest ...any) error {
	for i, n := range r.counts {
		*dest[i].(*int) = n
	}
	*dest[10].(*bool) = r.gastronomy
	return nil
}

type enrichmentStatusTestRows struct {
	pgx.Rows
	data         [][2]string
	index        int
	iterationErr error
	scanErr      error
	closed       bool
}

func (r *enrichmentStatusTestRows) Close() { r.closed = true }

func (r *enrichmentStatusTestRows) Err() error {
	if !r.closed {
		return nil
	}
	return r.iterationErr
}

func (r *enrichmentStatusTestRows) Next() bool {
	if r.closed || r.index == len(r.data) {
		r.Close()
		return false
	}
	r.index++
	return true
}

func (r *enrichmentStatusTestRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		r.Close()
		return r.scanErr
	}
	*dest[0].(*string) = r.data[r.index-1][0]
	*dest[1].(*string) = r.data[r.index-1][1]
	return nil
}

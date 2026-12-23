package database

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type workoutReadTrace struct {
	mu       sync.Mutex
	begin    string
	cancelAt string
	cancel   context.CancelFunc
}

func (tr *workoutReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if strings.HasPrefix(data.SQL, "begin") {
		tr.begin = data.SQL
	}
	if tr.cancel != nil && strings.Contains(data.SQL, tr.cancelAt) {
		tr.cancel()
	}
	return ctx
}
func (*workoutReadTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestWorkoutReadsUseReadOnlySnapshotAndDiscardFailedResults(t *testing.T) {
	fixture := testdb.Open(t)
	user, id := uuid.NewString(), uuid.NewString()
	if _, err := fixture.Exec(t.Context(), `INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test')`, user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := fixture.Exec(ctx, `DELETE FROM users WHERE id=$1`, user); err != nil {
			t.Error(err)
		}
	})
	if _, err := fixture.Exec(t.Context(), `INSERT INTO workouts(id,user_id,name) VALUES($1,$2,'Synthetic template')`, id, user); err != nil {
		t.Fatal(err)
	}
	cfg := fixture.Config()
	cfg.MaxConns = 1
	tr := &workoutReadTrace{}
	cfg.ConnConfig.Tracer = tr
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &DB{Pool: pool}
	for _, operation := range []string{"list", "detail"} {
		t.Run(operation, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if operation == "list" {
				if rows, err := db.ListWorkouts(ctx, user, 20, 0); err != nil || len(rows) != 1 {
					t.Fatalf("list: %v %v", rows, err)
				}
			} else {
				if row, _, _, err := db.GetWorkout(ctx, id, user); err != nil || row == nil {
					t.Fatalf("detail: %v %v", row, err)
				}
			}
			tr.mu.Lock()
			begin := tr.begin
			tr.mu.Unlock()
			if begin != "begin isolation level repeatable read read only" {
				t.Fatalf("begin = %q", begin)
			}
			for _, at := range []string{"commit", "FROM public.workouts w"} {
				ctx, cancel := context.WithCancel(t.Context())
				tr.mu.Lock()
				tr.cancelAt = at
				tr.cancel = cancel
				tr.mu.Unlock()
				if operation == "list" {
					rows, err := db.ListWorkouts(ctx, user, 20, 0)
					if err == nil || rows != nil {
						t.Fatalf("failed list must not publish rows: %v %v", rows, err)
					}
				} else {
					row, steps, refs, err := db.GetWorkout(ctx, id, user)
					if err == nil || row != nil || steps != nil || refs != nil {
						t.Fatalf("failed detail must not publish partial result: %v %v %v %v", row, steps, refs, err)
					}
				}
				cancel()
				tr.mu.Lock()
				tr.cancel = nil
				tr.mu.Unlock()
			}
		})
	}
	for _, invalid := range []string{"", uuid.Nil.String(), "not-an-account"} {
		if rows, err := db.ListWorkouts(t.Context(), invalid, 20, 0); err == nil || rows != nil {
			t.Fatal("invalid account returned results")
		}
		if row, steps, refs, err := db.GetWorkout(t.Context(), id, invalid); err == nil || row != nil || steps != nil || refs != nil {
			t.Fatal("invalid account returned detail")
		}
	}
	// A later valid account read remains available after either cancellation.
	if rows, err := db.ListWorkouts(t.Context(), user, 20, 0); err != nil || len(rows) != 1 {
		t.Fatalf("read after rollback: %v %v", rows, err)
	}
}

type workoutFailedQuery struct {
	Querier
	err error
}

func (q workoutFailedQuery) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, q.err
}

func TestWorkoutDetailDoesNotTreatStepFailureAsEmpty(t *testing.T) {
	fixture := testdb.Open(t)
	tx, err := fixture.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	user, id := uuid.NewString(), uuid.NewString()
	if _, err = tx.Exec(t.Context(), `INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test')`, user); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), `INSERT INTO workouts(id,user_id) VALUES($1,$2)`, id, user); err != nil {
		t.Fatal(err)
	}
	for _, failure := range []error{context.Canceled, &pgconn.PgError{Code: "42501", Message: "synthetic read permission failure"}, errors.New("synthetic row read failure")} {
		row, steps, refs, err := getWorkout(t.Context(), workoutFailedQuery{Querier: tx, err: failure}, id, user)
		if !errors.Is(err, failure) || row != nil || steps != nil || refs != nil {
			t.Fatalf("step failure became partial success: %v %v %v %v", row, steps, refs, err)
		}
	}
}

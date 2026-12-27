package dbaccount

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestBulkInsertPolicies(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	user := uuid.New()
	if _, err := db.Exec(ctx, "INSERT INTO users (id,username,registration_source) VALUES ($1,$1::uuid::text,'test')", user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(context.WithoutCancel(ctx), "DELETE FROM users WHERE id=$1", user); err != nil {
			t.Error(err)
		}
	})
	pool, _ := switchPool(t, Strict, 1, 2)
	own := As(ctx, user.String())
	for _, tc := range []struct {
		table, field, value, date, code string
	}{
		{"activities", "sport_type", "running", "started_at", "42501"},
		{"health_snapshots", "source_type", "manual", "measured_at_utc", "44000"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			tx, err := pool.Begin(own)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "CREATE TEMP TABLE users(dummy int) ON COMMIT DROP"); err != nil {
				t.Fatal(err)
			}
			var bound bool
			if err := tx.QueryRow(ctx, "SELECT id=$1 FROM users", user).Scan(&bound); err != nil || !bound {
				t.Fatalf("bound users view: %v", err)
			}
			for n, id := range []uuid.UUID{user, uuid.New()} {
				count, err := CopyFrom(own, tx, tc.table, []string{"user_id", tc.field, tc.date}, pgx.CopyFromRows([][]any{{id, tc.value, time.Date(2036, 1, n+1, 0, 0, 0, 0, time.UTC)}}))
				if n == 0 {
					if count != 1 || err != nil {
						t.Fatalf("own insert %d: %v", count, err)
					}
				} else if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != tc.code {
					t.Fatalf("foreign insert: %v", err)
				}
			}
		})
	}
}

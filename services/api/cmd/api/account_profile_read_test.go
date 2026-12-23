package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

func accountProfileReadTestPool(t *testing.T, fixture *pgxpool.Pool) (*pgxpool.Pool, func(*testing.T)) {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = 1
	role := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	checkIdle := func(t *testing.T) {
		t.Helper()
		var session, effective, account, root, mode string
		var canReadUsers bool
		if err := pool.QueryRow(t.Context(), `SELECT session_user, current_user,
			COALESCE(current_setting('app.current_user_id',true),''),
			COALESCE(current_setting('skadia.activity_measurement_id',true),''),
			COALESCE(current_setting('skadia.activity_measurement_mode',true),''),
			has_any_column_privilege(current_user,'public.users','SELECT')`).
			Scan(&session, &effective, &account, &root, &mode, &canReadUsers); err != nil {
			t.Fatal(err)
		}
		if session != cfg.ConnConfig.User || effective != role || account != "" || root != "" || mode != "" || canReadUsers {
			t.Fatalf("expected idle readonly session without account scope or direct profile reads; role=%s account=%t root=%t mode=%t users=%t",
				effective, account != "", root != "", mode != "", canReadUsers)
		}
	}
	return pool, checkIdle
}

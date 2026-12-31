package migrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// CheckStart returns an error unless the database is ready for connections
// with identities: a schema that fits this program and access rules that are
// completely installed and unchanged since then. The error names every
// problem and its remedy. Points that do not keep the server from starting
// are logged.
//
// The check only reads. It waits while a process migrates the database, and
// several processes can check at once.
func CheckStart(ctx context.Context, pool *pgxpool.Pool) error {
	return checkStart(ctx, pool, runLockWait)
}

type startCheckQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func checkStart(ctx context.Context, pool *pgxpool.Pool, wait dbutil.SessionLockWait) error {
	program, err := LatestEmbeddedVersion()
	if err != nil {
		return err
	}
	lock, err := dbutil.WaitSharedSessionLock(ctx, pool, dbutil.SchemaMigrationsLockKey, "schema migrations", wait)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	return startProblems(ctx, lock.Conn(), program)
}

func startProblems(ctx context.Context, db startCheckQuerier, program int64) error {
	rows, err := db.Query(ctx, `SELECT stops, problem, advice FROM skadia_rules.start_problems($1)`, program)
	if err != nil {
		return fmt.Errorf("check the access rules: %w", err)
	}
	var problems []error
	var stops bool
	var problem, advice string
	if _, err := pgx.ForEachRow(rows, []any{&stops, &problem, &advice}, func() error {
		if stops {
			problems = append(problems, fmt.Errorf("%s %s", problem, advice))
		} else {
			slog.Warn("A database object is outside the access rules", "problem", problem, "advice", advice)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("check the access rules: %w", err)
	}
	return errors.Join(problems...)
}

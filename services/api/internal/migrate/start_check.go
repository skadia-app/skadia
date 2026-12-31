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
	return checkStart(ctx, pool, runLockWait, startProblems)
}

// CheckServerLogin is CheckStart for a server with a login of its own, which
// may read nothing but the result of this check. devAuth is the setting of
// the server; the setup has prepared the development account accordingly.
func CheckServerLogin(ctx context.Context, pool *pgxpool.Pool, devAuth bool) error {
	return checkStart(ctx, pool, runLockWait, func(ctx context.Context, db startCheckQuerier, program int64) error {
		return readProblems(ctx, db, serverLoginProblemsSQL, program, devAuth)
	})
}

const serverLoginProblemsSQL = `SELECT stops, problem, advice FROM public.skadia_start_problems($1, $2)`

type startCheckQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func checkStart(ctx context.Context, pool *pgxpool.Pool, wait dbutil.SessionLockWait, problems func(context.Context, startCheckQuerier, int64) error) error {
	program, err := LatestEmbeddedVersion()
	if err != nil {
		return err
	}
	lock, err := dbutil.WaitSharedSessionLock(ctx, pool, dbutil.SchemaMigrationsLockKey, "schema migrations", wait)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	return problems(ctx, lock.Conn(), program)
}

func startProblems(ctx context.Context, db startCheckQuerier, program int64) error {
	return readProblems(ctx, db, `SELECT stops, problem, advice FROM skadia_rules.start_problems($1)`, program)
}

func readProblems(ctx context.Context, db startCheckQuerier, query string, args ...any) error {
	rows, err := db.Query(ctx, query, args...)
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
			slog.Warn("The check of the database before the start found a point that does not stop the server", "problem", problem, "advice", advice)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("check the access rules: %w", err)
	}
	return errors.Join(problems...)
}

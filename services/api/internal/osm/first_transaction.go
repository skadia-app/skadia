package osm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	errUncertain    = errors.New("import transaction outcome unknown")
	errRecordFailed = errors.New("publish region record")
)

// Only a confirmed rollback can permit another attempt. A failed COMMIT
// can mean that the server committed and only the reply was lost.
func importTransaction(ctx context.Context, conn *pgxpool.Conn, fn func(pgx.Tx) error) error {
	tx, err := beginImport(ctx, conn)
	if err != nil {
		return err
	}
	return finishImport(ctx, tx, fn(tx))
}

func beginImport(ctx context.Context, conn *pgxpool.Conn) (pgx.Tx, error) {
	// A snapshot fixed by an earlier job lookup could hide a writer that
	// commits while we wait for the public table locks.
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("%w: begin: %w", errUncertain, err)
	}
	return tx, nil
}

func finishImport(ctx context.Context, tx pgx.Tx, err error) error {
	if err != nil {
		rollback, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if rb := tx.Rollback(rollback); rb != nil {
			return fmt.Errorf("%w: %w (rollback: %v)", errUncertain, err, rb)
		}
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit: %w", errUncertain, err)
	}
	return nil
}

// RequireCurrentSchema wraps errors reading the version. Only a successful
// read with a different or dirty version is a reason to use the old path.
func schemaMismatch(err error) error {
	if errors.Unwrap(err) != nil {
		return err
	}
	return fmt.Errorf("%w: %v", errUseMerge, err)
}

func canMerge(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, errUncertain) || errors.Is(err, errRecordFailed) {
		return false
	}
	if errors.Is(err, errUseMerge) {
		return true
	}
	// The merge asks for the job in the same way, so a refusal of the check
	// would only come back after its work. A lock that is taken goes away.
	if errors.Is(err, errJobCheck) && !isLockTimeout(err) {
		return false
	}
	// Opt in to definite SQL failures, never to I/O, resource, shutdown,
	// transport errors or an unknown outcome.
	pg, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || !serverError(pg) || len(pg.Code) != 5 {
		return false
	}
	switch pg.Code {
	case "55P03", "XX000":
		return true
	}
	switch pg.Code[:2] {
	case "0A", "22", "23", "2B", "42":
		return true
	}
	return false
}

type importSequence struct {
	ownedSequence
	oid    uint32
	last   int64
	called bool
}

func (s importSequence) first() int64 {
	if s.called {
		return s.last + 1
	}
	return s.last
}

func readImportSequence(ctx context.Context, tx pgx.Tx, o ownedSequence) (importSequence, error) {
	s := importSequence{ownedSequence: o}
	if !validSchemaRe.MatchString(o.seq) {
		return s, fmt.Errorf("%w: unfamiliar sequence name", errUseMerge)
	}
	var ordinary bool
	err := tx.QueryRow(ctx, `SELECT seqrelid,seqincrement=1 AND seqcache=1 AND NOT seqcycle AND last_value<seqmax,last_value,is_called
		FROM pg_sequence, public.`+o.seq+` WHERE seqrelid=$1::text::regclass`, "public."+o.seq).Scan(&s.oid, &ordinary, &s.last, &s.called)
	if err != nil {
		return s, err
	}
	if !ordinary {
		return s, fmt.Errorf("%w: unsupported or exhausted sequence %s", errUseMerge, o.seq)
	}
	return s, nil
}

func isConnectionLimit(err error) bool {
	pg, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pg.Code == "53300"
}

func serverError(pg *pgconn.PgError) bool {
	if pg.SeverityUnlocalized != "" {
		return pg.SeverityUnlocalized == "ERROR"
	}
	return pg.Severity == "ERROR"
}

// Server timeouts and external cancellations share SQLSTATE 57014. Limit
// recovery to reads that exhausted a budget we set ourselves. Job cancellation
// is independently checked on the context and the job row before any write.
func budgetExpired(err error, deadline time.Time) bool {
	pg, ok := errors.AsType[*pgconn.PgError](err)
	return ok && serverError(pg) && pg.Code == "57014" && !time.Now().Before(deadline)
}

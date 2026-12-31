package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

const swapBudget = 5 * time.Second

var (
	errJobLost  = errors.New("map data job cancelled or no longer owned")
	errJobCheck = errors.New("check map data job")
	errSwapBusy = errors.New("import publication lock busy")
)

type jobLock int

const (
	readJob jobLock = iota
	finishMerge
	publishJob
)

// The worker pool sets skadia.worker_id at connection creation. Completion
// also takes the job before the area. A long region merge checks ownership
// without locking and fences the commit with a short second check.
func checkImportJob(ctx context.Context, tx pgx.Tx, job, region string, mode jobLock) error {
	return dbaccount.InSystem(ctx, tx, dbaccount.Maps, func(ctx context.Context) error {
		return lockImportJob(ctx, tx, job, region, mode)
	})
}

func lockImportJob(ctx context.Context, tx pgx.Tx, job, region string, mode jobLock) error {
	clause := ""
	if mode != readJob {
		clause = " FOR UPDATE"
		if mode == publishJob {
			clause += " NOWAIT"
		}
	}
	var ok bool
	err := withRowRules(ctx, tx, func() error {
		return tx.QueryRow(ctx, `SELECT true FROM background_jobs WHERE id=$1::uuid
		AND worker_id=nullif(current_setting('skadia.worker_id',true),'')
		AND status='running' AND cancel_requested_at IS NULL`+clause, job).Scan(&ok)
	})
	if err == nil {
		err = tx.QueryRow(ctx, `SELECT true FROM geo_areas WHERE working_job_id=$1::uuid AND id=$2`+clause, job, region).Scan(&ok)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return errJobLost
	}
	return err
}

// withRowRules runs one query with the row rules of its tables. The
// publication turns them off for its transaction, and the server then
// refuses a role with a purpose any table that has rules for it, such as
// the jobs. The setting is as before afterwards, also when the query finds
// nothing. A failed statement ends the part or the transaction, which takes
// the setting back.
func withRowRules(ctx context.Context, tx pgx.Tx, query func() error) error {
	if !dbaccount.Bound(tx) {
		return query()
	}
	var before string
	if err := tx.QueryRow(ctx, "SELECT current_setting('row_security')").Scan(&before); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "SET LOCAL row_security=on"); err != nil {
		return err
	}
	err := query()
	if tx.Conn().PgConn().TxStatus() != 'T' {
		return err
	}
	if _, back := tx.Exec(ctx, "SET LOCAL row_security="+before); back != nil {
		return errors.Join(back, err)
	}
	return err
}

// writeForJob runs a long change to the map tables for the job that applies
// region. It checks ownership without locking before the change and with
// locks after it. Until the caller commits, the job cannot end or be
// cancelled and the area cannot move to another job, so the caller commits
// without slow work in between. An empty job is a caller outside an area
// run; it has no owner to lose.
func writeForJob(ctx context.Context, tx pgx.Tx, job, region string, write func() error) error {
	if job == "" {
		return write()
	}
	if err := checkImportJob(ctx, tx, job, region, readJob); err != nil {
		return jobCheckError(err)
	}
	if err := write(); err != nil {
		return err
	}
	return jobCheckError(checkImportJob(ctx, tx, job, region, finishMerge))
}

// jobCheckError marks a failure to read the job or the area, which says
// nothing about the map tables the change wrote.
func jobCheckError(err error) error {
	if err == nil || errors.Is(err, errJobLost) {
		return err
	}
	return fmt.Errorf("%w: %w", errJobCheck, err)
}

// jobTxOptions starts the transaction of a change for job as read
// committed: the check before the commit must see a job or area change
// committed meanwhile. A caller without a job keeps the session default.
func jobTxOptions(job string) pgx.TxOptions {
	if job == "" {
		return pgx.TxOptions{}
	}
	return pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
}

type recordImport func(context.Context, pgx.Tx) error

func (b *importBuild) swap(ctx context.Context, conn *pgxpool.Conn, job string, record recordImport, wait time.Duration) error {
	until := time.Now().Add(wait)
	for {
		err := b.attempt(ctx, conn, job, record)
		if !errors.Is(err, errSwapBusy) || errors.Is(err, errUncertain) {
			return err
		}
		if time.Until(until) < 3*time.Second+privateLockBudget+swapBudget {
			return fmt.Errorf("%w: publication locks still busy: %w", errUseMerge, err)
		}
		slog.Info("osm import: waiting to publish map tables", "reason", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

func (b *importBuild) attempt(ctx context.Context, conn *pgxpool.Conn, job string, record recordImport) error {
	tx, err := beginImport(ctx, conn)
	if err != nil {
		return err
	}
	// Take the private locks before the job, area or any public relation.
	// An automatic vacuum on a newly built table must not stall map readers.
	if _, err := tx.Exec(ctx, privateTimeouts); err != nil {
		return finishImport(ctx, tx, err)
	}
	deadline := time.Now().Add(privateLockBudget)
	_, err = tx.Exec(ctx, "LOCK TABLE "+strings.Join(importNames(b.schema), ",")+" IN ACCESS EXCLUSIVE MODE")
	if err != nil {
		if isLockTimeout(err) || budgetExpired(err, deadline) {
			err = fmt.Errorf("%w: built tables: %w", errSwapBusy, err)
		}
		return finishImport(ctx, tx, err)
	}

	publish, cancel := context.WithTimeout(ctx, swapBudget)
	defer cancel()
	return finishImport(publish, tx, b.publish(publish, tx, job, record))
}

func (b *importBuild) publish(ctx context.Context, tx pgx.Tx, job string, record recordImport) error {
	deadline := time.Now().Add(time.Second)
	if err := b.lockSwap(ctx, tx, job, deadline); err != nil {
		if isLockTimeout(err) || budgetExpired(err, deadline.Add(-time.Millisecond)) {
			return fmt.Errorf("%w: %w", errSwapBusy, err)
		}
		return err
	}
	verifyBy := time.Now().Add(2 * time.Second)
	// The last lock statement can leave as little as a millisecond
	// on the session. Give schema validation its own read budget.
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout='2s'"); err != nil {
		return err
	}
	if err := b.verify(ctx, tx); err != nil {
		if budgetExpired(err, verifyBy) {
			return fmt.Errorf("%w: verification timed out", errUseMerge)
		}
		return err
	}
	if _, err := tx.Exec(ctx, b.swapSQL()); err != nil {
		return err
	}
	if err := dbaccount.InSystem(ctx, tx, dbaccount.Maps, func(ctx context.Context) error { return record(ctx, tx) }); err != nil {
		if isLockTimeout(err) {
			return fmt.Errorf("%w: region record: %w", errSwapBusy, err)
		}
		return fmt.Errorf("%w: %w", errRecordFailed, err)
	}
	return nil
}

func (b *importBuild) lockSwap(ctx context.Context, tx pgx.Tx, job string, deadline time.Time) error {
	if err := dbaccount.PrepareMapImport(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL row_security=off;
		SET LOCAL lock_timeout='900ms'; SET LOCAL statement_timeout='1s'`); err != nil {
		return err
	}
	if err := checkImportJob(ctx, tx, job, b.region, publishJob); err != nil {
		return fmt.Errorf("job or area: %w", jobCheckError(err))
	}
	var found bool
	if err := dbaccount.InSystem(ctx, tx, dbaccount.Maps, func(ctx context.Context) error {
		return tx.QueryRow(ctx, "SELECT true FROM public.osm_import_regions WHERE region_id=$1 FOR UPDATE NOWAIT", b.region).Scan(&found)
	}); err != nil {
		return fmt.Errorf("lock import record: %w", err)
	}
	var acquired bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", dbutil.SchemaMigrationsLockKey).Scan(&acquired); err != nil {
		return fmt.Errorf("schema migration lock: %w", err)
	}
	if !acquired {
		return fmt.Errorf("%w: schema migration", errSwapBusy)
	}

	// LOCK TABLE does not accept sequences. A transactional rename and
	// rename back takes AccessExclusiveLock without altering ownership,
	// settings or the counter. Only the transaction sees the temporary name.
	names := importNames("public")
	stmts := []string{"LOCK TABLE " + strings.Join(names, ",") + " IN ACCESS EXCLUSIVE MODE"}
	for _, t := range b.tables {
		for _, s := range t.sequences {
			stmts = append(stmts, "ALTER SEQUENCE public."+s.seq+" RENAME TO "+b.schema,
				"ALTER SEQUENCE public."+b.schema+" RENAME TO "+s.seq)
		}
	}
	// One server statement bounds the combined wait across all relations.
	if time.Now().After(deadline) {
		return fmt.Errorf("%w: no time left for public tables", errSwapBusy)
	}
	if err := setStatementBudget(ctx, tx, deadline); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DO $$ BEGIN "+strings.Join(stmts, ";")+"; END $$"); err != nil {
		return fmt.Errorf("public tables or sequences: %w", err)
	}
	return nil
}

func (b *importBuild) verify(ctx context.Context, tx pgx.Tx) error {
	if err := b.checkSchema(ctx, tx); err != nil {
		return schemaMismatch(err)
	}
	if err := checkEmpty(ctx, tx); err != nil {
		return err
	}
	old, err := readImportCatalog(ctx, tx, "public")
	if err != nil {
		return err
	}
	if !old.matches(b.catalog) {
		return fmt.Errorf("%w: public definitions changed", errUseMerge)
	}
	next, err := readImportCatalog(ctx, tx, b.schema)
	if err != nil {
		return err
	}
	for _, t := range b.tables {
		if err := t.checkSequences(ctx, tx); err != nil {
			return err
		}
		for _, ix := range t.missing {
			if _, exists := old.indexes[ix.Name]; exists {
				return fmt.Errorf("%w: conflicting index %s", errUseMerge, ix.Name)
			}
			old.indexes[ix.Name] = strings.Replace(ix.CreateSQL("public", false), " IF NOT EXISTS", "", 1)
		}
	}
	if !maps.Equal(old.indexes, next.indexes) {
		return fmt.Errorf("%w: index definitions differ", errUseMerge)
	}
	for name, def := range old.tables {
		if def != next.tables[name] {
			return fmt.Errorf("%w: definition of %s differs", errUseMerge, name)
		}
	}
	return nil
}

func (t *buildTable) checkSequences(ctx context.Context, tx pgx.Tx) error {
	owned, err := readOwnedSequences(ctx, tx, "public", t.Name)
	if err != nil {
		return err
	}
	if !slices.Equal(t.owned, owned) {
		return fmt.Errorf("%w: sequence ownership changed on %s", errUseMerge, t.Name)
	}
	for _, s := range t.sequences {
		current, err := readImportSequence(ctx, tx, s.ownedSequence)
		if err != nil {
			return err
		}
		if s != current || s.first()+t.rows < s.first() {
			return fmt.Errorf("%w: sequence %s changed or exhausted", errUseMerge, s.seq)
		}
	}
	return nil
}

func (b *importBuild) swapSQL() string {
	var release, move, advance []string
	for _, t := range b.tables {
		move = append(move, "ALTER TABLE "+b.schema+"."+t.Name+" SET SCHEMA public")
		for _, s := range t.sequences {
			alter := "ALTER SEQUENCE public." + s.seq
			release = append(release, alter+" OWNED BY NONE")
			if t.rows > 0 {
				alter += fmt.Sprintf(" RESTART WITH %d", s.first()+t.rows)
			}
			advance = append(advance, alter+" OWNED BY public."+t.Name+"."+s.col)
		}
	}
	release = append(release, "DROP TABLE "+strings.Join(importNames("public"), ","))
	return strings.Join(append(append(release, move...), advance...), ";") + ";DROP SCHEMA " + b.schema
}

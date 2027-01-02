package queryrights

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrOpen says that the rights of the role do not match the list.
var ErrOpen = errors.New("the function rights of the free queries do not match the list")

// needed is the condition for a function p that the role keeps, with the names
// in $1. Besides the named functions, queries use those behind operators,
// casts and index support. Volatile functions are never needed.
const needed = `(p.provolatile <> 'v' AND (p.proname = ANY ($1::text[])
	OR p.oid IN (SELECT oprcode::oid FROM pg_catalog.pg_operator)
	OR p.oid IN (SELECT castfunc FROM pg_catalog.pg_cast)
	OR p.oid IN (SELECT amproc::oid FROM pg_catalog.pg_amproc)))`

// inReach is the condition for a function p in schema n that a role can name.
// The list covers the functions of extensions and migrations.
const inReach = `n.nspname NOT IN ('pg_catalog', 'information_schema')
	AND pg_catalog.has_schema_privilege(%[1]s, n.oid, 'USAGE')`

func names() []string {
	return append(slices.Sorted(maps.Keys(Callable)), behind...)
}

// Check returns ErrOpen if the rights of the current role do not match the
// list, for example after an extension was updated.
func Check(ctx context.Context, tx pgx.Tx) error {
	return check(ctx, tx, "current_user")
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func check(ctx context.Context, q querier, role string) error {
	var open bool
	if err := q.QueryRow(ctx, fmt.Sprintf(`
		SELECT pg_catalog.has_function_privilege(%[1]s, 'pg_catalog.set_config(text,text,boolean)', 'EXECUTE')
			OR EXISTS (SELECT FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			WHERE `+inReach+` AND pg_catalog.has_function_privilege(%[1]s, p.oid, 'EXECUTE') AND NOT `+needed+`)`, role),
		names()).Scan(&open); err != nil {
		return fmt.Errorf("check the functions of the free queries: %w", err)
	}
	if open {
		return ErrOpen
	}
	return nil
}

// conversions are functions that only change the type of a value. Columns and
// results are often called like them.
var conversions = []string{"date", "time", "timestamp", "timestamptz", "timetz", "timezone", "numeric"}

// NamesOther reports whether one of the names, each written like a field as in
// (value).name, can run a function that is not on the list. PostgreSQL reads
// such a name as a function of one argument if the value has no field of that
// name. Immutable functions only calculate with their argument and may stay.
// The rights of the role do not matter: the list decides.
func NamesOther(ctx context.Context, tx pgx.Tx, fields []string) (bool, error) {
	fields = slices.DeleteFunc(slices.Clone(fields), func(name string) bool {
		return Callable[name] || slices.Contains(conversions, name)
	})
	if len(fields) == 0 {
		return false, nil
	}
	// The type name shortens a long identifier as PostgreSQL does.
	var other bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_catalog.pg_proc p
		WHERE p.proname = ANY ($1::text[]::name[]) AND p.provolatile <> 'i'
			AND (p.provariadic <> 0 OR p.pronargs >= 1 AND p.pronargs - p.pronargdefaults <= 1)
			AND pg_catalog.pg_function_is_visible(p.oid))`, fields).Scan(&other); err != nil {
		return false, fmt.Errorf("check the fields of a free query: %w", err)
	}
	return other, nil
}

const (
	agentRole = `public.skadia_db_role('skadia_sql_agent')`
	groupRole = `public.skadia_db_role('skadia_functions')`
)

// batch is how many functions one transaction changes. Every changed function
// takes a lock, and the lock table is shared with all other sessions.
const batch = 100

// setup is the connection that holds the migration lock.
type setup interface {
	querier
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// Limit gives the role of the free queries the functions it needs. The other
// roles get theirs through the group skadia_functions. Limit changes nothing
// that already fits, so it runs at every start, under the migration lock, and
// covers functions that an extension or a migration added since.
//
// A login without superuser rights usually cannot change the rights of the
// extensions. Limit then returns ErrOpen, and free queries stay off.
func Limit(ctx context.Context, db setup) error {
	var group string
	var surplus, missing, registered []string
	// PostgreSQL writes each signature so that this session reads it back as
	// the same function.
	if err := db.QueryRow(ctx, fmt.Sprintf(`
		WITH functions AS (
			SELECT p.oid::regprocedure::text AS signature, `+needed+` AS needed,
				EXISTS (SELECT FROM aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) WHERE grantee = 0) AS public,
				EXISTS (SELECT FROM aclexplode(p.proacl) WHERE grantee = `+groupRole+`::regrole) AS grouped,
				has_function_privilege(%[1]s, p.oid, 'EXECUTE') AS open,
				p.oid = ANY (ARRAY(SELECT to_regprocedure(r.signature)::oid FROM skadia_rules.routine r
					WHERE to_regprocedure(r.signature) IS NOT NULL)) AS registered
			FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			WHERE `+inReach+`)
		SELECT quote_ident(`+groupRole+`),
			array_agg(signature) FILTER (WHERE public AND NOT needed AND NOT registered),
			array_agg(signature) FILTER (WHERE grouped AND needed AND NOT open AND NOT registered),
			array_agg(signature) FILTER (WHERE grouped AND registered)
		FROM functions`, agentRole), names()).Scan(&group, &surplus, &missing, &registered); err != nil {
		return fmt.Errorf("list the functions of the free queries: %w", err)
	}
	for _, change := range []struct {
		signatures []string
		statements []string
	}{
		// One transaction gives a function to the group and takes it from
		// PUBLIC, so the other roles always have it.
		{surplus, []string{"GRANT EXECUTE ON ROUTINE %s TO " + group, "REVOKE EXECUTE ON ROUTINE %s FROM PUBLIC"}},
		{missing, []string{"GRANT EXECUTE ON ROUTINE %s TO PUBLIC"}},
		// The register names the callers of its functions one by one.
		{registered, []string{"REVOKE EXECUTE ON ROUTINE %s FROM " + group}},
	} {
		for signatures := range slices.Chunk(change.signatures, batch) {
			if err := inTx(ctx, db, func(tx pgx.Tx) error {
				for _, statement := range change.statements {
					if _, err := tx.Exec(ctx, fmt.Sprintf(statement, strings.Join(signatures, ", "))); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return fmt.Errorf("limit the functions of the free queries: %w", err)
			}
		}
	}
	return check(ctx, db, agentRole)
}

func inTx(ctx context.Context, db setup, run func(pgx.Tx) error) error {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

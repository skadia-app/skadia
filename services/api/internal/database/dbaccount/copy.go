package dbaccount

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// CopyFrom stages a bulk copy when the destination can be a view or
// subject to row policies. INSERT then checks every row in the same tx.
func CopyFrom(ctx context.Context, tx pgx.Tx, table string, columns []string, src pgx.CopyFromSource) (int64, error) {
	dest := pgx.Identifier{table}
	if s := sessionOf(tx.Conn()); s == nil || s.current.base == "" {
		return tx.CopyFrom(ctx, dest, columns, src)
	}
	names := make([]string, len(columns))
	for k, c := range columns {
		names[k] = pgx.Identifier{c}.Sanitize()
	}
	list := strings.Join(names, ", ")
	in := pgx.Identifier{"pg_temp", "sk_copy_" + uuid.NewString()}
	if _, err := tx.Exec(ctx, "CREATE TEMP TABLE "+in.Sanitize()+" ON COMMIT DROP AS SELECT "+list+" FROM "+dest.Sanitize()+" WITH NO DATA"); err != nil {
		return 0, err
	}
	if _, err := tx.CopyFrom(ctx, in, columns, src); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, "INSERT INTO "+dest.Sanitize()+" ("+list+") SELECT "+list+" FROM "+in.Sanitize())
	return tag.RowsAffected(), err
}

package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Without an index on the referencing column, every deleted activity reads the
// whole table. A partial index serves the lookup only if it leaves out nothing
// but rows without an activity.
func TestMigration_ActivityReferenceIndexes_CoverEveryReference(t *testing.T) {
	tx := recordingsViewTx(t)
	rows, err := tx.Query(t.Context(), `
		SELECT c.conrelid::regclass::text || '.' || a.attname
		FROM pg_constraint c
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
		WHERE c.contype = 'f' AND c.confrelid = 'activities'::regclass
		  AND NOT EXISTS (
			SELECT FROM pg_index i
			WHERE i.indrelid = c.conrelid AND i.indkey[0] = c.conkey[1] AND i.indisvalid
			  AND (i.indpred IS NULL OR pg_get_expr(i.indpred, i.indrelid) = '(' || quote_ident(a.attname) || ' IS NOT NULL)'))
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	if missing, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(missing) > 0 {
		t.Errorf("references to activities without an index: %v, error %v", missing, err)
	}
}

func TestMigration_ActivityReferenceIndexes_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_reference_indexes")
	tx := recordingsViewTx(t)
	indexes := func() (defs []string) {
		rows, err := tx.Query(t.Context(), `SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' ORDER BY 1`)
		if err == nil {
			defs, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Fatal(err)
		}
		return defs
	}
	before := indexes()
	recordingsViewExec(t, tx, down)
	if len(indexes()) != len(before)-7 {
		t.Error("going back does not remove the seven added indexes")
	}
	recordingsViewExec(t, tx, up)
	if !slices.Equal(indexes(), before) {
		t.Error("going up again leaves other indexes than before")
	}
}

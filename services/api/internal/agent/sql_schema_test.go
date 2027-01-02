package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// Compare the description with the actual SELECT * projection, including the
// columns covered by a selection and the types of the installed schema.
func TestSQLDescriptionMatchesProjection(t *testing.T) {
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.ReadonlyPool.Close)
	a := NewSQLAgent(db)
	user := uuid.NewString()
	ctx := dbaccount.As(t.Context(), user)
	rights := NewAccessRights(AccessSettings{ReadScopes: append(slices.Clone(everyArea), ScopeSQL)})
	schema, err := a.DescribeSQL(ctx, user, rights)
	if err != nil {
		t.Fatal(err)
	}
	if len(schema) != len(TableWhitelist) {
		t.Fatalf("got %d tables, want %d", len(schema), len(TableWhitelist))
	}
	for key, note := range sqlColumnNotes {
		table, column, _ := strings.Cut(key, ".")
		if !slices.ContainsFunc(schema[table], func(c SQLColumn) bool { return c.Name == column && c.Unit == note.unit && c.Hint == note.hint }) {
			t.Errorf("note for unavailable column %s", key)
		}
	}
	// Every distance and elevation that can hold lifts says so.
	for _, column := range []string{"activities.distance_m", "activities.elevation_gain_m", "activities.elevation_loss_m",
		"activity_laps.total_distance_m", "activity_laps.total_ascent_m", "activity_laps.total_descent_m",
		"activity_splits.total_distance_m", "activity_splits.total_ascent_m", "activity_splits.total_descent_m"} {
		if note := sqlColumnNotes[column]; note.unit != "m" || !strings.Contains(note.hint, "lifts") {
			t.Errorf("note for %s: %+v", column, note)
		}
	}
	err = a.withSQLReader(ctx, user, rights.ReadableAreas(), func(tx pgx.Tx) error {
		for table := range TableWhitelist {
			query := NewSQLQuery("SELECT * FROM " + table + " LIMIT 0")
			if err := query.Validate(); err != nil {
				return err
			}
			sql, err := limitSQLColumns(query.Text)
			if err != nil {
				return err
			}
			rows, err := tx.Query(ctx, sql)
			if err != nil {
				return err
			}
			fields := slices.Clone(rows.FieldDescriptions())
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			columns := schema[table]
			if len(columns) != len(fields) {
				t.Errorf("%s: got %d columns, want %d", table, len(columns), len(fields))
				continue
			}
			oids, mods := make([]uint32, len(fields)), make([]int32, len(fields))
			for i, field := range fields {
				oids[i], mods[i] = field.DataTypeOID, field.TypeModifier
			}
			var types []string
			if err := tx.QueryRow(ctx, `SELECT array_agg(format_type(oid, modifier) ORDER BY n)
				FROM unnest($1::oid[], $2::integer[]) WITH ORDINALITY AS f(oid, modifier, n)`, oids, mods).Scan(&types); err != nil {
				return err
			}
			for i, field := range fields {
				if !slices.ContainsFunc(columns, func(col SQLColumn) bool { return col.Name == field.Name && col.Type == types[i] }) {
					t.Errorf("expected %s.%s of type %s", table, field.Name, types[i])
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

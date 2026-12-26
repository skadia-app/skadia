package migrate

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Exercise the entire embedded upgrade path, including later migrations that
// do not belong to the request role chain. Each table must already hold data.
func TestTimeSeriesGrantsOnUpgrade(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureSchemaMigrations(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if strings.HasSuffix(m.name, "_time_series_read_grants.up.sql") {
			break
		}
		if err := applyPendingMigration(ctx, db.Pool, m); err != nil {
			t.Fatalf("apply %s: %v", m.name, err)
		}
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	account := uuid.NewString()
	if _, err := tx.Exec(ctx, `WITH account AS (
		INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test') RETURNING id)
		INSERT INTO activities(user_id,sport_type,started_at) SELECT id,'running',now() FROM account`, account); err != nil {
		t.Fatal(err)
	}
	testdb.SeedSeries(t, tx, account, "2037-01-03")
	tables, _ := testdb.SeriesCatalog(t, tx)
	for _, table := range tables {
		if len(testdb.ChunkNames(t, tx, []string{table}, nil)) == 0 {
			t.Fatalf("expected a populated time series: %s", table)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	final, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer final.Rollback(ctx)
	testdb.CheckSeriesGrants(t, final)
}

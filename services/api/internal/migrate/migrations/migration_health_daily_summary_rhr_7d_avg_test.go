package migrations_test

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_HealthDailySummaryRhr7dAvg_ColumnExists(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()

	var dataType string
	err := pool.QueryRow(ctx, `
		SELECT data_type
		FROM information_schema.columns
		WHERE table_schema = 'public'
		  AND table_name = 'health_daily_summary'
		  AND column_name = 'resting_heart_rate_7d_avg'
	`).Scan(&dataType)
	if err != nil {
		t.Fatalf("resting_heart_rate_7d_avg column missing: %v", err)
	}
	if dataType != "integer" {
		t.Fatalf("data_type = %q, want integer", dataType)
	}
}

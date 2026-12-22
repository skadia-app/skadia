package database

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestGetHRVCorrelationDecodesDate(t *testing.T) {
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	// Use one connection so the query sees the synthetic temporary views.
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, `
		CREATE TEMP VIEW activities AS
		SELECT '00000000-0000-4000-8000-000000000001'::uuid AS id, NULL::uuid AS parent_id, FALSE AS is_group_secondary,
			'rider'::text AS user_id, TIMESTAMPTZ '2026-01-02 12:00+00' AS started_at,
			'UTC'::text AS timezone, 80::double precision AS tss;
		CREATE TEMP VIEW activity_fusion_memberships AS
		SELECT NULL::uuid AS source_id, NULL::uuid AS merged_id, NULL::text AS user_id WHERE FALSE;
		CREATE TEMP VIEW health_readiness_scores AS
		SELECT 'rider'::text AS user_id, DATE '2026-01-03' AS calendar_date,
			50::double precision AS hrv_weekly_avg_ms;
	`); err != nil {
		t.Fatal(err)
	}

	date := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	got, err := (&DB{Pool: pool}).GetHRVCorrelation(ctx, "rider", date, date)
	if err != nil {
		t.Fatal(err)
	}
	want := []HRVCorrelationPoint{{Date: "2026-01-03", RMSSD: 50, DailyTSS: 80}}
	if !slices.Equal(got, want) {
		t.Errorf("HRV correlation = %v, want %v", got, want)
	}
}

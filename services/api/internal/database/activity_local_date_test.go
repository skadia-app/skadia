package database

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestActivityDateFiltersUseISOOffsets(t *testing.T) {
	pool := testdb.Open(t)
	for _, tt := range []struct {
		name      string
		startedAt time.Time
		timezone  any
		day       string
	}{
		{"negative fractional offset", time.Date(2026, 1, 2, 0, 15, 0, 0, time.UTC), "-00:30", "2026-01-01"},
		{"positive fractional offset", time.Date(2026, 1, 1, 18, 30, 0, 0, time.UTC), "+05:45", "2026-01-02"},
		{"legacy prefixed offset", time.Date(2026, 1, 2, 0, 15, 0, 0, time.UTC), "UTC-00:30", "2026-01-01"},
		{"negative offset boundary", time.Date(2026, 1, 2, 13, 45, 0, 0, time.UTC), "-14:00", "2026-01-01"},
		{"positive offset boundary", time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC), "+14:00", "2026-01-02"},
		{"IANA daylight time", time.Date(2026, 7, 1, 22, 30, 0, 0, time.UTC), "Europe/Berlin", "2026-07-02"},
		{"IANA standard time", time.Date(2026, 1, 1, 22, 30, 0, 0, time.UTC), "Europe/Berlin", "2026-01-01"},
		{"missing zone defaults to UTC", time.Date(2026, 1, 2, 0, 15, 0, 0, time.UTC), nil, "2026-01-02"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clause, filters := buildFilterSQL(model.ActivityFilters{DateFrom: tt.day, DateTo: tt.day}, 2)
			args := append([]any{tt.startedAt, tt.timezone}, filters...)
			var matches bool
			err := pool.QueryRow(t.Context(), `
				SELECT EXISTS (SELECT 1
				FROM (VALUES ($1::timestamptz, $2::text)) AS activities(started_at, timezone)
				WHERE true `+clause+`)`, args...).Scan(&matches)
			if err != nil {
				t.Fatal(err)
			}
			if !matches {
				t.Errorf("activity starting %s in %v was not included on %s", tt.startedAt, tt.timezone, tt.day)
			}
		})
	}
}

func TestActivityAnalyticsUseISOOffsets(t *testing.T) {
	// Keep temporary synthetic data on one connection. No real tables or migrations needed.
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, `
		CREATE TEMP VIEW activities AS
		SELECT f.*, NULL::uuid AS id, NULL::uuid AS parent_id, false AS is_group_secondary, false AS exclude_lift_subtraction,
			0::double precision AS elevation_gain_m, 0::double precision AS elevation_loss_m,
			0 AS moving_time_s, 0 AS elapsed_time_s, 0 AS total_calories, 0 AS lift_count,
			0::double precision AS lift_distance_m, 0::double precision AS lift_ascent_m,
			0::double precision AS lift_descent_m, '{}'::text[] AS visited_country_codes
		FROM (VALUES
			('rider', TIMESTAMPTZ '2026-01-01 18:30+00', '+05:45', 3000::double precision, 30),
			('rider', TIMESTAMPTZ '2026-01-03 00:15+00', '-00:30', 4000, 40),
			('rider', TIMESTAMPTZ '2026-01-02 08:00+00', NULL, 1000, 10),
			('other', TIMESTAMPTZ '2026-01-02 08:00+00', NULL, 9000, 900)
		) f(user_id, started_at, timezone, distance_m, tss);
		CREATE TEMP VIEW activity_fusion_memberships AS
		SELECT NULL::uuid AS merged_id, NULL::uuid AS source_id, NULL::text AS user_id WHERE false;
		CREATE TEMP VIEW health_readiness_scores AS
		SELECT 'rider'::text AS user_id, DATE '2026-01-03' AS calendar_date, 50::double precision AS hrv_weekly_avg_ms;
	`); err != nil {
		t.Fatal(err)
	}

	db := &DB{Pool: pool}
	t.Run("lifetime active days", func(t *testing.T) {
		got, err := db.GetLifetimeStats(ctx, "rider", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got.ActiveDays != 1 || got.TotalActivities != 3 {
			t.Errorf("active days = %d, activities = %d; want 1 day, 3 activities", got.ActiveDays, got.TotalActivities)
		}
	})
	t.Run("Eddington distance grouped by local day", func(t *testing.T) {
		got, err := db.GetEddingtonData(ctx, "rider", "km", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, []float64{8}) {
			t.Errorf("Eddington daily distances = %v, want [8]", got)
		}
	})
	t.Run("streak days", func(t *testing.T) {
		got, err := db.GetActiveDays(ctx, "rider")
		if err != nil {
			t.Fatal(err)
		}
		want := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
		if len(got) != 1 || !got[0].Equal(want) {
			t.Errorf("active dates = %v, want [%s]", got, want)
		}
	})
	t.Run("HRV join uses the previous local day", func(t *testing.T) {
		date := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
		var gotDate time.Time
		var hrv, tss float64
		err := pool.QueryRow(ctx, hrvCorrelationQuery(), "rider", date, date).Scan(&gotDate, &hrv, &tss)
		if err != nil {
			t.Fatal(err)
		}
		if !gotDate.Equal(date) || hrv != 50 || tss != 80 {
			t.Errorf("HRV join returned %s, HRV %.0f, TSS %.0f; want %s, 50, 80", gotDate, hrv, tss, date)
		}
	})
}

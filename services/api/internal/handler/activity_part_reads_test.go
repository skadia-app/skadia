package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The dive, zone and best-effort reads of an activity each have a part that
// many activities do not have: pO₂ statistics, zones from heart rate samples,
// percentiles. Only missing data leaves the part out of the response.

// activityPartFixture is one synthetic account with three kinds of activity.
type activityPartFixture struct {
	account string
	// dive has settings, a gas and samples with pO₂ and heart rate, but no
	// stored zones.
	dive string
	// bare has none of the parts.
	bare string
	// ranked holds the second best of five 5 km efforts and one of four 10 km
	// efforts, too few for a percentile.
	ranked string
}

func newActivityPartFixture(t *testing.T, pool *pgxpool.Pool) activityPartFixture {
	t.Helper()
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	f := activityPartFixture{account: measurementReadsUser(t, pool)}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, `DELETE FROM activities WHERE user_id = $1`, f.account); err != nil {
			t.Error(err)
		}
	})
	start := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	activity := func(at time.Time) string {
		t.Helper()
		id := uuid.NewString()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, is_indoor)
				VALUES ($1, $2, 'running', $3, $4, true)`, id, f.account, at, at.Add(time.Minute)); err != nil {
				return err
			}
			return database.InitNewActivityStreamTimeRangeTx(ctx, tx, id)
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}

	f.dive, f.bare = activity(start), activity(start.Add(time.Hour))
	if err := db.InsertStreams(ctx, f.dive, []model.StreamPoint{
		{Time: start.Add(10 * time.Second), HeartRate: new(int16(120)), Po2: new(0.75), DepthM: new(18.0)},
		{Time: start.Add(20 * time.Second), HeartRate: new(int16(150)), Po2: new(1.5), DepthM: new(7.0)},
	}); err != nil {
		t.Fatal(err)
	}
	diveRows := &model.ActivityData{
		DiveSettings: &model.DiveSettings{GfLow: 35, GfHigh: 75, WaterType: "salt", WaterDensity: 1025},
		DiveGases:    []model.DiveGas{{OxygenPct: 21, Status: "enabled", Mode: "open_circuit"}},
	}
	if _, err := db.ReplaceRecordingRows(ctx, f.account, f.dive, diveRows, diveRows, database.RecordingRows{Dive: true}); err != nil {
		t.Fatal(err)
	}

	for i, elapsed := range []int{1000, 1015, 1040, 1060, 1080} {
		at := start.AddDate(i+1, 0, 0)
		id := activity(at)
		if i == 1 {
			f.ranked = id
		}
		for category, factor := range map[string]int{"dist_5km": 1, "dist_10km": 2} {
			if category == "dist_10km" && i == 4 {
				continue
			}
			if _, err := pool.Exec(ctx, `INSERT INTO best_efforts (user_id, activity_id, category, sport_group, elapsed_time_s, achieved_at)
				VALUES ($1, $2, $3, 'running', $4, $5)`, f.account, id, category, elapsed*factor, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

// get requests one of the three reads on pool as the fixture's account.
func (f activityPartFixture) get(t *testing.T, pool *pgxpool.Pool, id, read string) *httptest.ResponseRecorder {
	t.Helper()
	h := &Handler{DB: &database.DB{Pool: pool}}
	router := chi.NewRouter()
	router.Get("/activities/{id}/dive", h.GetActivityDiveInfo)
	router.Get("/activities/{id}/zone-distribution", h.GetZoneDistribution)
	router.Get("/activities/{id}/best-efforts", h.GetActivityBestEfforts)
	ctx := context.WithValue(t.Context(), middleware.UserIDKey, f.account)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/activities/"+id+"/"+read, nil).WithContext(ctx))
	return rec
}

// requireComplete fails the test unless rec is the read's response with its
// part: pO₂ statistics with depths, zones from the heart rate samples, or the
// percentile of the 5 km effort.
func (f activityPartFixture) requireComplete(t *testing.T, read string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: HTTP %d: %s", read, rec.Code, rec.Body)
	}
	body := rec.Body.Bytes()
	switch read {
	case "dive":
		var got DiveInfo
		if err := json.Unmarshal(body, &got); err != nil || got.Settings == nil || len(got.Gases) != 1 {
			t.Fatalf("dive: %s (%v)", body, err)
		}
		if p := got.Po2Stats; p == nil || p.MinPo2 != 0.75 || p.MaxPo2 != 1.5 ||
			p.MinPo2Depth == nil || *p.MinPo2Depth != 18 || p.MaxPo2Depth == nil || *p.MaxPo2Depth != 7 {
			t.Fatalf("dive: pO₂ statistics %+v in %s", p, body)
		}
	case "zone-distribution":
		var got model.ZoneDistributionResponse
		if err := json.Unmarshal(body, &got); err != nil || got.HasFitZones || len(got.PowerZones) != 0 {
			t.Fatalf("zone distribution: %s (%v)", body, err)
		}
		seconds := 0
		for _, zone := range got.HRZones {
			seconds += zone.Seconds
		}
		// The first sample lasts until the second, the last one second.
		if seconds != 11 {
			t.Fatalf("zone distribution: zones cover %d s, want 11: %s", seconds, body)
		}
	case "best-efforts":
		var got struct {
			Ranked []database.BestEffortRanked `json:"best_efforts"`
		}
		if err := json.Unmarshal(body, &got); err != nil || len(got.Ranked) != 2 {
			t.Fatalf("best efforts: %s (%v)", body, err)
		}
		for _, row := range got.Ranked {
			if row.Rank != 2 || (row.Category == "dist_5km") != (row.Percentile != nil) ||
				(row.Percentile != nil && *row.Percentile != 0.75) {
				t.Fatalf("best efforts: ranked row %+v in %s", row, body)
			}
		}
	default:
		t.Fatalf("unknown read %q", read)
	}
}

func TestActivityPartReads(t *testing.T) {
	pool := testdb.Open(t)
	f := newActivityPartFixture(t, pool)
	t.Run("with the part", func(t *testing.T) {
		f.requireComplete(t, "dive", f.get(t, pool, f.dive, "dive"))
		f.requireComplete(t, "zone-distribution", f.get(t, pool, f.dive, "zone-distribution"))
		f.requireComplete(t, "best-efforts", f.get(t, pool, f.ranked, "best-efforts"))
	})
	t.Run("without the part", func(t *testing.T) {
		for read, want := range map[string]string{
			"dive":              `{"gases":[]}`,
			"zone-distribution": `{"hr_zones":[],"power_zones":[],"has_fit_zones":false}`,
			"best-efforts":      `{"best_efforts":[],"near_misses":[]}`,
		} {
			rec := f.get(t, pool, f.bare, read)
			if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
				t.Errorf("%s: HTTP %d %s, want 200 %s", read, rec.Code, got, want)
			}
		}
	})
}

func TestActivityPartReadFailures(t *testing.T) {
	fixture := testdb.Open(t)
	f := newActivityPartFixture(t, fixture)
	for _, tc := range []struct {
		name, id, read, statement, detail string
	}{
		{"pO2 statistics", f.dive, "dive", "ORDER BY po2 ASC", "failed to load activity"},
		{"stored zones", f.dive, "zone-distribution", "FROM public.activity_time_in_zone", "failed to get zone distribution"},
		{"zone profile", f.dive, "zone-distribution", "FROM skadia_activity_zone_profile", "failed to get zone distribution"},
		{"heart rate samples", f.dive, "zone-distribution", "SELECT time, heart_rate", "failed to get zone distribution"},
		{"percentiles", f.ranked, "best-efforts", "GROUP BY be.category, be.sport_group", "failed to get best efforts"},
	} {
		// A statement the server refuses ends the whole transaction.
		t.Run(tc.name+" refused", func(t *testing.T) {
			fault := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.Contains(sql, tc.statement) }}
			cfg := fixture.Config()
			cfg.MaxConns = 1
			cfg.ConnConfig.Tracer = fault
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)

			rec := f.get(t, pool, tc.id, tc.read)
			fault.Require(t)
			measurementReadsProblem(t, rec, http.StatusInternalServerError, tc.detail)
			// The same connection serves the next request in full.
			f.requireComplete(t, tc.read, f.get(t, pool, tc.id, tc.read))
		})
		// A statement that ends before it is sent leaves the transaction
		// usable: only the error of the read itself can fail the response.
		t.Run(tc.name+" canceled", func(t *testing.T) {
			rec := f.get(t, testdb.OpenFailing(t, tc.statement), tc.id, tc.read)
			measurementReadsProblem(t, rec, http.StatusInternalServerError, tc.detail)
		})
	}
}

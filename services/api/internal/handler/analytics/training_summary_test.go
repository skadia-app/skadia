package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestPMCSummaryEndpoints pins both response shapes against fixed expectations,
// rather than using either handler's implementation as the reference.
func TestPMCSummaryEndpoints(t *testing.T) {
	tests := []struct {
		name                            string
		count, gap                      int
		sportOnly                       bool
		acwr, trend, ramp, mono, strain float64
		first, last                     [3]float64
	}{
		{name: "empty"},
		{name: "one day", count: 1, gap: 1, trend: 1.5, ramp: 20},
		{name: "seven days", count: 7, gap: 1, trend: 1.63, ramp: 26.75, mono: 1.389, strain: 291.6, first: [3]float64{26.83, 41.7, -16.75}, last: [3]float64{28.33, 30.25, -1.99}},
		{name: "eight days", count: 8, gap: 1, trend: 1.64, ramp: 7.88, mono: 1.389, strain: 291.6, first: [3]float64{27.92, 43.65, -17.88}, last: [3]float64{28.91, 30.29, -1.45}},
		{name: "full lookback", count: 35, gap: 1, acwr: 1, trend: 1.83, ramp: 7.88, mono: 1.389, strain: 291.6, first: [3]float64{57.59, 96.32, -48.25}, last: [3]float64{44.5, 31.4, 13.24}},
		{name: "gapped dates", count: 8, gap: 3, trend: 1.64, ramp: 7.88, mono: 1.389, strain: 291.6, first: [3]float64{27.92, 43.65, -17.88}, last: [3]float64{28.91, 30.29, -1.45}},
		{name: "sport without combined", count: 7, gap: 1, sportOnly: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool := testdb.Open(t)
			db := &database.DB{Pool: pool}
			ctx := context.Background()
			id := uuid.NewString()
			if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, registration_source)
    VALUES ($1, $2, $3, 'test')`, id, "pmc-"+id, "pmc-"+id+"@example.test"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id = $1", id); err != nil {
					t.Error(err)
				}
			})
			start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			var days []model.PMCDay
			for i := range tc.count {
				days = append(days, model.PMCDay{Date: start.AddDate(0, 0, i*tc.gap).Format("2006-01-02"), TSS: float64(i%7) * 10, CTL: 20 + float64(i)*1.125, ATL: 30 + float64(i)*2.25})
				if tc.sportOnly {
					days[i].SportGroup = "cycling"
				}
			}
			if tc.count > 0 && !tc.sportOnly {
				// A conflicting sport series must not contribute to summary metrics.
				days = append(days, model.PMCDay{Date: "2025-01-01", SportGroup: "cycling", TSS: 900, CTL: 800, ATL: 700})
			}
			if err := db.ReplacePMCDays(ctx, id, days); err != nil {
				t.Fatal(err)
			}
			for _, split := range []bool{false, true} {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/pmc?from=2025-01-01&to=2025-03-01&split_by_sport="+strconv.FormatBool(split), nil)
				req = req.WithContext(context.WithValue(ctx, middleware.UserIDKey, id))
				rec := httptest.NewRecorder()
				(&Handler{DB: db}).GetPMC(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("split=%v status=%d: %s", split, rec.Code, rec.Body.String())
				}
				var got struct {
					PMCResponse
					Series map[string][]model.PMCDay `json:"series"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if got.ACWR != tc.acwr || got.ACWRTrend != tc.trend || got.RampRate != tc.ramp || got.Monotony != tc.mono || got.Strain != tc.strain {
					t.Errorf("split=%v summary=%s", split, rec.Body.String())
				}
				wantStatus := ""
				if tc.acwr == 1 {
					wantStatus = "optimal"
				}
				if got.ACWRStatus != wantStatus || got.UsingDefaultThresholds != (tc.count > 0 && (split || !tc.sportOnly)) {
					t.Errorf("split=%v status/defaults=%s", split, rec.Body.String())
				}
				wantCount := tc.count
				if tc.sportOnly {
					wantCount = 0
				}
				if split {
					if got.Series == nil || len(got.Series["__combined__"]) != wantCount {
						t.Errorf("split series=%v", got.Series)
					}
					if tc.sportOnly {
						if _, present := got.Series["__combined__"]; present || len(got.Series["cycling"]) != tc.count {
							t.Errorf("sport-only series changed: %v", got.Series)
						}
					}
				} else if got.Days == nil || len(got.Days) != wantCount {
					t.Errorf("days=%v, want count %d", got.Days, wantCount)
				}
				if got.Projection == nil {
					t.Fatal("projection serialized as null")
				}
				if wantCount < 7 {
					if len(got.Projection) != 0 {
						t.Errorf("unexpected short-series projection: %v", got.Projection)
					}
					continue
				}
				if len(got.Projection) != 28 {
					t.Fatalf("projection count=%d", len(got.Projection))
				}
				for _, check := range []struct {
					index int
					want  [3]float64
				}{{0, tc.first}, {27, tc.last}} {
					p := got.Projection[check.index]
					if [3]float64{p.CTL, p.ATL, p.TSB} != check.want {
						t.Errorf("projection[%d]=%+v, want %v", check.index, p, check.want)
					}
					wantDate := start.AddDate(0, 0, (tc.count-1)*tc.gap+check.index+1).Format("2006-01-02")
					if p.Date != wantDate {
						t.Errorf("projection date=%s, want %s", p.Date, wantDate)
					}
				}
			}
		})
	}
}

func TestSummarizePMCPreservesInputAndDateSemantics(t *testing.T) {
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	days := make([]model.PMCDay, 35)
	for i := range days {
		days[i] = model.PMCDay{Date: start.AddDate(0, 0, i).Format("2006-01-02"), TSS: 100, CTL: 50, ATL: 60}
	}
	// Duplicate dates use the final value for the calendar-day ratio, while
	// the other metrics continue to use row order.
	days = append(days, model.PMCDay{Date: days[34].Date, TSS: 200, CTL: 0, ATL: 60})
	before := slices.Clone(days)
	got := summarizePMC(days)
	if got.ACWR != 1.14 || got.ACWRStatus != "optimal" || got.ACWRTrend != 0 || got.RampRate != -50 {
		t.Fatalf("duplicate-date summary: %+v", got)
	}
	if !slices.Equal(days, before) {
		t.Fatal("summary modified input")
	}
	days[len(days)-1].Date = "invalid"
	if got := summarizePMC(days); got.Projection != nil || got.ACWR != 0 || got.ACWRStatus != "" {
		t.Fatalf("invalid-date summary: %+v", got)
	}
}

func TestSummarizePMCUsesCalendarWindowsForGappedDates(t *testing.T) {
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	days := make([]model.PMCDay, 35)
	for i := range days {
		days[i] = model.PMCDay{
			Date: start.AddDate(0, 0, i*2).Format("2006-01-02"),
			TSS:  100,
			CTL:  50,
			ATL:  60,
		}
	}

	// Ending on a training day leaves four samples in the acute seven days
	// and fourteen in the preceding 28 days: (400/7)/(1400/28) rounds to 1.14.
	// Taking the last seven and preceding 28 rows instead would yield 1.00.
	got := summarizePMC(days)
	if got.ACWR != 1.14 || got.ACWRStatus != "optimal" {
		t.Fatalf("gapped-date ratio/status = %v/%q, want 1.14/optimal", got.ACWR, got.ACWRStatus)
	}
}

// Without "to" the curve ends on the account's current day, which can be the
// next or the previous day of the server.
func TestPMCEndsOnAccountDay(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	now := time.Now().UTC()
	zone, today := "Pacific/Kiritimati", now.Add(14*time.Hour)
	if now.Hour() < 10 {
		zone, today = "Pacific/Pago_Pago", now.Add(-11*time.Hour)
	}
	id := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users (id, username, email, registration_source, timezone)
		VALUES ($1, $2, $3, 'test', $4)`, id, "pmc-"+id, "pmc-"+id+"@example.test", zone); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id) })
	var days []model.PMCDay
	for i := -3; i <= 3; i++ {
		days = append(days, model.PMCDay{Date: now.AddDate(0, 0, i).Format(time.DateOnly), TSS: 50, CTL: 20, ATL: 30})
	}
	if err := db.ReplacePMCDays(ctx, id, days); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/pmc", nil)
	rec := httptest.NewRecorder()
	(&Handler{DB: db}).GetPMC(rec, req.WithContext(context.WithValue(ctx, middleware.UserIDKey, id)))
	var got PMCResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Days) == 0 {
		t.Fatalf("%d %s, %v", rec.Code, rec.Body.String(), err)
	}
	if last := got.Days[len(got.Days)-1].Date; last != today.Format(time.DateOnly) {
		t.Errorf("curve ends on %s, want %s in %s", last, today.Format(time.DateOnly), zone)
	}
}

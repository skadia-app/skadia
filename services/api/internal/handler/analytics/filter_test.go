package analytics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func mustParseFilters(t *testing.T, r *http.Request) AnalyticsFilter {
	t.Helper()
	f, err := parseFilters(r)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestParseFilters_DateRange(t *testing.T) {
	r := httptest.NewRequest("GET", "/analytics/test?from=2025-01-01&to=2025-12-31", nil)
	f := mustParseFilters(t, r)

	if f.From != "2025-01-01" {
		t.Errorf("expected from 2025-01-01, got %s", f.From)
	}
	if f.To != "2025-12-31" {
		t.Errorf("expected to 2025-12-31, got %s", f.To)
	}
}

func TestParseFilters_SportTypes(t *testing.T) {
	r := httptest.NewRequest("GET", "/test?sport_type=cycling,running", nil)
	f := mustParseFilters(t, r)

	if len(f.SportTypes) != 2 || f.SportTypes[0] != "cycling" || f.SportTypes[1] != "running" {
		t.Errorf("expected [cycling, running], got %v", f.SportTypes)
	}
}

func TestParseFilters_SubTypes(t *testing.T) {
	r := httptest.NewRequest("GET", "/test?sport_type=cycling&sub_type=mountain,gravel_cycling", nil)
	f := mustParseFilters(t, r)

	if len(f.SubTypes) != 2 || f.SubTypes[0] != "mountain" || f.SubTypes[1] != "gravel_cycling" {
		t.Fatalf("SubTypes = %v, want [mountain gravel_cycling]", f.SubTypes)
	}
}

func TestParseFilters_IndoorModifier(t *testing.T) {
	r := httptest.NewRequest("GET", "/test?is_indoor=true", nil)
	f := mustParseFilters(t, r)

	if f.IsIndoor == nil || *f.IsIndoor != true {
		t.Fatalf("IsIndoor = %#v, want true", f.IsIndoor)
	}
}

func TestParseFilters_Countries(t *testing.T) {
	r := httptest.NewRequest("GET", "/test?country=ch,IT,ch,bad", nil)
	f := mustParseFilters(t, r)

	if want := []string{"CH", "IT"}; !slices.Equal(f.Countries, want) {
		t.Errorf("Countries = %v, want %v", f.Countries, want)
	}
}

func TestParseFilters_Seasons(t *testing.T) {
	r := httptest.NewRequest("GET", "/test?season=sommer,winter", nil)
	f := mustParseFilters(t, r)

	if len(f.Seasons) != 2 {
		t.Errorf("expected 2 seasons, got %d", len(f.Seasons))
	}
}

// ---------------------------------------------------------------------------
// parseDateOnly — backwards-compat tests for pure-aggregate handlers
// ---------------------------------------------------------------------------

// TestParseDateOnly_ExtractsFromTo verifies that from/to are parsed correctly.
func TestParseDateOnly_ExtractsFromTo(t *testing.T) {
	r := httptest.NewRequest("GET", "/analytics/hrv?from=2024-01-01&to=2024-12-31", nil)
	from, to := parseDateOnly(r)
	if from.Format("2006-01-02") != "2024-01-01" {
		t.Errorf("from = %s, want 2024-01-01", from.Format("2006-01-02"))
	}
	if to.Format("2006-01-02") != "2024-12-31" {
		t.Errorf("to = %s, want 2024-12-31", to.Format("2006-01-02"))
	}
}

// TestParseDateOnly_IgnoresActivityFilters verifies that extra params (sport_type, tags, etc.)
// have no effect — the returned from/to are identical to the variant without them.
// This is the backwards-compat guarantee for pure-aggregate handlers.
func TestParseDateOnly_IgnoresActivityFilters(t *testing.T) {
	withExtra := httptest.NewRequest("GET", "/analytics/hrv?sport_type=foo&tags=bar&from=2024-01-01&to=2024-12-31", nil)
	withoutExtra := httptest.NewRequest("GET", "/analytics/hrv?from=2024-01-01&to=2024-12-31", nil)

	fromA, toA := parseDateOnly(withExtra)
	fromB, toB := parseDateOnly(withoutExtra)

	if !fromA.Equal(fromB) {
		t.Errorf("from mismatch: with-extra=%s, without-extra=%s", fromA, fromB)
	}
	if !toA.Equal(toB) {
		t.Errorf("to mismatch: with-extra=%s, without-extra=%s", toA, toB)
	}
}

// TestParseDateOnly_DefaultToNow verifies that a missing "to" defaults to today (not zero).
func TestParseDateOnly_DefaultToNow(t *testing.T) {
	r := httptest.NewRequest("GET", "/analytics/hrv?from=2024-01-01", nil)
	_, to := parseDateOnly(r)
	if to.IsZero() {
		t.Error("to must default to time.Now(), got zero value")
	}
}

// TestParseDateOnly_EmptyFromIsZero verifies that a missing "from" stays zero (no lower bound).
func TestParseDateOnly_EmptyFromIsZero(t *testing.T) {
	r := httptest.NewRequest("GET", "/analytics/hrv", nil)
	from, _ := parseDateOnly(r)
	if !from.IsZero() {
		t.Errorf("from must be zero when absent, got %s", from)
	}
}

// ---------------------------------------------------------------------------
// Handler 401 early-return — pure-aggregate handlers (no DB needed)
// ---------------------------------------------------------------------------

// TestPureAggregateHandlers_NoUserID verifies that HRV, Sleep, and Weight handlers
// return 401 before any DB call when no user identity is present. This also confirms
// that the parseDateOnly refactor does not introduce any panic on missing user.
func TestPureAggregateHandlers_NoUserID(t *testing.T) {
	h := &Handler{DB: nil}

	handlers := []struct {
		name string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"GetHRV", h.GetHRV},
		{"GetSleep", h.GetSleep},
		{"GetWeight", h.GetWeight},
	}

	for _, hh := range handlers {
		t.Run(hh.name, func(t *testing.T) {
			// Variant A: extra ignored params present.
			reqA := httptest.NewRequest("GET", "/analytics?sport_type=foo&tags=bar&from=2024-01-01&to=2024-12-31", nil)
			rrA := httptest.NewRecorder()
			hh.fn(rrA, reqA)
			if rrA.Code != 401 {
				t.Errorf("%s (A): expected 401, got %d", hh.name, rrA.Code)
			}

			// Variant B: only date params.
			reqB := httptest.NewRequest("GET", "/analytics?from=2024-01-01&to=2024-12-31", nil)
			rrB := httptest.NewRecorder()
			hh.fn(rrB, reqB)
			if rrB.Code != 401 {
				t.Errorf("%s (B): expected 401, got %d", hh.name, rrB.Code)
			}
		})
	}
}

func TestAnalyticsFilter_IsCommuteAndIsRaceMatchBySystemCode(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "anf_"+userID[:8], "anf_"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	insertTag := func(name string, isSystem bool, code *string) string {
		var id string
		if err := pool.QueryRow(ctx,
			`INSERT INTO tags (user_id, name, color, is_system, system_code)
			 VALUES ($1, $2, '#111111', $3, $4) RETURNING id::text`,
			userID, name, isSystem, code,
		).Scan(&id); err != nil {
			t.Fatalf("insert tag %q: %v", name, err)
		}
		return id
	}
	commuteCode, raceCode := "is_commute", "race"
	sysCommute := insertTag("Pendeln (System)", true, &commuteCode)
	sysRace := insertTag("Wettkampf (System)", true, &raceCode)
	customCommute := insertTag("Pendeln", false, nil)
	customRace := insertTag("Wettkampf", false, nil)

	// Each distance is a power of two, so the sum tells which activities matched.
	distance := 0.5
	insertAct := func(tagID string) float64 {
		id := uuid.NewString()
		distance *= 2
		now := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
		if _, err := pool.Exec(ctx,
			`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, distance_m)
			 VALUES ($1, $2, 'running', $3, $4, $5)`,
			id, userID, now, now.Add(20*time.Minute), distance,
		); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		if tagID != "" {
			if _, err := pool.Exec(ctx,
				`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`,
				id, tagID,
			); err != nil {
				t.Fatalf("link tag: %v", err)
			}
		}
		return distance
	}

	actSysCommute := insertAct(sysCommute)
	actSysRace := insertAct(sysRace)
	actCustomCommute := insertAct(customCommute)
	actCustomRace := insertAct(customRace)
	actPlain := insertAct("")

	db := &database.DB{Pool: pool}
	for query, want := range map[string]float64{
		"is_commute=true":  actSysCommute,
		"is_race=true":     actSysRace,
		"is_race=false":    actSysCommute + actCustomCommute + actCustomRace + actPlain,
		"is_commute=false": actSysRace + actCustomCommute + actCustomRace + actPlain,
	} {
		filter := mustParseFilters(t, httptest.NewRequest("GET", "/analytics?"+query, nil))
		stats, err := db.GetLifetimeStats(ctx, userID, filter.outings(false))
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if stats.TotalDistanceM != want {
			t.Errorf("%s: activities %05b, want %05b", query, int(stats.TotalDistanceM), int(want))
		}
	}
}

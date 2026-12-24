package analytics

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// ---------------------------------------------------------------------------
// TestCalculateEddington
// ---------------------------------------------------------------------------

func TestCalculateEddington(t *testing.T) {
	tests := []struct {
		name   string
		values []float64 // must be sorted descending (as returned by DB)
		want   int
	}{
		{
			name:   "empty",
			values: []float64{},
			want:   0,
		},
		{
			name:   "single below 1",
			values: []float64{0.5},
			want:   0,
		},
		{
			name:   "single exactly 1",
			values: []float64{1.0},
			want:   1,
		},
		{
			name: "classic example E=3",
			// i=0: 5>=1 ✓, i=1: 4>=2 ✓, i=2: 3>=3 ✓, i=3: 2>=4 ✗ → break
			values: []float64{5, 4, 3, 2, 1},
			want:   3,
		},
		{
			// [4,3,2,1] descending sorted:
			// i=0: 4>=1 ✓ → e=1
			// i=1: 3>=2 ✓ → e=2
			// i=2: 2>=3? ✗ → break  → E=2
			name:   "four descending",
			values: []float64{4, 3, 2, 1},
			want:   2,
		},
		{
			// [15,14,13,12,11,10,10,10,10,10,9,8]
			// i=9: value[9]=10 >= 10 ✓ → e=10
			// i=10: value[10]=9 >= 11 ✗ → break → E=10
			name:   "large plateau",
			values: []float64{15, 14, 13, 12, 11, 10, 10, 10, 10, 10, 9, 8},
			want:   10,
		},
		{
			// buildEddingtonSlice(70) = [70,69,...,1]
			// i=34: value[34]=36 >= 35 ✓ → e=35
			// i=35: value[35]=35 >= 36? ✗ → break → E=35
			name:   "cyclist example E=35",
			values: buildEddingtonSlice(70),
			want:   35,
		},
		{
			name:   "all zeros",
			values: []float64{0, 0, 0},
			want:   0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := calculateEddington(tc.values)
			if got != tc.want {
				t.Errorf("calculateEddington(%v) = %d, want %d", tc.values, got, tc.want)
			}
		})
	}
}

// buildEddingtonSlice creates a slice of n values where the i-th value
// (0-indexed) equals n-i, producing an Eddington number of exactly n.
func buildEddingtonSlice(n int) []float64 {
	vals := make([]float64, n)
	for i := range n {
		vals[i] = float64(n - i)
	}
	return vals
}

// ---------------------------------------------------------------------------
// TestCalculateStreaks
// ---------------------------------------------------------------------------

func daySeq(dates ...string) []time.Time {
	times := make([]time.Time, len(dates))
	for i, d := range dates {
		t, _ := time.Parse("2006-01-02", d)
		times[i] = t
	}
	return times
}

func TestCalculateDayStreaks(t *testing.T) {
	tests := []struct {
		name           string
		days           []time.Time
		wantMax        int
		wantHistoryLen int // just check number of segments
	}{
		{
			name:           "empty",
			days:           []time.Time{},
			wantMax:        0,
			wantHistoryLen: 0,
		},
		{
			name:           "single day",
			days:           daySeq("2025-01-01"),
			wantMax:        1,
			wantHistoryLen: 1,
		},
		{
			name:           "three consecutive days",
			days:           daySeq("2025-01-01", "2025-01-02", "2025-01-03"),
			wantMax:        3,
			wantHistoryLen: 1,
		},
		{
			name: "two separate streaks",
			days: daySeq(
				"2025-01-01", "2025-01-02", "2025-01-03",
				// gap
				"2025-01-10", "2025-01-11",
			),
			wantMax:        3,
			wantHistoryLen: 2,
		},
		{
			name:           "alternating days (no streak)",
			days:           daySeq("2025-01-01", "2025-01-03", "2025-01-05"),
			wantMax:        1,
			wantHistoryLen: 3,
		},
		{
			name: "long streak then short",
			days: daySeq(
				"2025-01-01", "2025-01-02", "2025-01-03",
				"2025-01-04", "2025-01-05",
				// gap
				"2025-01-10",
			),
			wantMax:        5,
			wantHistoryLen: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, got, history := calculateDayStreaks(tc.days, time.Time{})
			if got != tc.wantMax {
				t.Errorf("maxStreak = %d, want %d", got, tc.wantMax)
			}
			if len(history) != tc.wantHistoryLen {
				t.Errorf("history len = %d, want %d (history=%v)", len(history), tc.wantHistoryLen, history)
			}
		})
	}
}

func TestCalculateWeekStreaks(t *testing.T) {
	tests := []struct {
		name    string
		days    []time.Time
		wantMax int
	}{
		{
			name:    "empty",
			days:    []time.Time{},
			wantMax: 0,
		},
		{
			name:    "single day",
			days:    daySeq("2025-01-06"), // Monday week 2
			wantMax: 1,
		},
		{
			name:    "two days same week",
			days:    daySeq("2025-01-06", "2025-01-08"),
			wantMax: 1,
		},
		{
			name:    "two consecutive weeks",
			days:    daySeq("2025-01-06", "2025-01-13"),
			wantMax: 2,
		},
		{
			name:    "three consecutive weeks",
			days:    daySeq("2025-01-06", "2025-01-13", "2025-01-20"),
			wantMax: 3,
		},
		{
			name:    "week gap breaks streak",
			days:    daySeq("2025-01-06", "2025-01-13", "2025-01-27"),
			wantMax: 2,
		},
		{
			name:    "turn of a year with 52 weeks",
			days:    daySeq("2025-12-28", "2025-12-29"),
			wantMax: 2,
		},
		{
			name:    "week 53 without an activity",
			days:    daySeq("2026-12-27", "2027-01-04"),
			wantMax: 1,
		},
		{
			name:    "week 53 with an activity",
			days:    daySeq("2026-12-27", "2027-01-03", "2027-01-04"),
			wantMax: 3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, got := calculateWeekStreaks(tc.days, time.Time{})
			if got != tc.wantMax {
				t.Errorf("maxWeekStreak = %d, want %d", got, tc.wantMax)
			}
		})
	}
}

// A long streak stays in the history, however many short ones follow it.
func TestStreakHistoryHasTheLongest(t *testing.T) {
	first := daySeq("2026-01-01")[0]
	days := []time.Time{first, first.AddDate(0, 0, 1), first.AddDate(0, 0, 2)}
	for i := range 25 {
		days = append(days, first.AddDate(0, 0, 10+2*i))
	}
	_, longest, history := calculateDayStreaks(days, first)
	if want := (streakPeriod{From: "2026-01-01", To: "2026-01-03", Count: 3}); longest != 3 || len(history) != 20 || history[0] != want {
		t.Errorf("longest = %d, history = %v; want 20 streaks, first %v", longest, history, want)
	}
}

func TestCurrentStreaks(t *testing.T) {
	days := daySeq("2026-06-05", "2026-06-06", "2026-06-07") // Friday to Sunday
	for _, tt := range []struct {
		today      string
		day, weeks int
	}{
		{"2026-06-03", 0, 0}, // all days are later than tomorrow
		{"2026-06-05", 2, 1}, // Sunday is later than tomorrow
		{"2026-06-06", 3, 1}, // Sunday has begun where the last activity was
		{"2026-06-07", 3, 1},
		{"2026-06-08", 3, 1},
		{"2026-06-09", 0, 1},
		{"2026-06-14", 0, 1},
		{"2026-06-15", 0, 0},
	} {
		today := daySeq(tt.today)[0]
		day, longest, _ := calculateDayStreaks(days, today)
		weeks, _ := calculateWeekStreaks(days, today)
		if day != tt.day || weeks != tt.weeks || longest != 3 {
			t.Errorf("on %s: %d days of at most %d, %d weeks; want %d of 3, %d", tt.today, day, longest, weeks, tt.day, tt.weeks)
		}
	}
	// The activity on Monday is in the next week, which has begun there.
	if weeks, _ := calculateWeekStreaks(daySeq("2026-06-07", "2026-06-08"), daySeq("2026-06-07")[0]); weeks != 2 {
		t.Errorf("current week streak on Sunday = %d, want 2", weeks)
	}
}

// The current streak goes by the day of the account, wherever the server is.
func TestCurrentStreakOnAccountDay(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	h := &Handler{DB: db}
	for zone, offset := range map[string]int{"Pacific/Kiritimati": 14, "Etc/GMT+12": -12} {
		for daysAgo, want := range map[int]int{0: 1, 1: 1, 2: 0} {
			id := uuid.NewString()
			if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users (id, username, email, registration_source, timezone)
				VALUES ($1, $2, $3, 'test', $4)`, id, "streak-"+id, "streak-"+id+"@example.test", zone); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				for _, query := range []string{"DELETE FROM activities WHERE user_id = $1", "DELETE FROM users WHERE id = $1"} {
					if _, err := db.Pool.Exec(context.Background(), query, id); err != nil {
						t.Error(err)
					}
				}
			})
			now := time.Now().In(time.FixedZone("", offset*3600))
			noon := time.Date(now.Year(), now.Month(), now.Day()-daysAgo, 12, 0, 0, 0, now.Location())
			if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, timezone, file_hash)
				VALUES ($1, 'running', $2, $3, $4)`, id, noon, zone, uuid.NewString()); err != nil {
				t.Fatal(err)
			}
			for field, get := range map[string]http.HandlerFunc{"current_streak": h.GetStreaks, "current_day_streak": h.GetLifetimeStats} {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				rec := httptest.NewRecorder()
				get(rec, req.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, id)))
				if wantField := fmt.Sprintf(`"%s":%d,`, field, want); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), wantField) {
					t.Errorf("%s, last activity %d days ago: %d %s, want %s", zone, daysAgo, rec.Code, rec.Body.String(), wantField)
				}
			}
		}
	}
}

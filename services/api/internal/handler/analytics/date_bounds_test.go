package analytics

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseDateOnlyBounds(t *testing.T) {
	for _, tc := range []struct {
		name     string
		query    string
		wantFrom string
		wantTo   string
	}{
		{"absent", "", "0001-01-01", ""},
		{"empty", "?from=&to=", "0001-01-01", ""},
		{"invalid", "?from=no-date&to=2025-02-29", "0001-01-01", ""},
		{"earliest explicit date", "?to=0001-01-01", "0001-01-01", "0001-01-01"},
		{"leap day", "?from=2024-02-01&to=2024-02-29", "2024-02-01", "2024-02-29"},
		{"unrelated filters", "?from=2024-02-01&to=2024-02-29&sport_type=cycling&tags=test", "2024-02-01", "2024-02-29"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, to := parseDateOnlyBounds(httptest.NewRequest("GET", "/analytics/hrv"+tc.query, nil))
			if got := from.Format(time.DateOnly); got != tc.wantFrom {
				t.Errorf("from = %s, want %s", got, tc.wantFrom)
			}
			if tc.wantTo == "" {
				if to != nil {
					t.Fatalf("to = %s, want an unspecified upper bound", to)
				}
				return
			}
			if to == nil || to.Format(time.DateOnly) != tc.wantTo {
				t.Fatalf("to = %v, want explicit %s", to, tc.wantTo)
			}
		})
	}
}

func TestDateOnlyDefaultsPreserveExplicitEnd(t *testing.T) {
	handler := Handler{}
	for _, text := range []string{"0001-01-01", "2024-02-29"} {
		request := httptest.NewRequest("GET", "/analytics/hrv?to="+text, nil)
		_, direct := parseDateOnly(request)
		_, account, ok := handler.accountDates(httptest.NewRecorder(), request, "")
		if !ok || direct.Format(time.DateOnly) != text || account.Format(time.DateOnly) != text {
			t.Fatalf("explicit %s: direct = %s, account = %s, ok = %v", text, direct, account, ok)
		}
	}
}

func TestDateOnlyDefaultsUseNowForMissingOrInvalidEnd(t *testing.T) {
	for _, query := range []string{"", "?to=", "?to=2025-02-29"} {
		before := time.Now()
		_, to := parseDateOnly(httptest.NewRequest("GET", "/analytics/hrv"+query, nil))
		after := time.Now()
		if to.Before(before) || to.After(after) {
			t.Errorf("query %q: default end = %s, want current time", query, to)
		}
	}
}

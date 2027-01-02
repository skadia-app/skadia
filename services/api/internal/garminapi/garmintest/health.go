package garmintest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/garminapi"
)

// Health is what an account has besides its activities. A day that is not in a
// list has no values, but for a day without a fitness age Garmin answers with the
// one before.
type Health struct {
	Days       []garminapi.DailySummary
	Nights     []garminapi.DailySleep
	HRV        []garminapi.HRVSummary
	Weights    []garminapi.DailyWeightSummary
	FitnessAge map[string]float64 // by day
}

// The kinds of health values that a request can ask for.
const (
	Days       = "days"
	Nights     = "nights"
	HRV        = "hrv"
	Weights    = "weights"
	FitnessAge = "fitness age"
)

// Asked is a request for health values from First to Last, both like 2026-05-01.
// Kind is empty for any other request.
type Asked struct{ Kind, First, Last string }

// SetHealth gives the account of a key these values, and makes the key valid.
func (s *Server) SetHealth(key string, health Health) {
	s.mu.Lock()
	known := s.accounts[key]
	s.mu.Unlock()
	s.Set(key, known.activities...)
	s.mu.Lock()
	defer s.mu.Unlock()
	known = s.accounts[key]
	known.health = health
	s.accounts[key] = known
}

// Asked returns the requests for health values since the last call.
func (s *Server) Asked() []Asked {
	s.mu.Lock()
	defer s.mu.Unlock()
	asked := s.asked
	s.asked = nil
	return asked
}

// AskedFor tells which health values a request asks for.
func AskedFor(r *http.Request) Asked {
	path := r.URL.Path
	period := func(kind, rest string) Asked {
		first, last, _ := strings.Cut(rest, "/")
		return Asked{kind, first, last}
	}
	switch path {
	case "/usersummary-service/v2/dailysummaries":
		return Asked{Days, r.FormValue("startDate"), r.FormValue("endDate")}
	case "/sleep-service/sleep/dailySleepSummariesByDate":
		return Asked{Nights, r.FormValue("startDate"), r.FormValue("endDate")}
	}
	if rest, ok := strings.CutPrefix(path, "/hrv-service/hrv/daily/"); ok {
		return period(HRV, rest)
	}
	if rest, ok := strings.CutPrefix(path, "/weight-service/weight/range/"); ok {
		return period(Weights, rest)
	}
	if day, ok := strings.CutPrefix(path, "/fitnessage-service/fitnessage/v2/"); ok {
		return Asked{FitnessAge, day, day}
	}
	return Asked{}
}

func (h Health) answer(w http.ResponseWriter, asked Asked) {
	var answer any
	switch asked.Kind {
	case Days:
		answer = garminapi.DailySummaries{Data: within(h.Days, asked, func(d garminapi.DailySummary) string { return d.CalendarDate })}
	case Nights:
		answer = within(h.Nights, asked, func(d garminapi.DailySleep) string { return d.CalendarDate })
	case HRV:
		answer = garminapi.HRVDailySummary{HRVSummaries: within(h.HRV, asked, func(d garminapi.HRVSummary) string { return d.CalendarDate })}
	case Weights:
		answer = garminapi.WeightRange{DailyWeightSummaries: within(h.Weights, asked, func(d garminapi.DailyWeightSummary) string { return d.SummaryDate })}
	case FitnessAge:
		known := ""
		for day := range h.FitnessAge {
			if day <= asked.First {
				known = max(known, day)
			}
		}
		age := h.FitnessAge[known]
		if known == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		answer = garminapi.FitnessAge{FitnessAge: &age}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// within returns the entries of a period, the oldest first. One without a day is
// always among them.
func within[T any](all []T, asked Asked, day func(T) string) []T {
	list := slices.DeleteFunc(slices.Clone(all), func(v T) bool { d := day(v); return d != "" && (d < asked.First || d > asked.Last) })
	slices.SortStableFunc(list, func(a, b T) int { return strings.Compare(day(a), day(b)) })
	return append([]T{}, list...)
}

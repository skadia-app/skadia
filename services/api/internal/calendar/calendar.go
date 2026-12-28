// Package calendar resolves inclusive activity statistics ranges. A day is
// represented at midnight UTC, independently of the length of the local day.
package calendar

import (
	"fmt"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

type Range struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func Day(at time.Time) time.Time {
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
}

func AccountDay(at time.Time, zone string) time.Time {
	_, loc := timezone.Resolve(zone)
	return Day(at.In(loc))
}

// Parse keeps absent bounds distinct from year one's first day.
func Parse(from, to string) (Range, error) {
	return ParseFields(from, to, "from", "to", false)
}

// ParseFields preserves the caller's field names in validation errors.
func ParseFields(from, to, fromField, toField string, required bool) (Range, error) {
	r := Range{strings.TrimSpace(from), strings.TrimSpace(to)}
	for _, bound := range []struct{ field, value string }{{fromField, r.From}, {toField, r.To}} {
		if bound.value == "" {
			if required {
				return Range{}, fmt.Errorf("%s is required", bound.field)
			}
			continue
		}
		if d, err := time.Parse(time.DateOnly, bound.value); err != nil || d.Year() < 1 {
			return Range{}, fmt.Errorf("%s must be YYYY-MM-DD between 0001-01-01 and 9999-12-31", bound.field)
		}
	}
	if r.Empty() {
		return Range{}, fmt.Errorf("%s precedes %s", toField, fromField)
	}
	return r, nil
}

// Empty is true for disjoint intersections. Two omitted ends mean all history.
func (r Range) Empty() bool { return r.To != "" && r.From > r.To }

func (r Range) Intersect(other Range) Range {
	r.From = max(r.From, other.From)
	if r.To == "" || (other.To != "" && other.To < r.To) {
		r.To = other.To
	}
	return r
}

func between(start, end time.Time) Range {
	return Range{start.Format(time.DateOnly), end.Format(time.DateOnly)}
}

// LastDays counts today as day one. Check before doing date arithmetic,
// including for an untrusted count large enough to overflow AddDate.
func LastDays(today time.Time, n int) (Range, error) {
	if n < 1 || int64(n) > (today.Unix()-time.Time{}.Unix())/86400+1 {
		return Range{}, fmt.Errorf("days outside representable calendar range")
	}
	return between(today.AddDate(0, 0, 1-n), today), nil
}

func months(today time.Time, n int) Range {
	y, m, d := today.Date()
	last := time.Date(y, m+1-time.Month(n), 0, 0, 0, 0, 0, time.UTC)
	if today.AddDate(0, 0, 1).Day() == 1 || d > last.Day() {
		d = last.Day()
	}
	return between(last.AddDate(0, 0, d-last.Day()+1), today)
}

// Presets is the common profile and assistant vocabulary.
func Presets(today time.Time) map[string]Range {
	year := time.Date(today.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	result := map[string]Range{
		"thisYear": between(year, today),
	}
	for _, n := range []int{30, 90} {
		if r, err := LastDays(today, n); err == nil {
			result[fmt.Sprintf("%dd", n)] = r
		}
	}
	if today.Year() > 1 || today.Month() > 6 {
		result["6m"] = months(today, 6)
	}
	if today.Year() > 1 {
		result["1y"] = months(today, 12)
		result["ly"] = between(year.AddDate(-1, 0, 0), year.AddDate(0, 0, -1))
	}
	return result
}

// TurnRanges adds completed and current periods for natural-language requests.
func TurnRanges(today time.Time) map[string]Range {
	all := Presets(today)
	monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	first := today.AddDate(0, 0, 1-today.Day())
	yesterday := today.AddDate(0, 0, -1)
	all["thisWeek"] = between(monday, today)
	all["thisMonth"] = between(first, today)
	if yesterday.Year() > 0 {
		all["yesterday"] = between(yesterday, yesterday)
	}
	if monday.AddDate(0, 0, -7).Year() > 0 {
		all["lastWeek"] = between(monday.AddDate(0, 0, -7), monday.AddDate(0, 0, -1))
	}
	if first.AddDate(0, -1, 0).Year() > 0 {
		all["lastMonth"] = between(first.AddDate(0, -1, 0), first.AddDate(0, 0, -1))
	}
	return all
}

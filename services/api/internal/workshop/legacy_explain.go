package workshop

import (
	"cmp"
	"slices"
)

// Explanation codes for the difference between a legacy usage total and
// the total of the dated history.
const (
	// LegacyRotationDoubleCount: a rotation member's stored total also
	// counted the rides of the other members; the dated windows replace it.
	LegacyRotationDoubleCount = "rotation_double_count_removed"
	// LegacyMultisportDoubleCount: the stored total counted a multisport
	// activity in addition to its legs with the same entry.
	LegacyMultisportDoubleCount = "multisport_double_count_removed"
	// LegacyRecordedUsage: an entry without a stored total receives the
	// rides recorded with it.
	LegacyRecordedUsage = "recorded_usage_added"
	// LegacyInvalidTotalRemoved: an invalid stored total, e.g. a negative
	// one, gives way to the rides recorded with the entry, if any.
	LegacyInvalidTotalRemoved = "invalid_total_removed"
	// LegacyTimeRecounted: the stored hours of the same rides still included
	// pauses.
	LegacyTimeRecounted = "time_recounted"
)

// LegacyExplanation accounts for part of the change of one usage total.
// Scope is GearTarget or PartTarget; Count is the number of entries.
type LegacyExplanation struct {
	Scope  string  `json:"scope"`
	Metric Metric  `json:"metric"`
	Code   string  `json:"code"`
	Delta  float64 `json:"delta"`
	Count  int     `json:"count"`
}

// Explanations attribute every change between Before and After usage
// totals to its cause. Together, the deltas of one scope and metric equal
// After minus Before.
func (r LegacyReport) Explanations() []LegacyExplanation {
	type key struct {
		scope  string
		metric Metric
		code   string
	}
	sums := map[key]*LegacyExplanation{}
	for _, reading := range r.Reconciliation {
		var code string
		var delta float64
		switch {
		case reading.Source == "invalid" && reading.Stored != nil:
			code, delta = LegacyInvalidTotalRemoved, -*reading.Stored
			if reading.Result != nil {
				delta += *reading.Result
			}
		case reading.Result == nil:
		case reading.Stored == nil:
			code, delta = LegacyRecordedUsage, *reading.Result
		case reading.Source == "rotation":
			code, delta = LegacyRotationDoubleCount, *reading.Result-*reading.Stored
		case reading.Source == "multisport":
			code, delta = LegacyMultisportDoubleCount, *reading.Result-*reading.Stored
		case reading.Source == "time":
			code, delta = LegacyTimeRecounted, *reading.Result-*reading.Stored
		}
		if code == "" || delta == 0 {
			continue
		}
		k := key{reading.Target.Kind, reading.Metric, code}
		if sums[k] == nil {
			sums[k] = &LegacyExplanation{Scope: k.scope, Metric: k.metric, Code: k.code}
		}
		sums[k].Delta += delta
		sums[k].Count++
	}
	out := make([]LegacyExplanation, 0, len(sums))
	for _, e := range sums {
		out = append(out, *e)
	}
	slices.SortFunc(out, func(a, b LegacyExplanation) int {
		return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Metric, b.Metric), cmp.Compare(a.Code, b.Code))
	})
	return out
}

// LegacyFills describes the fills taken over: InAssembly stayed inside the
// part they were recorded in, the others lost their place with a review
// point. Previous records never hold an initial volume, so it is unknown
// for each of them.
type LegacyFills struct {
	Count      int `json:"count"`
	InAssembly int `json:"inAssembly"`
}

func (r LegacyReport) FillSummary() (LegacyFills, error) {
	out := LegacyFills{Count: len(r.Evidence.Fills)}
	if out.Count == 0 {
		return out, nil
	}
	timeline, err := BuildTimeline(r.Baseline)
	if err != nil {
		return out, err
	}
	for _, s := range timeline.Direct {
		if s.End.IsZero() && s.ParentID != "" && slices.Contains(r.Evidence.Fills, s.PartID) {
			out.InAssembly++
		}
	}
	return out, nil
}

package workshop

import (
	"fmt"
	"math"
	"time"
)

type WearDirection string

const (
	Increasing WearDirection = "increasing"
	Decreasing WearDirection = "decreasing"
)

type MeasurementSeries struct {
	ID        string        `json:"id"`
	Target    Target        `json:"target"`
	Key       string        `json:"key"`
	Unit      string        `json:"unit"`
	Direction WearDirection `json:"direction"`
	Limit     *float64      `json:"limit,omitempty"`
}

type MeasurementPoint struct {
	ID       string    `json:"id"`
	SeriesID string    `json:"seriesId"`
	At       time.Time `json:"at"`
	Order    int       `json:"order"`
	Value    float64   `json:"value"`
}

type MeasurementStatus struct {
	MeasurementSeries
	Latest  *MeasurementPoint `json:"latest,omitempty"`
	Warning bool              `json:"warning"`
}

// EvaluateMeasurements uses effective points after corrections or deletions.
// A service or a change of location has no bearing on the latest reading.
func EvaluateMeasurements(asOf time.Time, series []MeasurementSeries, points []MeasurementPoint) ([]MeasurementStatus, error) {
	if asOf.IsZero() {
		return nil, fmt.Errorf("missing measurement evaluation time")
	}
	out := make([]MeasurementStatus, len(series))
	byID := make(map[string]*MeasurementStatus, len(series))
	for i, s := range series {
		if s.ID == "" || byID[s.ID] != nil || !s.Target.valid() || s.Key == "" || s.Unit == "" ||
			(s.Direction != Increasing && s.Direction != Decreasing) || (s.Limit != nil && !finiteMeasurement(*s.Limit)) {
			return nil, fmt.Errorf("invalid or duplicate measurement series %q", s.ID)
		}
		out[i].MeasurementSeries = s
		byID[s.ID] = &out[i]
	}
	type sequence struct {
		series string
		at     time.Time
		order  int
	}
	seen := make(map[sequence]bool, len(points))
	ids := make(map[string]bool, len(points))
	for _, p := range points {
		status := byID[p.SeriesID]
		k := sequence{p.SeriesID, p.At.UTC(), p.Order}
		if status == nil || p.ID == "" || ids[p.ID] || seen[k] || p.At.IsZero() || !finiteMeasurement(p.Value) {
			return nil, fmt.Errorf("invalid or ambiguous measurement %q", p.ID)
		}
		seen[k], ids[p.ID] = true, true
		last := status.Latest
		if p.At.After(asOf) || (last != nil && (p.At.Before(last.At) || p.At.Equal(last.At) && p.Order < last.Order)) {
			continue
		}
		status.Latest = &p
		if status.Limit != nil {
			if status.Direction == Increasing {
				status.Warning = p.Value >= *status.Limit
			} else {
				status.Warning = p.Value <= *status.Limit
			}
		}
	}
	return out, nil
}

func finiteMeasurement(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

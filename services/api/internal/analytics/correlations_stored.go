package analytics

import (
	"bytes"
	"encoding/json"
	"math"
)

// ReadStoredCorrelations checks a stored result of ComputeCorrelations and
// returns its entries. Only the fields FeatureA, FeatureB, LagDays, RPearson
// and N are filled. An unknown form or one bad entry makes the whole result
// unreadable.
func ReadStoredCorrelations(data []byte) ([]CorrelationEntry, bool) {
	var stored struct {
		Correlations        json.RawMessage `json:"correlations"`
		TotalPairsEvaluated *int            `json:"total_pairs_evaluated"`
	}
	if json.Unmarshal(data, &stored) != nil || stored.TotalPairsEvaluated == nil {
		return nil, false
	}
	// The writer stores null when no pair could be computed.
	if string(bytes.TrimSpace(stored.Correlations)) == "null" {
		return nil, *stored.TotalPairsEvaluated == 0
	}
	var entries []struct {
		FeatureA *string  `json:"feature_a"`
		FeatureB *string  `json:"feature_b"`
		LagDays  *int     `json:"lag_days"`
		RPearson *float64 `json:"r_pearson"`
		N        *int     `json:"n"`
	}
	if json.Unmarshal(stored.Correlations, &entries) != nil || len(entries) > *stored.TotalPairsEvaluated ||
		len(entries) == 0 && *stored.TotalPairsEvaluated != 0 {
		return nil, false
	}
	known := map[metricPair]bool{}
	for _, pair := range correlationPairs {
		known[pair] = true
	}
	out := make([]CorrelationEntry, 0, len(entries))
	for _, e := range entries {
		if e.FeatureA == nil || e.FeatureB == nil || e.LagDays == nil || e.RPearson == nil || e.N == nil ||
			!known[metricPair{*e.FeatureA, *e.FeatureB}] ||
			*e.LagDays < 0 || *e.LagDays > maxLagDays ||
			math.Abs(*e.RPearson) > 1 || *e.N < minPairs {
			return nil, false
		}
		out = append(out, CorrelationEntry{FeatureA: *e.FeatureA, FeatureB: *e.FeatureB, LagDays: *e.LagDays, RPearson: *e.RPearson, N: *e.N})
	}
	return out, true
}

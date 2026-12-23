package analytics

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

const (
	correlationsCacheKey = "correlations"
	minPairs             = 10
	maxLagDays           = 7
	correlationDays      = 180
)

// CorrelationEntry represents a single feature-pair correlation result.
type CorrelationEntry struct {
	FeatureA             string         `json:"feature_a"`
	FeatureB             string         `json:"feature_b"`
	LagDays              int            `json:"lag_days"`
	RPearson             float64        `json:"r_pearson"`
	RSpearman            *float64       `json:"r_spearman"`
	AbsR                 float64        `json:"abs_r"`
	N                    int            `json:"n"`
	Interpretation       string         `json:"interpretation"`
	InterpretationKey    string         `json:"interpretation_key"`
	InterpretationParams map[string]any `json:"interpretation_params,omitempty"`
}

// CorrelationsResult is the top-level output stored in analytics_cache.
type CorrelationsResult struct {
	Correlations        []CorrelationEntry `json:"correlations"`
	TotalPairsEvaluated int                `json:"total_pairs_evaluated"`
}

// metricPair defines the two series to correlate.
type metricPair struct {
	a string
	b string
}

var correlationPairs = []metricPair{
	{"hrv_rmssd", "tss"},
	{"hrv_rmssd", "atl"},
	{"sleep_score", "tss"},
	{"sleep_score", "hrv_rmssd"},
}

// ComputeCorrelations berechnet Pearson + Spearman zwischen Metriken mit Lag-Analyse
// (0–7 Tage) und schreibt das Ergebnis in analytics_cache (key: "correlations").
//
// Each pair of metrics appears once, with its strongest day offset.
// A metric that cannot be read only leaves out its own pairs.
//
// Graceful skip pro Metrik-Paar: weniger als 10 überlappende Tage → überspringen.
func ComputeCorrelations(ctx context.Context, db *database.DB, userID string) error {
	series, failed := fetchDailySeriesSet(ctx, db, userID, []string{"hrv_rmssd", "tss", "atl", "sleep_score"}, correlationDays)
	if len(series) == 0 {
		return failed
	}

	// Collect all dates across all series
	dateSet := make(map[string]struct{})
	for _, s := range series {
		for d := range s {
			dateSet[d] = struct{}{}
		}
	}
	allDates := make([]string, 0, len(dateSet))
	for d := range dateSet {
		allDates = append(allDates, d)
	}
	sort.Strings(allDates)

	var allCorrelations []CorrelationEntry

	for lag := 0; lag <= maxLagDays; lag++ {
		for _, pair := range correlationPairs {
			seriesA := series[pair.a]
			seriesB := series[pair.b]

			var xs, ys []float64
			for _, dt := range allDates {
				valA, okA := seriesA[dt]
				if !okA {
					continue
				}
				laggedDt := shiftDateString(dt, lag)
				valB, okB := seriesB[laggedDt]
				if !okB {
					continue
				}
				xs = append(xs, valA)
				ys = append(ys, valB)
			}

			if len(xs) < minPairs {
				continue
			}

			rPearson, ok := pearsonR(xs, ys)
			if !ok {
				continue
			}

			var rSpearman *float64
			if rs, ok := spearmanR(xs, ys); ok {
				rSpearman = &rs
			}

			interpretationKey := interpretR(rPearson, false)
			allCorrelations = append(allCorrelations, CorrelationEntry{
				FeatureA:          pair.a,
				FeatureB:          pair.b,
				LagDays:           lag,
				RPearson:          roundN(rPearson, 3),
				RSpearman:         roundSpearman(rSpearman),
				AbsR:              roundN(math.Abs(rPearson), 3),
				N:                 len(xs),
				Interpretation:    legacyInterpretR(rPearson, false),
				InterpretationKey: interpretationKey,
				InterpretationParams: map[string]any{
					"strength":  correlationStrengthCode(rPearson),
					"direction": correlationDirectionCode(rPearson, false),
				},
			})
		}
	}

	result := CorrelationsResult{
		Correlations:        strongestPerPair(allCorrelations),
		TotalPairsEvaluated: len(allCorrelations),
	}

	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return errors.Join(failed, db.UpsertAnalyticsCache(ctx, userID, correlationsCacheKey, data))
}

// strongestPerPair keeps the day offset with the strongest correlation of each
// pair of metrics, the smaller offset on a tie, and sorts the pairs by it.
func strongestPerPair(all []CorrelationEntry) []CorrelationEntry {
	sorted := slices.Clone(all)
	slices.SortStableFunc(sorted, func(a, b CorrelationEntry) int { return cmp.Compare(b.AbsR, a.AbsR) })
	seen := map[metricPair]bool{}
	return slices.DeleteFunc(sorted, func(c CorrelationEntry) bool {
		pair := metricPair{c.FeatureA, c.FeatureB}
		known := seen[pair]
		seen[pair] = true
		return known
	})
}

// --- Statistical functions ---

// pearsonR berechnet den Pearson-Korrelationskoeffizienten via manuelle Formel.
func pearsonR(xs, ys []float64) (float64, bool) {
	n := len(xs)
	if n < 3 {
		return 0, false
	}

	var sumX, sumY float64
	for i := range xs {
		sumX += xs[i]
		sumY += ys[i]
	}
	meanX := sumX / float64(n)
	meanY := sumY / float64(n)

	var num, denX, denY float64
	for i := range xs {
		dx := xs[i] - meanX
		dy := ys[i] - meanY
		num += dx * dy
		denX += dx * dx
		denY += dy * dy
	}
	den := math.Sqrt(denX * denY)
	if den == 0 {
		return 0, false
	}
	r := num / den
	if math.IsNaN(r) {
		return 0, false
	}
	return r, true
}

// spearmanR berechnet den Spearman-Rangkorrelationskoeffizienten
// als Pearson auf den Rängen.
func spearmanR(xs, ys []float64) (float64, bool) {
	if len(xs) < 3 {
		return 0, false
	}
	rankX := rankData(xs)
	rankY := rankData(ys)
	return pearsonR(rankX, rankY)
}

// rankData weist jedem Element seinen Rang zu (1-basiert, mittlerer Rang bei Gleichstand).
func rankData(vals []float64) []float64 {
	n := len(vals)
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool {
		return vals[idx[a]] < vals[idx[b]]
	})

	ranks := make([]float64, n)
	for i := 0; i < n; {
		j := i + 1
		for j < n && vals[idx[j]] == vals[idx[i]] {
			j++
		}
		// Mittlerer Rang für Gleichstandsgruppe
		avgRank := float64(i+j+1) / 2.0 // 1-basiert: (i+1 + j) / 2
		for k := i; k < j; k++ {
			ranks[idx[k]] = avgRank
		}
		i = j
	}
	return ranks
}

// interpretR returns a stable i18n key for the Pearson-r interpretation.
func interpretR(r float64, inverse bool) string {
	return "analytics.correlation." + correlationStrengthCode(r) + "_" + correlationDirectionCode(r, inverse)
}

func correlationStrengthCode(r float64) string {
	absR := math.Abs(r)

	switch {
	case absR < 0.1:
		return "none"
	case absR < 0.3:
		return "weak"
	case absR < 0.5:
		return "moderate"
	case absR < 0.7:
		return "strong"
	default:
		return "very_strong"
	}
}

func correlationDirectionCode(r float64, inverse bool) string {
	effectiveR := r
	if inverse {
		effectiveR = -r
	}
	if effectiveR < 0 {
		return "negative"
	}
	return "positive"
}

func legacyInterpretR(r float64, inverse bool) string {
	absR := math.Abs(r)

	var strength string
	switch {
	case absR < 0.1:
		strength = "keine"
	case absR < 0.3:
		strength = "schwache"
	case absR < 0.5:
		strength = "moderate"
	case absR < 0.7:
		strength = "starke"
	default:
		strength = "sehr starke"
	}

	effectiveR := r
	if inverse {
		effectiveR = -r
	}
	direction := "positive"
	if effectiveR < 0 {
		direction = "negative"
	}
	return strength + " " + direction + " Korrelation"
}

// shiftDateString addiert lag Tage zu einem "2006-01-02" Datumsstring.
func shiftDateString(dt string, lag int) string {
	t, err := time.Parse("2006-01-02", dt)
	if err != nil {
		return dt
	}
	return t.AddDate(0, 0, lag).Format("2006-01-02")
}

// roundSpearman rundet einen optionalen Spearman-Koeffizienten.
func roundSpearman(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := roundN(*p, 3)
	return &v
}

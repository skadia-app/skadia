package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sort"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

const (
	anomaliesCacheKey = "anomalies"
	minDataPoints     = 14
	windowDays        = 30
	anomalyDays       = 90
	zscoreThreshold   = 2.0 // absolute value; anomaly when |z| >= 2
)

// AnomalyDetail holds per-metric detail for a single anomaly day.
type AnomalyDetail struct {
	Metric       string  `json:"metric"`
	Value        float64 `json:"value"`
	ZScore       float64 `json:"zscore"`
	BaselineMean float64 `json:"baseline_mean"`
	BaselineStd  float64 `json:"baseline_std"`
}

// AnomalyEntry represents a day with at least one detected anomaly.
type AnomalyEntry struct {
	Date            string          `json:"date"`
	Severity        string          `json:"severity"`
	AffectedMetrics []string        `json:"affected_metrics"`
	Details         []AnomalyDetail `json:"details"`
}

var anomalyMetrics = []string{"resting_hr", "hrv_rmssd", "sleep_score", "spo2"}

// DetectAnomalies erkennt Anomalien via Rolling Z-Score über HRV, Resting HR,
// Sleep und SpO2. Flaggt Werte mit |z| >= 2.0.
// Schreibt das Ergebnis in analytics_cache (key: "anomalies").
//
// A metric that cannot be read does not keep the others from being checked.
//
// Graceful skip: weniger als 14 Datenpunkte pro Metrik → Metrik überspringen.
func DetectAnomalies(ctx context.Context, db *database.DB, userID string) error {
	// date -> AnomalyEntry
	allAnomalies := make(map[string]*AnomalyEntry)

	sevRank := map[string]int{"low": 0, "medium": 1, "high": 2}

	series, failed := fetchDailySeriesSet(ctx, db, userID, anomalyMetrics, anomalyDays)
	if len(series) == 0 {
		return failed
	}
	for _, metric := range anomalyMetrics {
		daily := series[metric]
		if len(daily) < minDataPoints {
			continue
		}

		dates := sortedKeys(daily)
		values := make([]float64, len(dates))
		for i, d := range dates {
			values[i] = daily[d]
		}

		for i := range values {
			windowStart := max(i-windowDays, 0)
			window := values[windowStart:i]
			if len(window) < 7 {
				continue
			}

			baselineMean, baselineStd := sampleMeanStd(window)
			if baselineStd == 0 {
				continue
			}

			zscore := (values[i] - baselineMean) / baselineStd
			absZ := math.Abs(zscore)
			if absZ < zscoreThreshold {
				continue
			}

			severity := "low"
			if absZ >= 3.0 {
				severity = "high"
			} else if absZ >= 2.5 {
				severity = "medium"
			}

			dt := dates[i]
			entry, exists := allAnomalies[dt]
			if !exists {
				entry = &AnomalyEntry{
					Date:     dt,
					Severity: severity,
				}
				allAnomalies[dt] = entry
			} else if sevRank[severity] > sevRank[entry.Severity] {
				entry.Severity = severity
			}

			entry.AffectedMetrics = append(entry.AffectedMetrics, metric)
			entry.Details = append(entry.Details, AnomalyDetail{
				Metric:       metric,
				Value:        roundN(values[i], 2),
				ZScore:       roundN(zscore, 3),
				BaselineMean: roundN(baselineMean, 2),
				BaselineStd:  roundN(baselineStd, 2),
			})
		}
	}

	// Sort by date
	result := make([]AnomalyEntry, 0, len(allAnomalies))
	for _, e := range allAnomalies {
		result = append(result, *e)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Date < result[j].Date
	})

	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return errors.Join(failed, db.UpsertAnalyticsCache(ctx, userID, anomaliesCacheKey, data))
}

// sortedKeys gibt die Keys einer map[string]float64 sortiert zurück.
func sortedKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// sampleMeanStd berechnet Mittelwert und Sample-Standardabweichung (ddof=1).
func sampleMeanStd(vals []float64) (mean, std float64) {
	n := float64(len(vals))
	if n == 0 {
		return 0, 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	mean = sum / n
	if n < 2 {
		return mean, 0
	}
	var variance float64
	for _, v := range vals {
		d := v - mean
		variance += d * d
	}
	variance /= n - 1 // sample std (ddof=1)
	std = math.Sqrt(variance)
	return
}

// roundN rundet auf n Dezimalstellen.
func roundN(v float64, decimals int) float64 {
	factor := math.Pow(10, float64(decimals))
	return math.Round(v*factor) / factor
}

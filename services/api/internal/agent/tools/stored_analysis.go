package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/analytics"
)

// storedAnalysisLimit is the number of entries one result carries.
const storedAnalysisLimit = 5

// storedClusterLabels are the label keys written by
// services/ml/analytics/clustering.py.
var storedClusterLabels = map[string]bool{
	"mountain": true, "recovery": true, "endurance": true,
	"interval": true, "race": true, "mixed": true,
}

// storedAnalysisRow is one analytics_cache row; ComputedAt is nil when the
// account has none.
type storedAnalysisRow struct {
	Data                  []byte
	ComputedAt, ExpiresAt *time.Time
}

// getStoredAnalysis reads the stored clusters or correlations of an account
// and judges them at one instant after the read. It never computes anything.
func getStoredAnalysis(ctx context.Context, pool *pgxpool.Pool, userID, analysis, cacheKey string) (map[string]any, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("RLS context not initialized: userID is required")
	}
	var row storedAnalysisRow
	var asOf time.Time
	// The database clock also wrote computed_at and expires_at.
	err := withReadonlyPoolUserTx(ctx, pool, userID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT c.data, c.computed_at, c.expires_at, clock_timestamp()
			FROM (SELECT 1) AS one
			LEFT JOIN analytics_cache c ON c.user_id = $1::uuid AND c.cache_key = $2`,
			userID, cacheKey).Scan(&row.Data, &row.ComputedAt, &row.ExpiresAt, &asOf)
	})
	if err != nil {
		return nil, err
	}
	return describeStoredAnalysis(analysis, row, asOf), nil
}

// describeStoredAnalysis returns the kind, state, times and released values of
// a stored result. No other stored field reaches the assistant.
func describeStoredAnalysis(analysis string, row storedAnalysisRow, asOf time.Time) map[string]any {
	out := map[string]any{"analysis": analysis, "version": agent.StoredAnalysisVersion, "as_of": storedTime(asOf)}
	state := func(name, note string) map[string]any {
		out["state"] = name
		if previous, ok := out["note"].(string); ok {
			note = strings.TrimSpace(note + " " + previous)
		}
		if note != "" {
			out["note"] = note
		}
		return out
	}
	if row.ComputedAt == nil {
		return state("missing", "No stored result.")
	}
	out["computed_at"] = storedTime(*row.ComputedAt)
	if row.ExpiresAt != nil {
		out["expires_at"] = storedTime(*row.ExpiresAt)
	}
	key, rows, ok := readStoredRows(analysis, row.Data)
	if !ok || row.ComputedAt.After(asOf) {
		return state("unreadable", "The stored result cannot be evaluated.")
	}
	out["total"] = len(rows)
	out[key] = rows[:min(len(rows), storedAnalysisLimit)]
	if analysis == "clustering" && len(rows) == 0 {
		out["note"] = "No groups stored; there may also be too few activities."
	}
	switch {
	case row.ExpiresAt == nil:
		return state("no_expiry", "Stored without an expiry; it may be out of date.")
	case row.ExpiresAt.Before(*row.ComputedAt):
		return state("inconsistent_times", "The expiry precedes the computation; draw no current conclusions.")
	case row.ExpiresAt.Before(asOf):
		return state("expired", "Expired: a past state, not a current one.")
	}
	return state("not_expired", "")
}

func readStoredRows(analysis string, data []byte) (key string, rows []any, ok bool) {
	rows = []any{}
	if analysis == "correlations" {
		entries, ok := analytics.ReadStoredCorrelations(data)
		for _, e := range entries {
			rows = append(rows, map[string]any{"feature_a": e.FeatureA, "feature_b": e.FeatureB,
				"b_days_after_a": e.LagDays, "pearson_r": e.RPearson, "n": e.N})
		}
		return "pairs", rows, ok
	}
	var clusters []struct {
		ID       *int    `json:"id"`
		LabelKey *string `json:"label_key"`
		Count    *int    `json:"count"`
	}
	if json.Unmarshal(data, &clusters) != nil || clusters == nil {
		return "", nil, false
	}
	seen := map[int]bool{}
	for _, c := range clusters {
		if c.ID == nil || c.LabelKey == nil || c.Count == nil ||
			*c.ID < 0 || seen[*c.ID] || *c.Count < 1 || !storedClusterLabels[*c.LabelKey] {
			return "", nil, false
		}
		seen[*c.ID] = true
		rows = append(rows, map[string]any{"id": *c.ID, "label": *c.LabelKey, "count": *c.Count})
	}
	return "groups", rows, true
}

func storedTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

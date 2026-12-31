package analytics

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReadStoredCorrelationsReadsTheWrittenForm(t *testing.T) {
	spearman := 0.4
	written, err := json.Marshal(CorrelationsResult{
		Correlations: []CorrelationEntry{
			{FeatureA: "hrv_rmssd", FeatureB: "tss", LagDays: 0, RPearson: -1, RSpearman: &spearman, N: minPairs, Interpretation: "text"},
			{FeatureA: "sleep_score", FeatureB: "hrv_rmssd", LagDays: maxLagDays, RPearson: 1, N: 90},
		},
		TotalPairsEvaluated: 32,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ReadStoredCorrelations(written)
	if !ok || len(got) != 2 {
		t.Fatalf("got %v, %v", got, ok)
	}
	if got[0].RPearson != -1 || got[0].N != minPairs || got[1].LagDays != maxLagDays || got[0].Interpretation != "" {
		t.Errorf("entries: %+v", got)
	}
}

func TestReadStoredCorrelationsEmpty(t *testing.T) {
	// The writer stores null when nothing could be computed.
	empty, err := json.Marshal(CorrelationsResult{Correlations: strongestPerPair(nil)})
	if err != nil || !strings.Contains(string(empty), `"correlations":null`) {
		t.Fatalf("writer form changed: %s %v", empty, err)
	}
	for _, data := range []string{string(empty), `{"correlations":[],"total_pairs_evaluated":0}`} {
		if got, ok := ReadStoredCorrelations([]byte(data)); !ok || len(got) != 0 {
			t.Errorf("%s: %v, %v", data, got, ok)
		}
	}
}

func TestReadStoredCorrelationsRejectsUnknownForms(t *testing.T) {
	entry := `{"feature_a":"hrv_rmssd","feature_b":"tss","lag_days":1,"r_pearson":0.5,"n":20}`
	wrap := func(entries ...string) string {
		return `{"correlations":[` + strings.Join(entries, ",") + `],"total_pairs_evaluated":4}`
	}
	if _, ok := ReadStoredCorrelations([]byte(wrap(entry))); !ok {
		t.Fatal("reference entry rejected")
	}
	changed := func(old, new string) string {
		if !strings.Contains(entry, old) {
			t.Fatalf("no %s in the reference entry", old)
		}
		return wrap(entry, strings.Replace(entry, old, new, 1))
	}
	for name, data := range map[string]string{
		"null document":          `null`,
		"list":                   `[` + entry + `]`,
		"no correlations":        `{"total_pairs_evaluated":0}`,
		"no total":               `{"correlations":[]}`,
		"null with a total":      `{"correlations":null,"total_pairs_evaluated":3}`,
		"empty with a total":     `{"correlations":[],"total_pairs_evaluated":3}`,
		"more entries than seen": `{"correlations":[` + entry + `,` + entry + `],"total_pairs_evaluated":1}`,
		"object for a list":      `{"correlations":{},"total_pairs_evaluated":0}`,
		"null entry":             wrap(entry, `null`),
		"unknown feature":        changed(`"tss"`, `"free text"`),
		"pair not computed":      changed(`"feature_a":"hrv_rmssd","feature_b":"tss"`, `"feature_a":"tss","feature_b":"hrv_rmssd"`),
		"negative offset":        changed(`"lag_days":1`, `"lag_days":-1`),
		"offset too long":        changed(`"lag_days":1`, `"lag_days":8`),
		"fractional offset":      changed(`"lag_days":1`, `"lag_days":1.5`),
		"coefficient above one":  changed(`0.5`, `1.001`),
		"coefficient as text":    changed(`0.5`, `"0.5"`),
		"too few samples":        changed(`"n":20`, `"n":9`),
		"missing samples":        changed(`,"n":20`, ``),
	} {
		if got, ok := ReadStoredCorrelations([]byte(data)); ok || got != nil {
			t.Errorf("%s: %v, %v", name, got, ok)
		}
	}
}

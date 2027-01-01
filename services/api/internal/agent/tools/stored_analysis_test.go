package tools

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

const syntheticClusters = `[
	{"id":0,"label_key":"endurance","label":"Freitext","count":12,"center":{"duration_h":3.1},"activity_ids":["a-secret"]},
	{"id":1,"label_key":"mixed","label":"Freitext","count":3,"center":{},"activity_ids":[]}
]`

// A label the writer adds must be known here, or every stored grouping that
// uses it reads as unreadable.
func TestStoredClusterLabelsMatchTheWriter(t *testing.T) {
	source, err := os.ReadFile("../../../../ml/analytics/clustering.py")
	if err != nil {
		t.Fatal(err)
	}
	_, block, found := strings.Cut(string(source), "\n_LABELS")
	block, _, closed := strings.Cut(block, "\n}")
	if !found || !closed {
		t.Fatal("the label table of the writer has moved")
	}
	var written []string
	for _, match := range regexp.MustCompile(`(?m)^ {4}"(\w+)": \{`).FindAllStringSubmatch(block, -1) {
		written = append(written, match[1])
	}
	slices.Sort(written)
	if known := slices.Sorted(maps.Keys(storedClusterLabels)); !slices.Equal(known, written) {
		t.Errorf("labels here %v, written %v", known, written)
	}
}

func TestDescribeStoredAnalysisStates(t *testing.T) {
	asOf := time.Date(2026, 4, 10, 12, 0, 0, 123456000, time.UTC)
	at := func(d time.Duration) *time.Time {
		// An offset in the stored time must not change the reported instant.
		v := asOf.Add(d).In(time.FixedZone("local", 2*60*60))
		return &v
	}
	for _, tc := range []struct {
		name              string
		data              string
		computed, expires *time.Time
		state             string
		entries           int
	}{
		{"missing", "", nil, nil, "missing", -1},
		{"without expiry", syntheticClusters, at(-time.Hour), nil, "no_expiry", 2},
		{"not expired", syntheticClusters, at(-time.Hour), at(time.Second), "not_expired", 2},
		{"expiry is now", syntheticClusters, at(-time.Hour), at(0), "not_expired", 2},
		{"expired", syntheticClusters, at(-time.Hour), at(-time.Second), "expired", 2},
		{"expiry before computation", syntheticClusters, at(-time.Hour), at(-2 * time.Hour), "inconsistent_times", 2},
		{"computed in the future", syntheticClusters, at(time.Second), nil, "unreadable", -1},
		{"empty", `[]`, at(-time.Hour), nil, "no_expiry", 0},
		{"null", `null`, at(-time.Hour), nil, "unreadable", -1},
		{"object", `{"clusters":[]}`, at(-time.Hour), nil, "unreadable", -1},
		{"unknown label", `[{"id":0,"label_key":"Freitext","count":1}]`, at(-time.Hour), nil, "unreadable", -1},
		{"label without key", `[{"id":0,"label":"mixed","count":1}]`, at(-time.Hour), nil, "unreadable", -1},
		{"negative id", `[{"id":-1,"label_key":"mixed","count":1}]`, at(-time.Hour), nil, "unreadable", -1},
		{"no id", `[{"label_key":"mixed","count":1}]`, at(-time.Hour), nil, "unreadable", -1},
		{"repeated id", `[{"id":1,"label_key":"mixed","count":1},{"id":1,"label_key":"race","count":1}]`, at(-time.Hour), nil, "unreadable", -1},
		{"empty group", `[{"id":0,"label_key":"mixed","count":0}]`, at(-time.Hour), nil, "unreadable", -1},
		{"fraction", `[{"id":0,"label_key":"mixed","count":1.5}]`, at(-time.Hour), nil, "unreadable", -1},
		{"text count", `[{"id":0,"label_key":"mixed","count":"4"}]`, at(-time.Hour), nil, "unreadable", -1},
		{"one bad element", `[{"id":0,"label_key":"mixed","count":1},7]`, at(-time.Hour), nil, "unreadable", -1},
	} {
		row := storedAnalysisRow{Data: []byte(tc.data), ComputedAt: tc.computed, ExpiresAt: tc.expires}
		got := describeStoredAnalysis("clustering", row, asOf)
		if got["state"] != tc.state || got["analysis"] != "clustering" || got["version"] != agent.StoredAnalysisVersion {
			t.Errorf("%s: %v", tc.name, got)
		}
		if got["as_of"] != "2026-04-10T12:00:00.123456Z" {
			t.Errorf("%s: as_of = %v", tc.name, got["as_of"])
		}
		groups, ok := got["groups"].([]any)
		if tc.entries < 0 {
			if ok || got["total"] != nil {
				t.Errorf("%s released values: %v", tc.name, got)
			}
		} else if !ok || len(groups) != tc.entries || got["total"] != tc.entries {
			t.Errorf("%s: %v", tc.name, got)
		}
		if raw, _ := json.Marshal(got); strings.Contains(string(raw), "Freitext") || strings.Contains(string(raw), "a-secret") || strings.Contains(string(raw), "duration_h") {
			t.Errorf("%s leaks stored fields: %s", tc.name, raw)
		}
	}

	row := storedAnalysisRow{Data: []byte(syntheticClusters), ComputedAt: at(-time.Hour), ExpiresAt: at(time.Hour)}
	got, _ := json.Marshal(describeStoredAnalysis("clustering", row, asOf))
	want := `{"analysis":"clustering","as_of":"2026-04-10T12:00:00.123456Z","computed_at":"2026-04-10T11:00:00.123456Z","expires_at":"2026-04-10T13:00:00.123456Z",` +
		`"groups":[{"count":12,"id":0,"label":"endurance"},{"count":3,"id":1,"label":"mixed"}],"state":"not_expired","total":2,"version":2}`
	if string(got) != want {
		t.Errorf("result = %s", got)
	}
}

func TestDescribeStoredCorrelations(t *testing.T) {
	asOf := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	computed := asOf.Add(-time.Hour)
	entry := func(lag string) string {
		return `{"feature_a":"hrv_rmssd","feature_b":"tss","lag_days":` + lag + `,"r_pearson":-0.25,"r_spearman":0.9,"n":30,"interpretation":"Freitext"}`
	}
	var entries []string
	for _, lag := range []string{"7", "0", "1", "2", "3", "4", "5"} {
		entries = append(entries, entry(lag))
	}
	data := `{"correlations":[` + strings.Join(entries, ",") + `],"total_pairs_evaluated":32}`
	got := describeStoredAnalysis("correlations", storedAnalysisRow{Data: []byte(data), ComputedAt: &computed}, asOf)
	pairs := got["pairs"].([]any)
	if got["total"] != 7 || len(pairs) != storedAnalysisLimit || got["state"] != "no_expiry" {
		t.Fatalf("result = %v", got)
	}
	// The first five in stored order, with the direction of the offset named.
	first, _ := json.Marshal(pairs[0])
	if string(first) != `{"b_days_after_a":7,"feature_a":"hrv_rmssd","feature_b":"tss","n":30,"pearson_r":-0.25}` {
		t.Errorf("first pair = %s", first)
	}
	bad := describeStoredAnalysis("correlations", storedAnalysisRow{Data: []byte(`{"correlations":[` + entry("9") + `],"total_pairs_evaluated":1}`), ComputedAt: &computed}, asOf)
	if bad["state"] != "unreadable" || bad["pairs"] != nil || bad["total"] != nil {
		t.Errorf("bad form = %v", bad)
	}
}

func TestGetAnalyticsReadsStoredResultsOfTheAccount(t *testing.T) {
	seed, owner := executionEnvelopeTestDB(t)
	_, other := executionEnvelopeTestDB(t)
	_, empty := executionEnvelopeTestDB(t)
	store := func(user, key, data string, expires any) {
		t.Helper()
		if _, err := seed.Pool.Exec(t.Context(), `
			INSERT INTO analytics_cache (user_id, cache_key, computed_at, expires_at, data)
			VALUES ($1::uuid, $2, NOW() - interval '2 hours', $3, $4::jsonb)`, user, key, expires, data); err != nil {
			t.Fatal(err)
		}
	}
	correlations := func(n string) string {
		return `{"correlations":[{"feature_a":"hrv_rmssd","feature_b":"tss","lag_days":1,"r_pearson":0.5,"n":` + n + `}],"total_pairs_evaluated":1}`
	}
	store(owner, "clusters", `[{"id":0,"label_key":"race","count":41}]`, time.Now().UTC().Add(-time.Hour))
	store(other, "clusters", `[{"id":0,"label_key":"mixed","count":77}]`, nil)
	store(owner, "correlations", correlations("41"), nil)
	store(other, "correlations", correlations("77"), nil)
	store(owner, "readiness", `{"score":81}`, nil)
	store(other, "readiness", `{"score":12}`, nil)
	store(owner, "anomalies", `{"anomalies":[{"date":"2026-01-01"}]}`, nil)
	// A similar name is not the stored analysis.
	store(empty, "clustering", `[{"id":0,"label_key":"race","count":1}]`, nil)
	store(empty, "correlations_v2", correlations("41"), nil)

	db := singleToolDB(t)
	deps := actionDeps(t, db, owner)
	reg := NewRegistry()
	RegisterHealthTools(reg)
	read := func(user, analysis string, scopes ...agent.ReadScope) (string, error) {
		t.Helper()
		settings := defaultSettings()
		if scopes != nil {
			settings.ReadScopes = scopes
		}
		deps.Access = accessWith(settings)
		outcome, err := NewGateway(reg, deps).Read(dbaccount.Authenticated(t.Context(), user, true, false), ReadRequest{
			Access: agent.Assistant(),
			UserID: user, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), ToolName: "get_analytics",
			Args: json.RawMessage(`{"analysis":"` + analysis + `"}`),
		})
		raw, marshalErr := json.Marshal(outcome.Result.Result)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return string(raw), err
	}
	contains := func(user, analysis string, parts ...string) {
		t.Helper()
		got, err := read(user, analysis)
		if err != nil {
			t.Fatalf("%s: %v", analysis, err)
		}
		for _, part := range parts {
			if !strings.Contains(got, part) {
				t.Errorf("%s: %s lacks %s", analysis, got, part)
			}
		}
	}
	contains(owner, "clustering", `"count":41`, `"label":"race"`, `"state":"expired"`, `"total":1`)
	contains(other, "clustering", `"count":77`, `"state":"no_expiry"`)
	contains(owner, "correlations", `"n":41`, `"b_days_after_a":1`)
	contains(other, "correlations", `"n":77`)
	contains(owner, "readiness", `"data":{"score":81}`)
	contains(empty, "clustering", `"state":"missing"`)
	contains(empty, "correlations", `"state":"missing"`)

	// Health off: clusters stay readable, the health analyses do not.
	if got, err := read(owner, "clustering", agent.ScopeActivities); err != nil || !strings.Contains(got, `"count":41`) {
		t.Errorf("clusters without health: %s %v", got, err)
	}
	for _, analysis := range []string{"correlations", "readiness"} {
		got, err := read(owner, analysis, agent.ScopeActivities)
		var denied *agent.AccessDeniedError
		if !errors.As(err, &denied) || got != "null" {
			t.Errorf("%s without health: %s %v", analysis, got, err)
		}
	}
	for _, analysis := range []string{"anomaly", "dfa_alpha1", "route_similarity"} {
		if got, err := read(owner, analysis); err == nil || got != "null" {
			t.Errorf("%s is still served: %s %v", analysis, got, err)
		}
	}

	cancelled, cancel := context.WithCancel(dbaccount.As(t.Context(), owner))
	cancel()
	if got, err := getStoredAnalysis(cancelled, db.ReadonlyPool, owner, "clustering", "clusters"); err == nil || got != nil {
		t.Errorf("a failed read returned %v, %v", got, err)
	}

	var changed int
	if err := seed.Pool.QueryRow(t.Context(), `SELECT count(*) FROM analytics_cache
		WHERE user_id = $1::uuid AND computed_at > NOW() - interval '1 hour'`, owner).Scan(&changed); err != nil || changed != 0 {
		t.Errorf("reading changed %d stored results: %v", changed, err)
	}
}

package agent

import (
	"encoding/json"
	"maps"
)

// StoredAnalysisVersion marks the result form of get_analytics in which
// stored clusters and correlations carry their state.
const StoredAnalysisVersion = 2

// storedAnalysisRows returns the list of a stored analysis and its key.
func storedAnalysisRows(data map[string]any) (string, []any) {
	for _, key := range []string{"groups", "pairs"} {
		if rows, ok := data[key].([]any); ok {
			return key, rows
		}
	}
	return "", nil
}

// markStoredList marks a result that carries only part of the stored
// list.
func (p *toolProjection) markStoredList(data map[string]any) {
	_, rows := storedAnalysisRows(data)
	p.DetailsLimited = p.DetailsLimited || resultCount(data["total"]) > len(rows)
}

// fitStoredAnalysis keeps the state of a stored analysis with its values:
// first the explanation and then entries go, then all but kind, state and
// computation time, and finally that time.
func fitStoredAnalysis(data map[string]any, try func(any) bool) bool {
	page := maps.Clone(data)
	delete(page, "note")
	if try(page) {
		return true
	}
	key, rows := storedAnalysisRows(data)
	if fitPrefix(len(rows), 1, func(n int) bool {
		page[key] = rows[:n]
		return try(page)
	}) {
		return true
	}
	short := pickFields(data, "analysis", "version", "state", "computed_at")
	// Without its count an empty result would read like a cut one.
	// The decoded zero may remain after an earlier fit removed the list.
	if len(rows) == 0 && (rows != nil || data["total"] == json.Number("0")) {
		short["total"] = data["total"]
	}
	if try(short) {
		return true
	}
	delete(short, "computed_at")
	return try(short)
}

// currentResultForm reports whether a stored result still has a form that may
// be replayed. Clusters and correlations stored without their state are left
// out, and so is maintenance stored when its dates did not say whether they
// are estimates. A call without data stays, such as one that failed or did not
// run, so that it does not take the other results of its step with it. Readiness
// results keep their form and are not covered by this.
func currentResultForm(call HistoryToolCall, p toolProjection) bool {
	data, hasData := p.Data.(map[string]any)
	switch {
	case call.Tool == maintenanceTool:
		if !call.Structured || !json.Valid([]byte(call.Result)) {
			return false
		}
		// Too little space can leave only the outcome.
		return !hasData && (p.failed() || p.Data == nil) || resultCount(data["version"]) == MaintenanceVersion
	case call.Tool != "get_analytics" || call.Structured && p.failed():
		return true
	}
	var args struct {
		Analysis string `json:"analysis"`
	}
	if json.Unmarshal(call.Args, &args) != nil {
		return false
	}
	if args.Analysis == "readiness" {
		return true
	}
	return call.Structured && resultCount(data["version"]) == StoredAnalysisVersion
}

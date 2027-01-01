package agent

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	OutcomeSucceeded  = "succeeded"
	OutcomeFailed     = "failed"
	OutcomeBlocked    = "blocked"
	OutcomeDeclined   = "declined"
	OutcomeSkipped    = "not_executed"
	OutcomeUnknown    = "unknown"
	SourceLive        = "live"
	SourcePriorAction = "prior_action"
	SourceReplay      = "replay"
)

// ResultStatus is produced by the executor. Tool data (including SQL column
// names) always lives below data and cannot supply these fields.
type ResultStatus struct {
	Outcome        string `json:"outcome,omitempty"`
	Coverage       string `json:"coverage,omitempty"`
	Source         string `json:"source,omitempty"`
	DetailsLimited bool   `json:"details_limited,omitempty"`
	ReasonCode     string `json:"reason_code,omitempty"`
	PreviewOnly    bool   `json:"preview_only,omitempty"`
}

type toolProjection struct {
	ResultStatus
	PriorAction bool `json:"prior_action,omitempty"`
	Data        any  `json:"data,omitempty"`
}

func decodeResult(raw string) any {
	if !json.Valid([]byte(raw)) {
		return raw
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return raw
	}
	if v == nil {
		return json.RawMessage("null")
	}
	return v
}

func marshalReplay(value any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func resultCount(value any) int {
	switch n := value.(type) {
	case int64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func newProjection(tool, raw string, status ResultStatus) toolProjection {
	if status.Outcome == "" {
		status.Outcome = OutcomeUnknown
	}
	if status.Source == "" {
		status.Source = SourceLive
	}
	if status.Coverage == "" {
		status.Coverage = "unknown"
	}
	p := toolProjection{ResultStatus: status, Data: decodeResult(raw)}
	data, ok := p.Data.(map[string]any)
	if !ok || p.Outcome != OutcomeSucceeded {
		return p
	}
	switch tool {
	case "list_automation_rules", "list_tags":
		if _, ok := data["entries"].([]any); ok && data["total"] != nil {
			p.Coverage = "complete"
			p.DetailsLimited = p.DetailsLimited || data["details_limited"] == true
			delete(data, "details_limited")
		}
	case "get_activity_tags":
		p.DetailsLimited = p.DetailsLimited || data["next_offset"] != nil || resultCount(data["offset"]) > 0
	case "query_gear_maintenance":
		if data["summary"] != nil && data["filters"] != nil && data["as_of"] != nil {
			p.Coverage = "complete"
			delete(data, "alerts") // These duplicate the ordered interval details.
			components, _ := data["components"].([]any)
			p.DetailsLimited = p.DetailsLimited || data["next_offset"] != nil || resultCount(data["offset"]) > 0 || resultCount(data["interval_offset"]) > 0
			for _, item := range components {
				c, _ := item.(map[string]any)
				p.DetailsLimited = p.DetailsLimited || c["next_interval_offset"] != nil
			}
		}
	case "dry_run_rule":
		p.describeRuleSample(data)
	case "preview_activity_selection":
		if data["count"] != nil && data["executable"] != nil {
			p.Coverage = "complete" // Every match is counted.
			p.DetailsLimited = p.DetailsLimited || data["truncated"] == true
		}
	case "get_gear_documents":
		p.Coverage = "complete" // Every linked document was read.
	case weatherTool:
		p.describeWeather(data)
	case "run_sql":
		p.DetailsLimited = p.DetailsLimited || data["has_more"] == true
	case "get_analytics":
		p.markStoredList(data)
	}
	return p
}

func (p *toolProjection) describeRuleSample(data map[string]any) {
	if data["check"] == "conditions_only" || data["check"] == RuleEffectsCheck {
		p.Coverage = "unknown"
		if data["reason"] == nil && data["scan_capped"] == false && resultCount(data["skipped"]) == 0 && resultCount(data["invalid"]) == 0 {
			p.Coverage = "complete"
		}
		switch data["reason"] {
		case "invalid_reference", "legacy_time_of_day", "source_unavailable", "not_manual":
			p.ReasonCode = data["reason"].(string)
		}
		p.DetailsLimited = p.DetailsLimited || data["truncated"] == true || resultCount(data["offset"]) > 0 || data["details_limited"] == true
		delete(data, "details_limited")
	}
}

// fit never mutates the source. A later fit starts from the previous
// projection, so no previously discarded data can reappear.
func (p toolProjection) fitBudget(tool string, budget int) toolProjection {
	fits := func() bool { return utf8.RuneCountInString(marshalReplay(p)) <= budget }
	if fits() {
		return p
	}
	p.DetailsLimited = true
	original := p.Data
	try := func(v any) bool { p.Data = v; return fits() }
	if !fitToolResult(tool, p.ResultStatus, original, try) {
		p.Coverage = "unknown"
		p.Data = nil
	}
	return p
}

func fitToolResult(tool string, status ResultStatus, original any, try func(any) bool) bool {
	obj, _ := original.(map[string]any)
	if obj["latest_match_date"] != nil || obj["no_match_in_any_period"] != nil {
		// That a period is empty matters more than the hint at another one.
		obj = maps.Clone(obj)
		delete(obj, "latest_match_date")
		delete(obj, "no_match_in_any_period")
		if try(obj) {
			return true
		}
		original = obj
	}
	if fits, handled := fitRouteResult(tool, status, obj, try); handled {
		return fits
	}
	switch {
	case tool == "dry_run_rule" && status.Outcome == OutcomeSucceeded:
		return fitRuleSample(obj, try)
	case tool == "preview_activity_selection" && status.Outcome == OutcomeSucceeded && obj["executable"] != nil:
		return fitSelectionPreview(withoutTimeNumbers(obj, "sample_activities"), try)
	case tool == "get_analytics" && resultCount(obj["version"]) == StoredAnalysisVersion:
		return fitStoredAnalysis(obj, try)
	case (tool == "list_automation_rules" || tool == "list_tags") && status.Outcome == OutcomeSucceeded:
		return fitResultPage(obj, "entries", try)
	case tool == "record_health_metric" && status.Outcome == OutcomeSucceeded:
		return fitHealthResult(obj, try) || fitGeneric(tool, original, try)
	case (tool == "tag_activity" || tool == "bulk_tag_activities") && status.Outcome == OutcomeSucceeded:
		return fitTagAssignment(tool, obj, try)
	case tool == "query_gear_maintenance" && status.Coverage == "complete":
		return fitMaintenance(obj, try)
	case tool == "run_sql" && obj["rows"] != nil:
		return fitCountedRows(obj, "rows", "visible_count", 0, try)
	case tool == "get_activity_tags" && obj["tags"] != nil:
		return fitResultPage(obj, "tags", try)
	case tool == "get_gear_documents" && obj["basis"] != nil:
		return fitGearDocuments(obj, try)
	case tool == weatherTool && obj != nil:
		return fitWeather(obj, try)
	case tool == "aggregate_stats" && obj["results"] != nil:
		return fitMetricResults(obj, try)
	case tool == "query_records" && obj["records"] != nil:
		obj = withoutTimeNumbers(obj, "records")
		return try(obj) || fitCountedRows(obj, "records", "count", 1, try)
	case tool == "query_activities" && obj["activities"] != nil:
		obj = withoutTimeNumbers(obj, "activities")
		return try(obj) || fitGeneric(tool, obj, try)
	default:
		return fitGeneric(tool, original, try)
	}
}

// A prior action wraps the original result with its completion time.
func fitHealthResult(obj map[string]any, try func(any) bool) bool {
	reading := obj
	nested, prior := obj["result"].(map[string]any)
	if prior {
		reading = nested
	}
	counts, ok := reading["is_day_value"].(bool)
	if !ok {
		return false
	}
	fit := func(data map[string]any) bool {
		if prior {
			return try(map[string]any{"result": data})
		}
		return try(data)
	}
	compact := maps.Clone(reading)
	delete(compact, "note")
	return fit(compact) || fit(map[string]any{"is_day_value": counts, "status": reading["status"]})
}

// A prior action wraps the saved result and timestamp. Source already
// identifies it, so spend the limited space on the actual change instead.
func fitTagAssignment(tool string, obj map[string]any, try func(any) bool) bool {
	if saved, ok := obj["result"].(map[string]any); ok {
		obj = saved
	}
	if obj["affected"] == nil {
		return fitGeneric(tool, obj, try)
	}
	summary := pickFields(obj, "affected", "unchanged", "mode")
	ids, _ := obj["affected_ids"].([]any)
	if resultCount(obj["affected"]) == 0 {
		summary["affected_ids"] = []any{}
		if obj["status"] == "recording_already_set" {
			summary["status"] = obj["status"]
			if try(summary) {
				return true
			}
			delete(summary, "status")
		}
		return try(summary)
	}
	if fitPrefix(len(ids), 1, func(n int) bool {
		summary["affected_ids"] = ids[:n]
		return try(summary)
	}) {
		return true
	}
	delete(summary, "affected_ids")
	return try(summary)
}

// The reference to a selection stays with its size, limits and criteria. Only
// whole examples are left out, and their number always matches those shown.
func fitSelectionPreview(obj map[string]any, try func(any) bool) bool {
	samples, _ := obj["sample_activities"].([]any)
	page := maps.Clone(obj)
	fit := func(n int) bool {
		page["sample_activities"], page["sample_count"] = samples[:n], n
		page["truncated"] = resultCount(obj["count"]) > n
		if n == 0 {
			delete(page, "sample_activities")
		}
		return try(page)
	}
	if fitPrefix(len(samples), 0, fit) {
		return true
	}
	// The reference counts more than the advice on using it.
	delete(page, "note")
	return fit(0)
}

// Keep each tag or catalog entry intact. Only advance past visible rows.
func fitResultPage(data map[string]any, key string, try func(any) bool) bool {
	rows, _ := data[key].([]any)
	page := maps.Clone(data)
	offset, total := resultCount(data["offset"]), resultCount(data["total"])
	return fitPrefix(len(rows), 1, func(n int) bool {
		page[key], page["count"] = rows[:n], n
		if offset < total-n {
			page["next_offset"] = offset + n
		}
		return try(page)
	})
}

func fitCountedRows(obj map[string]any, key, count string, minimum int, try func(any) bool) bool {
	rows, _ := obj[key].([]any)
	page := maps.Clone(obj)
	return fitPrefix(len(rows), minimum, func(n int) bool {
		page[key] = rows[:n]
		page[count] = n
		return try(page)
	})
}

// fitMetricResults shortens all metrics to the same periods, because each list
// can have an order of its own. If one period of every metric is too much, it
// names the metrics it leaves out.
func fitMetricResults(obj map[string]any, try func(any) bool) bool {
	results, _ := obj["results"].([]any)
	var periods []string
	for _, item := range results {
		for _, row := range metricRows(item) {
			if period := rowPeriod(row); !slices.Contains(periods, period) {
				periods = append(periods, period)
			}
		}
	}
	page := maps.Clone(obj)
	omitted, _ := obj["omitted_metrics"].([]any)
	for shown := len(results); shown > 0; shown-- {
		if shown < len(results) {
			last, _ := results[shown].(map[string]any)
			omitted = append([]any{last["metric"]}, omitted...)
			page["omitted_metrics"] = omitted
		}
		if fitPrefix(len(periods), min(1, len(periods)), func(n int) bool {
			page["results"] = metricsIn(results[:shown], periods[:n])
			return try(page)
		}) {
			return true
		}
	}
	return false
}

func metricsIn(results []any, periods []string) []any {
	out := make([]any, len(results))
	for i, item := range results {
		metric, _ := item.(map[string]any)
		metric = maps.Clone(metric)
		rows := []any{}
		for _, row := range metricRows(item) {
			if slices.Contains(periods, rowPeriod(row)) {
				rows = append(rows, row)
			}
		}
		metric["data"] = rows
		out[i] = metric
	}
	return out
}

func metricRows(item any) []any {
	metric, _ := item.(map[string]any)
	rows, _ := metric["data"].([]any)
	return rows
}

// rowPeriod is empty in the only row of an answer without groups.
func rowPeriod(row any) string {
	fields, _ := row.(map[string]any)
	period, _ := fields["period"].(string)
	return period
}

// withoutTimeNumbers leaves times as text only, so that a limited list keeps as
// many rows as possible.
func withoutTimeNumbers(obj map[string]any, key string) map[string]any {
	rows, _ := obj[key].([]any)
	short := make([]any, len(rows))
	for i, item := range rows {
		row, ok := item.(map[string]any)
		if !ok {
			return obj
		}
		row = maps.Clone(row)
		for text, number := range map[string]string{"duration": "duration_s", "pace": "pace_s_per_km"} {
			if row[text] != nil {
				delete(row, number)
			}
		}
		short[i] = row
	}
	out := maps.Clone(obj)
	out[key] = short
	return out
}

// fitPrefix tests complete elements only, then installs the longest prefix
// that fits. The lower bound can disallow a misleading empty list.
func fitPrefix(size, minimum int, try func(int) bool) bool {
	best := -1
	for lo, hi := minimum, size; lo <= hi; {
		n := lo + (hi-lo)/2
		if try(n) {
			best = n
			lo = n + 1
		} else {
			hi = n - 1
		}
	}
	return best >= 0 && try(best)
}

// Only omit optional strings at known paths. Arbitrary nested objects may
// contain user-selected columns, and their fields have no such guarantee.
func omitLongText(value any, fields ...string) any {
	row, ok := value.(map[string]any)
	if !ok {
		return value
	}
	out := maps.Clone(row)
	for _, field := range fields {
		if text, ok := row[field].(string); ok && len(text) > 256 && len(out) > 1 {
			delete(out, field)
		}
	}
	return out
}

// The caller cloned the envelope. Keep measurements and their recorded
// companions together, including known zeros, when space is limited.
func fitActivityDetail(data map[string]any, try func(any) bool) bool {
	activity, ok := data["activity"].(map[string]any)
	if !ok {
		return false
	}
	row := maps.Clone(activity)
	data["activity"] = row
	delete(row, "description")
	if try(data) {
		return true
	}
	if section, ok := data["section"].(string); ok {
		data["activity"] = pickFields(row, "id", "local_date", section)
		return try(data)
	}
	maps.DeleteFunc(row, func(_ string, value any) bool {
		return value == nil || value == ""
	})
	if len(row) == 0 {
		return false
	}
	if try(data) {
		return true
	}
	// Drop one optional field at a time, least important first. Core fields
	// and lift pairs stay intact even when none of the extras fit.
	omitOrder := [...]string{
		// The times stay as text.
		"moving_time_s", "duration_s",
		"photo_count", "geo_tag_count", "visited_country_codes",
		"recording_group_id", "parent_id", "is_group_secondary", "is_secondary", "is_fusion_source", "visibility", "excluded_from_stats",
		"weather_condition", "weather_temp_c", "gear_name", "tss", "avg_speed_ms",
		"max_heart_rate", "avg_heart_rate", "avg_power_w",
	}
	for _, key := range omitOrder {
		if _, ok := row[key]; !ok {
			continue
		}
		delete(row, key)
		if len(row) > 0 && try(data) {
			return true
		}
	}
	return false
}

func fitGeneric(tool string, value any, try func(any) bool) bool {
	switch v := value.(type) {
	case []any:
		return fitPrefix(len(v), 1, func(n int) bool { return try(v[:n]) })
	case map[string]any:
		// Keep the surrounding object intact. Dropping every item from a
		// non-empty list would misrepresent a truncated read as an empty one.
		full := maps.Clone(v)
		switch tool {
		case "gear_service_events":
			if events, ok := v["events"].([]any); ok {
				rows := make([]any, len(events))
				for i, event := range events {
					rows[i] = omitLongText(event, "notes", "description")
				}
				full["events"] = rows
			}
		case "get_activity_detail":
			return fitActivityDetail(full, try)
		}
		largest := 0
		for k, child := range full {
			if list, ok := child.([]any); ok {
				largest = max(largest, len(list))
			}
			if s, ok := child.(string); ok && len(s) > 256 {
				switch k {
				case "text", "description", "notes", "comment":
					delete(full, k)
				}
			}
		}
		if len(full) == 0 {
			return false
		}
		if try(full) {
			return true
		}
		// Each prefix must start from the full list with optional text removed.
		out := maps.Clone(full)
		return fitPrefix(largest, 1, func(n int) bool {
			for k, child := range full {
				if list, ok := child.([]any); ok {
					out[k] = list[:min(n, len(list))]
				}
			}
			return try(out)
		})
	}
	return false
}

func pickFields(obj map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, key := range keys {
		if v, ok := obj[key]; ok {
			out[key] = v
		}
	}
	return out
}

// Keep each summary inseparable from its target and timestamp. Advance a
// cursor only over a visible prefix, even after several reductions.
func fitMaintenance(data map[string]any, try func(any) bool) bool {
	base := pickFields(data, "summary", "filters", "as_of", "offset", "interval_offset")
	summary, _ := data["summary"].(map[string]any)
	components, _ := data["components"].([]any)
	offset := resultCount(data["offset"])
	intervalOffset := resultCount(data["interval_offset"])
	page := func(items []any) map[string]any {
		out := maps.Clone(base)
		out["components"] = items
		out["count"] = len(items)
		if len(items) > 0 && offset+len(items) < resultCount(summary["components_total"]) {
			out["next_offset"] = offset + len(items)
		}
		return out
	}
	// Prefer urgent intervals to optional names, ratios and usage fields.
	var visible []any
	for _, item := range components {
		c, _ := item.(map[string]any)
		intervals, _ := c["intervals"].([]any)
		var best map[string]any
		kept := -1
		for _, names := range []bool{true, false} {
			compact := pickFields(c, "component_id", "gear_id", "interval_count")
			if names {
				compact = pickFields(c, "component_id", "component_name", "gear_id", "gear_name", "interval_count")
			}
			rows := make([]any, 0, len(intervals))
			for _, raw := range intervals {
				interval, _ := raw.(map[string]any)
				row := pickFields(interval, "interval_id", "metric_key", "unit", "threshold_value", "current_value", "due_status", "reported_status")
				if names && interval["interval_name"] != nil {
					row["interval_name"] = interval["interval_name"]
				}
				rows = append(rows, row)
			}
			for n := len(rows); n > kept; n-- {
				if n == 0 && len(rows) > 0 {
					break
				}
				compact["intervals"] = rows[:n]
				if n > 0 && intervalOffset+n < resultCount(c["interval_count"]) {
					compact["next_interval_offset"] = intervalOffset + n
				} else {
					delete(compact, "next_interval_offset")
				}
				if try(page(append(visible, compact))) {
					best = compact
					kept = n
					break
				}
			}
			if kept == len(rows) {
				break
			}
		}
		if best == nil {
			break
		}
		visible = append(visible, best)
		if kept < len(intervals) {
			break
		}
	}
	if len(visible) > 0 {
		return try(page(visible))
	}
	if len(components) == 0 && data["components"] != nil && try(page([]any{})) {
		return true
	}
	return try(base)
}

// Counts and totals cover every document, so details and rows are left out
// first. The totals stay together: one of several would read as the only one.
// A currency count without sums says that they were left out.
func fitGearDocuments(data map[string]any, try func(any) bool) bool {
	page := maps.Clone(data)
	if rows, ok := data["documents"].([]any); ok {
		page["visible_count"] = len(rows)
		for _, field := range []string{"extracted_data", "original_filename"} {
			short := make([]any, len(rows))
			for i, item := range rows {
				row, _ := item.(map[string]any)
				row = maps.Clone(row)
				delete(row, field)
				short[i] = row
			}
			rows = short
			page["documents"] = rows
			if try(page) {
				return true
			}
		}
		if fitPrefix(len(rows), 1, func(n int) bool {
			page["documents"], page["visible_count"] = rows[:n], n
			return try(page)
		}) {
			return true
		}
		delete(page, "documents")
		page["visible_count"] = 0
	}
	if try(page) {
		return true
	}
	for _, key := range []string{"total_cost", "total_cost_currency", "total_cost_by_currency"} {
		delete(page, key)
	}
	return try(page) || try(pickFields(data, "count", "missing", "unknown", "basis", "text", "currencies"))
}

// RuleSamplePage describes only the examples that fit this projection.
// A page without examples cannot advance, even if matches remain.
func RuleSamplePage(page map[string]any, offset, visible, total int) {
	page["offset"] = offset
	page["truncated"] = offset < total-visible
	delete(page, "next_offset")
	if visible > 0 && offset < total-visible {
		page["next_offset"] = offset + visible
	}
}

func fitRuleSample(data map[string]any, try func(any) bool) bool {
	rows, ok := data["examples"].([]any)
	if !ok {
		return false
	}
	page := maps.Clone(data)
	offset, total := resultCount(data["offset"]), resultCount(data["total_matched"])
	if data["check"] == RuleEffectsCheck {
		// Its examples are the activities with reported effects.
		total = resultCount(data["total_matches"])
	}
	// At most ten examples. The last next_offset can disappear, so test
	// actual sizes instead of assuming they increase monotonically.
	for n := max(len(rows)-1, 0); n >= 0; n-- {
		page["examples"] = rows[:n]
		RuleSamplePage(page, offset, n, total)
		if n == 0 {
			delete(page, "examples")
		}
		if try(page) {
			return true
		}
	}
	return false
}

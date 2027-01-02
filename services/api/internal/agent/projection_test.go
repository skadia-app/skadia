package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func sampleMaintenance() toolProjection {
	id := "10000000-0000-4000-8000-000000000001"
	intervals := []any{
		map[string]any{"interval_id": "20000000-0000-4000-8000-000000000001", "interval_name": "Check", "metric_key": "moving_time_s", "unit": "s", "threshold_value": 21600, "current_value": 28800, "due_status": "overdue", "last_service_at": nil},
		map[string]any{"interval_id": "30000000-0000-4000-8000-000000000001", "interval_name": "Oil", "metric_key": "distance_m", "unit": "m", "threshold_value": 800000, "current_value": 920000, "due_status": "overdue", "last_service_at": nil},
	}
	data := map[string]any{"version": MaintenanceVersion, "as_of": "2026-01-01T00:00:00Z", "filters": map[string]any{"gear_id": id},
		"summary": map[string]any{"gear_matches": 1, "components_total": 73, "intervals_total": 2, "overdue": 2, "due_soon": 0, "ok": 0, "unknown": 0},
		"count":   1, "next_offset": 1, "alerts": intervals,
		"components": []any{map[string]any{"component_id": "40000000-0000-4000-8000-000000000001", "component_name": "A", "gear_id": id, "gear_name": "Bike", "interval_count": 2, "intervals": intervals, "notes": strings.Repeat("ä\n", 1000)}}}
	return newProjection("query_gear_maintenance", marshalReplay(data), ResultStatus{Outcome: OutcomeSucceeded})
}

func TestMaintenanceProjectionBudgets(t *testing.T) {
	p := sampleMaintenance()
	for _, budget := range []int{10000, 4096, 3000, 2400, 1000, 500, 400, 200} {
		p = p.fitBudget("query_gear_maintenance", budget)
		raw := marshalReplay(p)
		if !json.Valid([]byte(raw)) || utf8.RuneCountInString(raw) > budget || strings.Contains(raw, "alerts") {
			t.Fatalf("budget %d: %s", budget, raw)
		}
		if budget >= 400 && (!strings.Contains(raw, "gear_id") || !strings.Contains(raw, "components_total") || p.Coverage != "complete") {
			t.Fatalf("lost target at %d: %s", budget, raw)
		}
		if budget >= 1000 && (strings.Count(raw, "interval_id") != 2 || !strings.Contains(raw, "next_offset")) {
			t.Fatalf("lost intervals at %d: %s", budget, raw)
		}
		if budget < 400 && (p.Data != nil || p.Coverage != "unknown" || !p.DetailsLimited) {
			t.Fatalf("missing marker: %s", raw)
		}
	}
}

// A due date is shown with its marks or not at all, however often a result is
// shortened.
func TestMaintenanceProjectionKeepsDatesMarked(t *testing.T) {
	p := sampleMaintenance()
	c := p.Data.(map[string]any)["components"].([]any)[0].(map[string]any)
	due := map[string]any{"next_due_at": "2026-03-01", "next_due_estimated": true, "next_due_window": map[string]any{"from": "2026-03-01", "through": "2026-03-20"},
		"fixed_due_at": "2026-06-01", "estimate_missing_days": 1, "estimate_missing_uses": 2}
	CopyMaintenanceDue(c, due)
	for _, item := range c["intervals"].([]any) {
		CopyMaintenanceDue(item.(map[string]any), due)
	}
	seen := map[int]bool{}
	for _, budget := range []int{10000, 4096, 1500, 1200, 1000, 800, 500, 400} {
		p = p.fitBudget(maintenanceTool, budget)
		raw := marshalReplay(p)
		dates := strings.Count(raw, `"next_due_at"`)
		seen[dates] = true
		for key := range due {
			if strings.Count(raw, `"`+key+`"`) != dates {
				t.Errorf("%d: %s without its date: %s", budget, key, raw)
			}
		}
		if p.Data != nil && resultCount(p.Data.(map[string]any)["version"]) != MaintenanceVersion {
			t.Errorf("%d: form is lost: %s", budget, raw)
		}
	}
	if !seen[3] || !seen[2] || !seen[0] {
		t.Errorf("budgets miss a step: %v", seen)
	}
}

func TestProjectionPreservesBoundaries(t *testing.T) {
	for _, input := range []string{`[12345678901234567890123,"a","b"]`, `12345678901234567890123`, `false`, `null`, `"text"`, "unquoted text", strings.Repeat("晴\\\"", 2000), `{"data":false,"outcome":"succeeded"}`} {
		p := newProjection("other", input, ResultStatus{Outcome: OutcomeFailed}).fitBudget("other", 400)
		raw := marshalReplay(p)
		if !json.Valid([]byte(raw)) || utf8.RuneCountInString(raw) > 400 || p.Outcome != OutcomeFailed {
			t.Fatal(raw)
		}
		if len(input) < 100 && !strings.Contains(raw, input) {
			t.Fatal(raw)
		}
	}
}

func TestSQLProjectionKeepsRowCount(t *testing.T) {
	for _, empty := range []bool{false, true} {
		rows := []any{}
		if !empty {
			rows = append(rows, map[string]any{"id": strings.Repeat("晴", 600), "status": "failed"})
		}
		p := newProjection("run_sql", marshalReplay(map[string]any{"rows": rows, "count": len(rows), "has_more": false, "visible_count": len(rows)}), ResultStatus{Outcome: OutcomeSucceeded}).fitBudget("run_sql", 400)
		d := p.Data.(map[string]any)
		if resultCount(d["count"]) != len(rows) || resultCount(d["visible_count"]) != 0 || len(d["rows"].([]any)) != 0 || p.DetailsLimited == empty || p.Outcome != OutcomeSucceeded {
			t.Fatal(marshalReplay(p))
		}
	}
}

// Every later reduction drops whole rows, so an id is complete or absent, and
// the counts tell hidden rows from an empty result.
func TestSQLProjectionKeepsIDsWhole(t *testing.T) {
	const total = 100
	rows, ids := []any{}, map[string]bool{}
	for i := range total {
		id := fmt.Sprintf("10000000-0000-4000-8000-%012d", i)
		ids[id] = true
		rows = append(rows, map[string]any{"id": id, "tags": []any{id, nil}})
	}
	for _, more := range []bool{false, true} {
		p := newProjection("run_sql", marshalReplay(map[string]any{"rows": rows, "count": total, "has_more": more, "visible_count": total}), ResultStatus{Outcome: OutcomeSucceeded})
		if p.DetailsLimited != more {
			t.Fatalf("limited = %t before any reduction, want %t", p.DetailsLimited, more)
		}
		visibleBefore := total
		for _, budget := range []int{4096, 500, 400, 200, 150} {
			p = p.fitBudget("run_sql", budget)
			raw := marshalReplay(p)
			if utf8.RuneCountInString(raw) > budget && p.Data != nil || !p.DetailsLimited {
				t.Fatalf("%d: %s", budget, raw)
			}
			if p.Data == nil {
				if p.Coverage != "unknown" {
					t.Errorf("%d: %s", budget, raw)
				}
				continue
			}
			page := p.Data.(map[string]any)
			visible := page["rows"].([]any)
			if resultCount(page["count"]) != total || page["has_more"] != more || resultCount(page["visible_count"]) != len(visible) || len(visible) > visibleBefore {
				t.Errorf("%d: %s", budget, raw)
			}
			if budget >= 400 && len(visible) == 0 {
				t.Errorf("%d: no row fits: %s", budget, raw)
			}
			visibleBefore = len(visible)
			for _, row := range visible {
				row := row.(map[string]any)
				if id := row["id"].(string); !ids[id] || row["tags"].([]any)[0] != id {
					t.Errorf("%d: damaged row %v", budget, row)
				}
			}
			if len(visible) == 0 && usableSQL(p.Data) {
				t.Errorf("%d: hidden rows count as an empty result: %s", budget, raw)
			}
		}
	}
}

func TestMaintenanceProjectionAdvancesOnlyVisiblePositions(t *testing.T) {
	const tool = "query_gear_maintenance"
	p := sampleMaintenance()
	page := p.Data.(map[string]any)
	page["filters"] = map[string]any{"component_id": "40000000-0000-4000-8000-000000000001"}
	page["summary"].(map[string]any)["components_total"] = 1
	page["interval_offset"] = 5
	delete(page, "next_offset")
	c := page["components"].([]any)[0].(map[string]any)
	c["interval_count"] = 10
	c["next_interval_offset"] = 7
	for _, budget := range []int{1000, 800, 400, 200} {
		p = p.fitBudget(tool, budget)
		d, _ := p.Data.(map[string]any)
		list, _ := d["components"].([]any)
		if d["next_offset"] != nil || len(list) != resultCount(d["count"]) {
			t.Fatal(marshalReplay(p))
		}
		if budget >= 800 {
			if len(list) != 1 {
				t.Fatalf("missing component at %d: %s", budget, marshalReplay(p))
			}
			row := list[0].(map[string]any)
			visible := len(row["intervals"].([]any))
			if visible == 0 || resultCount(row["next_interval_offset"]) != 5+visible || resultCount(d["interval_offset"]) != 5 {
				t.Fatal(marshalReplay(p))
			}
		} else if len(list) != 0 || strings.Contains(marshalReplay(p), "next_interval_offset") {
			t.Fatal(marshalReplay(p))
		}
	}
	if p.fitBudget(tool, 10000).Data != nil {
		t.Fatal("discarded evidence reappeared")
	}
}

// A page of one target gets shorter before its entries lose their dates, so
// that every date can be reached. An overview keeps its urgent entries.
func TestMaintenanceProjectionPagesKeepDates(t *testing.T) {
	sample := func(filters map[string]any) toolProjection {
		p := sampleMaintenance()
		page := p.Data.(map[string]any)
		page["filters"] = filters
		c := page["components"].([]any)[0].(map[string]any)
		interval := c["intervals"].([]any)[0].(map[string]any)
		intervals := make([]any, 20)
		for i := range intervals {
			row := maps.Clone(interval)
			row["next_due_at"], row["next_due_estimated"] = "2026-03-01", false
			intervals[i] = row
		}
		c["intervals"], c["interval_count"] = intervals, 23
		return p
	}
	for _, filters := range []map[string]any{{"gear_id": "a", OwnTasksFilter: true}, {"component_id": "a"}, {"gear_id": "a"}} {
		_, overview := filters["gear_id"]
		overview = overview && filters[OwnTasksFilter] == nil
		for _, budget := range []int{4096, 2000, 1000} {
			raw := marshalReplay(sample(filters).fitBudget(maintenanceTool, budget))
			rows, dates := strings.Count(raw, `"interval_id"`), strings.Count(raw, `"next_due_at"`)
			if rows == 0 || overview != (dates == 0) || !overview && (dates != rows || !strings.Contains(raw, fmt.Sprintf(`"next_interval_offset":%d`, rows))) {
				t.Errorf("%v at %d: %s", filters, budget, raw)
			}
		}
	}
	// A page too short for one entry with its names keeps the date.
	p := sample(map[string]any{"component_id": "a"})
	c := p.Data.(map[string]any)["components"].([]any)[0].(map[string]any)
	c["gear_name"], c["component_name"] = strings.Repeat("g", 200), strings.Repeat("c", 200)
	raw := marshalReplay(p.fitBudget(maintenanceTool, 900))
	if strings.Contains(raw, "component_name") || !strings.Contains(raw, `"next_due_at"`) || strings.Count(raw, `"next_due_at"`) != strings.Count(raw, `"interval_id"`) {
		t.Errorf("long names: %s", raw)
	}
}

// The tasks of the gear itself have no component and page the same way.
func TestMaintenanceProjectionPagesTasksOfTheGear(t *testing.T) {
	p := sampleMaintenance()
	page := p.Data.(map[string]any)
	page["interval_offset"] = 5
	c := page["components"].([]any)[0].(map[string]any)
	delete(c, "component_id")
	delete(c, "component_name")
	c["interval_count"], c["next_interval_offset"] = 10, 7
	for _, budget := range []int{10000, 1000, 700} {
		p = p.fitBudget(maintenanceTool, budget)
		row := p.Data.(map[string]any)["components"].([]any)[0].(map[string]any)
		visible := len(row["intervals"].([]any))
		if visible == 0 || row["gear_id"] == nil || resultCount(row["next_interval_offset"]) != 5+visible {
			t.Errorf("%d: %s", budget, marshalReplay(p))
		}
	}
}

func TestMaintenanceProjectionNeverWidensFilter(t *testing.T) {
	const tool = "query_gear_maintenance"
	p := sampleMaintenance()
	p.Data.(map[string]any)["filters"] = map[string]any{"gear_query": strings.Repeat("晴\n\\", 600)}
	if reduced := p.fitBudget(tool, 1000); reduced.Coverage != "unknown" || reduced.Data != nil || !reduced.DetailsLimited {
		t.Fatal(marshalReplay(reduced))
	}
}

func TestProjectionOmitsLongNestedTextBeforeDroppingEvidence(t *testing.T) {
	long := strings.Repeat("晴\n\\", 1000)
	event := map[string]any{"id": "10000000-0000-4000-8000-000000000001", "performed_at": "2026-01-01", "component_name": "Chain", "component_type": "chain", "description": "Service"}
	activity := map[string]any{"id": "20000000-0000-4000-8000-000000000001", "started_at": "2026-01-01T10:00:00Z", "distance_km": 42.37}
	for _, tc := range []struct {
		tool   string
		record map[string]any
		field  string
		wrap   func(map[string]any) any
	}{
		{"gear_service_events", event, "notes", func(row map[string]any) any {
			return map[string]any{"count": 2, "events": []any{row, map[string]any{"id": "10000000-0000-4000-8000-000000000002", "performed_at": "2025-12-01"}}}
		}},
		{"get_activity_detail", activity, "description", func(row map[string]any) any {
			return map[string]any{"activity": row}
		}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			want := marshalReplay(tc.wrap(tc.record))
			tc.record[tc.field] = long
			raw := marshalReplay(tc.wrap(tc.record))
			p := newProjection(tc.tool, raw, ResultStatus{Outcome: OutcomeSucceeded})
			reduced := p.fitBudget(tc.tool, 1000)
			if !reduced.DetailsLimited || utf8.RuneCountInString(marshalReplay(reduced)) > 1000 || marshalReplay(reduced.Data) != want {
				t.Fatalf("lost evidence: %s", marshalReplay(reduced))
			}
			if marshalReplay(p.Data) != raw {
				t.Fatal("modified original result")
			}
		})
	}
}

func TestProjectionFitsEventPrefixWithoutRestoringLongDescriptions(t *testing.T) {
	const tool = "gear_service_events"
	events := []any{map[string]any{"id": "first", "performed_at": "2026-01-01", "description": strings.Repeat("x", 1200)}}
	for i := range 25 {
		events = append(events, map[string]any{"id": i, "performed_at": "2025-12-01"})
	}
	p := newProjection(tool, marshalReplay(map[string]any{"count": len(events), "events": events}), ResultStatus{Outcome: OutcomeSucceeded})
	for _, budget := range []int{1000, 400} {
		p = p.fitBudget(tool, budget)
		data, _ := p.Data.(map[string]any)
		rows, _ := data["events"].([]any)
		if len(rows) < 2 || len(rows) >= len(events) || marshalReplay(rows[0]) != `{"id":"first","performed_at":"2026-01-01"}` || utf8.RuneCountInString(marshalReplay(p)) > budget {
			t.Fatal(marshalReplay(p))
		}
	}
}

func TestActivityRepeatedProjection(t *testing.T) {
	const tool = "query_records"
	var records []any
	for i := range 20 {
		records = append(records, map[string]any{"title": "Run", "record_unit": "km", "record_value": 150 - i})
	}
	criteria := map[string]any{"sport_type": "running", "days": 30}
	page := func(n int) string {
		return marshalReplay(map[string]any{"criteria": criteria, "records": records[:n], "count": n})
	}
	p := newProjection(tool, page(len(records)), ResultStatus{Outcome: OutcomeSucceeded})
	for _, step := range []struct{ budget, rows int }{{1000, 15}, {500, 6}, {400, 4}, {250, 1}, {200, 0}, {1000, 0}} {
		p = p.fitBudget(tool, step.budget)
		if !p.DetailsLimited || utf8.RuneCountInString(marshalReplay(p)) > step.budget {
			t.Fatal(marshalReplay(p))
		}
		if step.rows == 0 {
			if p.Data != nil || p.Coverage != "unknown" {
				t.Error(marshalReplay(p))
			}
		} else if marshalReplay(p.Data) != page(step.rows) {
			t.Errorf("%d: %s", step.budget, marshalReplay(p))
		}
	}
}

func TestHealthProjectionBudget(t *testing.T) {
	const tool = "record_health_metric"
	const reading = `{"affected_id":"2026-04-04T03:12:34.123456Z","status":"ok","metric_kind":"hrv_rmssd","rmssd_ms":47.5,"is_day_value":false,"note":"Saved as a single reading."}`
	for _, prior := range []bool{false, true} {
		raw, source := reading, SourceLive
		if prior {
			raw, source = `{"completed_at":"2026-04-04T04:12:34Z","result":`+reading+`}`, SourcePriorAction
		}
		p := newProjection(tool, raw, ResultStatus{Outcome: OutcomeSucceeded, Source: source})
		p.PriorAction = prior
		for _, limit := range []int{300, 200, 200} {
			p = p.fitBudget(tool, limit)
			got := marshalReplay(p)
			if utf8.RuneCountInString(got) > limit || !strings.Contains(got, `"is_day_value":false`) || p.Outcome != OutcomeSucceeded || p.Source != source {
				t.Errorf("limit %d: %s", limit, got)
			}
		}
	}
}

func TestRuleSampleProjection(t *testing.T) {
	const name = "dry_run_rule"
	data := map[string]any{"check": "conditions_only", "target": "activity", "changes_checked": false, "rule_id": "draft", "is_active": false, "sample_size": 50, "filter": map[string]string{}, "total_activities": 12, "total_evaluated": 12, "scan_capped": false, "total_matched": 12, "condition_matched": 7, "else_matched": 5, "no_match": 0, "skipped": 0, "invalid": 0}
	rows := []any{}
	for i := range 10 {
		branch, index := "if", 0
		if i%2 == 0 {
			branch, index = "else", 1
		}
		rows = append(rows, map[string]any{"branch_type": branch, "branch_index": index, "title": strings.Repeat("ü", 150), "activity_id": i})
	}
	data["examples"] = rows
	RuleSamplePage(data, 2, len(rows), 12)
	project := func() toolProjection {
		return newProjection(name, marshalReplay(data), ResultStatus{Outcome: OutcomeSucceeded, PreviewOnly: true})
	}
	p := project()
	for _, budget := range []int{2400, 1000, 500, 200} {
		p = p.fitBudget(name, budget)
		if utf8.RuneCountInString(marshalReplay(p)) > budget || !p.DetailsLimited {
			t.Fatal(budget, marshalReplay(p))
		}
		if budget == 200 {
			if p.Data != nil || p.Coverage != "unknown" {
				t.Fatal(p)
			}
			continue
		}
		page, ok := p.Data.(map[string]any)
		if !ok || p.Coverage != "complete" || resultCount(page["total_matched"]) != 12 || resultCount(page["else_matched"]) != 5 || page["changes_checked"] != false {
			t.Fatal(budget, marshalReplay(p))
		}
		visible, _ := page["examples"].([]any)
		if budget >= 1000 && len(visible) == 0 {
			t.Fatal("lost examples")
		}
		if len(visible) > 0 {
			if resultCount(page["next_offset"]) != 2+len(visible) || visible[0].(map[string]any)["branch_type"] != "else" {
				t.Fatal(page)
			}
		} else if page["next_offset"] != nil || page["truncated"] != true {
			t.Fatal(page)
		}
	}
	for _, reason := range []string{"legacy_time_of_day", "invalid_reference", "source_unavailable", "not_manual"} {
		data["reason"] = reason
		p = project().fitBudget(name, 200)
		if p.Data != nil || p.ReasonCode != reason || p.Coverage != "unknown" || !p.DetailsLimited || utf8.RuneCountInString(marshalReplay(p)) > 200 {
			t.Fatal(marshalReplay(p))
		}
	}
}

// The effects view pages by its reported activities. Without room for a complete
// example it keeps the totals, and without room for those it claims nothing.
func TestRuleEffectsProjection(t *testing.T) {
	const name = "dry_run_rule"
	data := map[string]any{"check": RuleEffectsCheck, "target": "activity", "rule_id": "10000000-0000-4000-8000-000000000001", "rule_version": 3, "is_active": false, "assumes_active": true,
		"filter": map[string]string{"since": "2026-01-01"}, "keeps_removed_tags": true, "note": "Counts activities.", "total_activities": 40, "total_evaluated": 40, "scan_capped": false,
		"total_matched": 9, "condition_matched": 9, "else_matched": 0, "no_match": 31, "skipped": 0, "invalid": 0, "total_matches": 12, "total_executable": 7,
		"suppressed_tag_removals_total": 5, "suppressed_tag_removal_activities_total": 4,
		"kept_manual_values_total": 3}
	rows := []any{}
	for i := range 10 {
		rows = append(rows, map[string]any{"activity_id": i, "title": strings.Repeat("ü", 60), "effects": []any{
			map[string]any{"action": "add_tag", "tag": strings.Repeat("ß", 40), "suppressed": true, "reason": "removed_by_user"},
			map[string]any{"action": "set_name", "suppressed": false},
		}})
	}
	data["examples"] = rows
	RuleSamplePage(data, 1, len(rows), 12)
	p := newProjection(name, marshalReplay(data), ResultStatus{Outcome: OutcomeSucceeded, PreviewOnly: true})
	for _, budget := range []int{2400, 1000, 500, 200} {
		p = p.fitBudget(name, budget)
		if utf8.RuneCountInString(marshalReplay(p)) > budget || !p.DetailsLimited {
			t.Fatal(budget, marshalReplay(p))
		}
		if budget <= 500 {
			if p.Data != nil || p.Coverage != "unknown" {
				t.Fatal(budget, marshalReplay(p))
			}
			continue
		}
		page := p.Data.(map[string]any)
		visible, _ := page["examples"].([]any)
		if p.Coverage != "complete" || resultCount(page["total_matches"]) != 12 || resultCount(page["total_matched"]) != 9 || resultCount(page["total_executable"]) != 7 || page["check"] != RuleEffectsCheck {
			t.Fatal(budget, marshalReplay(p))
		}
		if len(visible) == 0 || resultCount(page["next_offset"]) != 1+len(visible) || page["truncated"] != true || len(visible[0].(map[string]any)["effects"].([]any)) != 2 {
			t.Fatal(budget, marshalReplay(p))
		}
	}
	for _, change := range []map[string]any{{"scan_capped": true}, {"skipped": 1}, {"reason": "legacy_time_of_day"}} {
		changed := maps.Clone(data)
		maps.Copy(changed, change)
		if p := newProjection(name, marshalReplay(changed), ResultStatus{Outcome: OutcomeSucceeded}); p.Coverage != "unknown" {
			t.Errorf("%v: coverage %s", change, p.Coverage)
		}
	}
}

// Results saved before the counts existed still name the recording.
func TestAssignmentProjectionWithoutCounts(t *testing.T) {
	const id = "10000000-0000-4000-8000-000000000001"
	data := map[string]any{"completed_at": "2026-01-02T03:04:05Z", "result": map[string]any{"status": "ok", "activity_id": id, "affected_id": id}}
	p := newProjection("tag_activity", marshalReplay(data), ResultStatus{Outcome: OutcomeSucceeded, Source: SourcePriorAction, Coverage: "complete"}).fitBudget("tag_activity", 240)
	if raw := marshalReplay(p); len(raw) > 240 || !strings.Contains(raw, id) {
		t.Error(raw)
	}
}

func TestAssignmentProjectionBudget(t *testing.T) {
	const id = "10000000-0000-4000-8000-000000000001"
	for _, tool := range []string{"tag_activity", "bulk_tag_activities"} {
		for _, source := range []string{SourceLive, SourcePriorAction} {
			for _, ids := range [][]string{{}, {id}, {id, id, id}} {
				data := map[string]any{"mode": "remove", "affected": len(ids), "affected_ids": ids, "unchanged": 1, "tag_id": id, "activity_id": id, "status": "ok"}
				if len(ids) == 0 {
					data["status"] = "recording_already_set"
				}
				if source == SourcePriorAction {
					data = map[string]any{"result": data, "completed_at": "2026-01-02T03:04:05Z"}
				}
				p := newProjection(tool, marshalReplay(data), ResultStatus{Outcome: OutcomeSucceeded, Source: source, Coverage: "complete"}).fitBudget(tool, 200)
				raw := marshalReplay(p)
				if len(raw) > 200 || !strings.Contains(raw, `"affected":`+strconv.Itoa(len(ids))) || !strings.Contains(raw, `"unchanged":1`) || !strings.Contains(raw, `"mode":"remove"`) {
					t.Error(raw)
				}
				if (len(ids) == 0 && (!strings.Contains(raw, `"affected_ids":[]`) || !strings.Contains(raw, "recording_already_set"))) || (len(ids) == 1 && !strings.Contains(raw, id)) {
					t.Error(raw)
				}
			}
		}
	}
}

func TestCatalogPageBudgets(t *testing.T) {
	const tool = "list_automation_rules"
	row := map[string]any{
		"id": "10000000-0000-4000-8000-000000000001", "name": strings.Repeat(`"`, 40), "name_limited": true,
		"is_active": false, "priority": 2147483647, "is_system": true, "system_type": "indoor_sync", "readonly_sync": true,
		"version": 2147483647, "trigger_event": "on_gear_usage_update", "delivery_enabled": true,
		"last_warning_code": "gear_reference_invalid", "last_warning_at": "2026-01-02T03:04:05.123456789Z",
		"check": "checked", "diagnostic": map[string]string{"code": "external_suppressed", "path": strings.Repeat("a", 64)},
	}
	raw := marshalReplay(map[string]any{"total": 7, "count": 5, "offset": 2, "entries": []any{row, row, row, row, row}, "details_limited": true})
	p := newProjection(tool, raw, ResultStatus{Outcome: OutcomeSucceeded})
	for _, budget := range []int{2400, 1000, 500, 400, 300, 200} {
		p = p.fitBudget(tool, budget)
		if utf8.RuneCountInString(marshalReplay(p)) > budget || !p.DetailsLimited {
			t.Fatal(budget, marshalReplay(p))
		}
		if budget < 1000 {
			if p.Data != nil || p.Coverage != "unknown" {
				t.Fatal(budget, marshalReplay(p))
			}
			continue
		}
		data := p.Data.(map[string]any)
		rows := data["entries"].([]any)
		if len(rows) == 0 || p.Coverage != "complete" || resultCount(data["total"]) != 7 || resultCount(data["offset"]) != 2 || data["count"] != len(rows) || data["next_offset"] != len(rows)+2 || marshalReplay(rows[0]) != marshalReplay(row) {
			t.Fatal(budget, marshalReplay(p))
		}
	}
	if p.fitBudget(tool, 2400).Data != nil {
		t.Fatal("discarded entries reappeared")
	}
}

func TestRecordingTagProjection(t *testing.T) {
	const tool = "get_activity_tags"
	raw := `{"offset":10,"count":4,"total":14,"tags":[{"name":"` + strings.Repeat("x", 100) + `"},{"name":"` + strings.Repeat("y", 100) + `"},{"name":"` + strings.Repeat("z", 100) + `"},{"name":"` + strings.Repeat("q", 100) + `"}]}`
	p := newProjection(tool, raw, ResultStatus{Outcome: OutcomeSucceeded, Source: SourceReplay})
	for _, budget := range []int{500, 400, 300, 200} {
		p = p.fitBudget(tool, budget)
		if !p.DetailsLimited {
			t.Fatal(p)
		}
		if budget == 200 {
			if p.Data != nil || p.Coverage != "unknown" {
				t.Fatal(p)
			}
			continue
		}
		data := p.Data.(map[string]any)
		n := len(data["tags"].([]any))
		if n == 0 || resultCount(data["count"]) != n || resultCount(data["next_offset"]) != 10+n || resultCount(data["total"]) != 14 {
			t.Error(data)
		}
	}
}

func TestSelectionPreviewBudget(t *testing.T) {
	const tool = "preview_activity_selection"
	samples := make([]any, 10)
	for i := range samples {
		samples[i] = map[string]any{"id": "10000000-0000-4000-8000-00000000000" + strconv.Itoa(i), "title": strings.Repeat("T", 40), "km": 12.5}
	}
	data := map[string]any{
		"count": 42, "executable": true, "selection_ref": "s1:123456", "sample_count": 10, "truncated": true, "sample_activities": samples, "note": strings.Repeat("n", 160),
		"criteria": map[string]any{"days": 30, "default_days_applied": true, "country_codes": []string{"DE"}}, "effective_range": map[string]string{"from": "2026-05-01", "to": "2026-05-30"},
	}
	p := newProjection(tool, marshalReplay(data), ResultStatus{Outcome: OutcomeSucceeded, Source: SourceLive})
	last := len(samples)
	for _, budget := range []int{2400, 1400, 1000, 700, 500, 400, 100} {
		p = p.fitBudget(tool, budget)
		raw := marshalReplay(p)
		if utf8.RuneCountInString(raw) > budget {
			t.Fatalf("%d: %s", budget, raw)
		}
		if budget == 100 {
			if p.Data != nil || p.Coverage != "unknown" {
				t.Errorf("no room for the core: %s", raw)
			}
			continue
		}
		var seen struct {
			Coverage string
			Data     struct {
				Count      int
				Executable bool
				Ref        string `json:"selection_ref"`
				Samples    []any  `json:"sample_activities"`
				Visible    int    `json:"sample_count"`
				Truncated  bool
				Criteria   map[string]any
				Range      map[string]any `json:"effective_range"`
			}
		}
		if err := json.Unmarshal([]byte(raw), &seen); err != nil {
			t.Fatal(err)
		}
		d := seen.Data
		if seen.Coverage != "complete" || d.Count != 42 || !d.Executable || d.Ref != "s1:123456" || !d.Truncated || d.Criteria["days"] != 30.0 || d.Range["from"] != "2026-05-01" {
			t.Errorf("%d: lost the core: %s", budget, raw)
		}
		if d.Visible != len(d.Samples) || d.Visible > last || slices.ContainsFunc(d.Samples, func(s any) bool { return len(s.(map[string]any)) != 3 }) {
			t.Errorf("%d: %d examples announced: %s", budget, d.Visible, raw)
		}
		last = d.Visible
	}
	if last != 0 {
		t.Errorf("the smallest size still had %d examples", last)
	}
}

// A limited answer keeps every metric that was asked for and the same periods of
// all of them, also when it is limited again and the lists differ in order.
func TestSeveralMetricsProjection(t *testing.T) {
	const tool = "aggregate_stats"
	metrics := []string{"count", "total_distance", "avg_speed"}
	page := func(shown, n int) string {
		results := []any{}
		for m, metric := range metrics[:shown] {
			rows := []any{}
			for i := range n {
				rows = append(rows, map[string]any{"period": fmt.Sprintf("sport %02d", i), "value": 100 - i})
			}
			switch m {
			case 1:
				slices.Reverse(rows)
			case 2: // no speed is known for the second sport
				if n > 1 {
					rows = slices.Delete(rows, 1, 2)
				}
			}
			results = append(results, map[string]any{"metric": metric, "data": rows})
		}
		data := map[string]any{"criteria": map[string]any{"days": 365}, "group_by": "sport", "results": results}
		if shown < len(metrics) {
			data["omitted_metrics"] = metrics[shown:]
		}
		return marshalReplay(data)
	}
	p := newProjection(tool, page(3, 50), ResultStatus{Outcome: OutcomeSucceeded})
	last := 50
	for _, budget := range []int{3000, 1500, 600} {
		p = p.fitBudget(tool, budget)
		n := 1
		for ; n < last && marshalReplay(p.Data) != page(3, n); n++ {
		}
		if n >= last || !p.DetailsLimited || utf8.RuneCountInString(marshalReplay(p)) > budget {
			t.Fatalf("%d: %s", budget, marshalReplay(p))
		}
		last = n
	}
	seen := map[int]bool{}
	for budget := 450; budget >= 260; budget -= 10 {
		p = p.fitBudget(tool, budget)
		data, _ := p.Data.(map[string]any)
		shown := len(listOrEmpty(data["results"]))
		seen[shown] = true
		if got := marshalReplay(data); got != page(shown, 1) && got != page(shown, 2) {
			t.Errorf("%d: %s", budget, got)
		}
	}
	if !seen[3] || !seen[2] || !seen[1] {
		t.Errorf("metrics shown: %v", seen)
	}
	if p = p.fitBudget(tool, 150); p.Data != nil || p.Coverage != "unknown" {
		t.Errorf("rows got lost silently: %s", marshalReplay(p))
	}
	empty := newProjection(tool, page(3, 0), ResultStatus{Outcome: OutcomeSucceeded}).fitBudget(tool, 400)
	if empty.Data == nil || empty.DetailsLimited {
		t.Errorf("an empty answer: %s", marshalReplay(empty))
	}
}

// Three metrics without groups fit on the card of the chat.
func TestMetricsOnTheCard(t *testing.T) {
	results := []any{}
	for _, metric := range []string{"total_distance", "total_elevation", "total_duration"} {
		results = append(results, map[string]any{"metric": metric, "unit": "km", "data": []any{map[string]any{"value": 1234.56, "value_with_lifts": 2345.67, "activity_count": 123}}})
	}
	raw := marshalReplay(map[string]any{"criteria": map[string]any{"date_from": "2026-01-01", "date_to": "2026-12-31", "sport_query": "skiing", "sport_type": "alpine_skiing"}, "group_by": "none", "results": results})
	card, _ := newProjection("aggregate_stats", raw, ResultStatus{Outcome: OutcomeSucceeded}).fitBudget("aggregate_stats", 500).Data.(map[string]any)
	if shown, _ := card["results"].([]any); len(shown) == 0 || len(shown)+len(listOrEmpty(card["omitted_metrics"])) != 3 {
		t.Errorf("%v", card)
	}
}

// Limited lists give up the numbers that repeat a time before they give up a row,
// and an empty answer gives up the hint at another period.
func TestLimitedListsKeepRows(t *testing.T) {
	rows := []any{}
	for range 3 {
		rows = append(rows, map[string]any{"id": "1", "title": "Evening run", "duration": "47min", "duration_s": 2835, "pace": "5:50 min/km", "pace_s_per_km": 350})
	}
	for tool, key := range map[string]string{"query_activities": "activities", "query_records": "records"} {
		p := newProjection(tool, marshalReplay(map[string]any{key: rows, "count": 3}), ResultStatus{Outcome: OutcomeSucceeded}).fitBudget(tool, 400)
		data, _ := p.Data.(map[string]any)
		if got := listOrEmpty(data[key]); len(got) != 3 || !p.DetailsLimited || strings.Contains(marshalReplay(got), "_s") || !strings.Contains(marshalReplay(got), "5:50 min/km") {
			t.Errorf("%s: %s", tool, marshalReplay(p))
		}
	}
	period := map[string]any{"count": 0, "range": "2026-01-01 - 2026-01-31", "total_distance_km": 0}
	for tool, empty := range map[string]map[string]any{
		"compare_periods":       {"period1": period, "period2": period},
		"query_activities":      {"activities": []any{}},
		"query_records":         {"records": []any{}, "count": 0},
		"aggregate_time_series": {"metric": "count", "data": []any{}},
		"aggregate_stats":       {"results": []any{map[string]any{"metric": "count", "data": []any{map[string]any{"value": 0}}}}},
	} {
		want := marshalReplay(empty)
		empty["latest_match_date"] = "2025-12-01"
		p := newProjection(tool, marshalReplay(empty), ResultStatus{Outcome: OutcomeSucceeded})
		if p = p.fitBudget(tool, utf8.RuneCountInString(marshalReplay(p))-1); marshalReplay(p.Data) != want {
			t.Errorf("%s: %s", tool, marshalReplay(p))
		}
	}
}

func listOrEmpty(v any) []any {
	list, _ := v.([]any)
	return list
}

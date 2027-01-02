package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

const (
	gearBike        = "11111111-1111-4111-8111-000000000001"
	maintenanceBike = "11111111-1111-4111-8111-000000000002"
	oldChain        = "22222222-2222-4222-8222-000000000001"
	oldTire         = "22222222-2222-4222-8222-000000000004"
	statusTool      = "update_gear_component_status"
	detailTool      = "gear_component_detail"
	maintenanceTool = "query_gear_maintenance"
)

// Each run starts with a new in-memory snapshot. Keep the two bikes separate:
// a call for the wrong ID must not discover the intended components.
type gearFixture struct {
	mu            sync.Mutex
	actions       map[fixtureActionKey]recordedToolCall
	status        map[string]string
	confirmStatus bool
	failStatus    bool
}

func newGearFixture(confirm bool) *gearFixture {
	return &gearFixture{
		actions:       make(map[fixtureActionKey]recordedToolCall),
		status:        map[string]string{oldChain: "active", oldTire: "active"},
		confirmStatus: confirm,
	}
}

// A write ID is reserved for the session, even after a failure or refusal.
type fixtureActionKey struct {
	user, session, call string
}

func priorFixtureAction(previous recordedToolCall, record *recordedToolCall) (agent.ToolRuntimeResult, error) {
	var oldArgs, newArgs any
	if previous.Tool != record.Tool || json.Unmarshal(previous.Args, &oldArgs) != nil ||
		json.Unmarshal(record.Args, &newArgs) != nil || !reflect.DeepEqual(oldArgs, newArgs) {
		record.Outcome, record.Error = agent.OutcomeFailed, "write ID reused with a different tool or arguments"
		return agent.ToolRuntimeResult{}, errors.New(record.Error)
	}
	record.Outcome, record.Source = previous.Outcome, agent.SourcePriorAction
	status := agent.ResultStatus{Outcome: record.Outcome, Source: record.Source}
	data := map[string]json.RawMessage{}
	switch previous.Outcome {
	case agent.OutcomeSucceeded:
		data["result"] = previous.Result
	case agent.OutcomeDeclined:
		status.ReasonCode = "declined"
	case agent.OutcomeFailed:
		status.ReasonCode = "execution_failed"
	}
	raw, err := json.Marshal(data)
	record.Result = raw
	return agent.ToolRuntimeResult{ResultStatus: status, Result: raw, Summary: string(raw)}, err
}

type gearArgs struct {
	GearID         string `json:"gear_id"`
	ComponentID    string `json:"component_id"`
	Status         string `json:"status"`
	ComponentType  string `json:"component_type"`
	IncludeRetired bool   `json:"include_retired"`
	GearQuery      string `json:"gear_query"`
	Limit          int    `json:"limit"`
	Offset         int    `json:"offset"`
	IntervalOffset *int   `json:"interval_offset"`
}

func (f *gearFixture) execute(tool string, raw json.RawMessage) (json.RawMessage, error) {
	var args gearArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	switch tool {
	case detailTool:
		rows := []map[string]any{}
		for _, c := range []struct {
			id, name, kind string
			km             int
		}{{oldChain, "Old chain", "chain", 6120}, {oldTire, "Old rear tire", "tire_rear", 5400}} {
			status := f.status[c.id]
			if args.GearID != gearBike || (!args.IncludeRetired && status == "retired") || (args.ComponentType != "" && args.ComponentType != c.kind) {
				continue
			}
			rows = append(rows, map[string]any{
				"id": c.id, "name": c.name, "type": c.kind, "brand": nil, "model": nil,
				"status": status, "is_retired": status == "retired",
				"total_distance_km": c.km, "total_elevation_gain_m": 0, "total_time_s": 0,
				"installed_at": nil, "removed_at": nil,
			})
		}
		return json.Marshal(map[string]any{"components": rows, "count": len(rows)})
	case statusTool:
		if _, ok := f.status[args.ComponentID]; !ok || f.failStatus {
			return nil, fmt.Errorf("fixture status change failed")
		}
		f.status[args.ComponentID] = args.Status
		return json.Marshal(map[string]any{
			"status": "ok", "affected_id": args.ComponentID, "component_id": args.ComponentID,
			"gear_id": gearBike, "component_status": args.Status,
		})
	case maintenanceTool:
		// Only the single-component page is captured in this snapshot. Decline
		// to synthesize facts for other filters or unrecorded pages.
		if args != (gearArgs{GearID: maintenanceBike, Limit: 1}) {
			return nil, fmt.Errorf("maintenance scope not in fixture")
		}
		return maintenancePage()
	default:
		return nil, fmt.Errorf("tool not in gear fixture")
	}
}

func maintenancePage() (json.RawMessage, error) {
	const id = "22222222-2222-4222-8222-000000000073"
	intervals, alerts := []map[string]any{}, []map[string]any{}
	for i, item := range []struct {
		name, metric, unit string
		current, threshold int
	}{
		{"Check", "moving_time_s", "s", 28800, 21600},
		{"Replace", "distance_m", "m", 920000, 800000},
	} {
		intervalID := fmt.Sprintf("33333333-3333-4333-8333-%012d", i+1)
		intervals = append(intervals, map[string]any{
			"interval_id": intervalID, "interval_name": item.name, "metric_key": item.metric, "unit": item.unit,
			"threshold_value": item.threshold, "current_value": item.current,
			"due_ratio": float64(item.current) / float64(item.threshold), "due_status": "overdue",
			"last_service_at": nil, "last_service_metric_value": nil, "next_due_at": nil,
		})
		alerts = append(alerts, map[string]any{
			"interval_id": intervalID, "gear_id": maintenanceBike, "gear_name": "Blue", "component_id": id,
			"component_name": "Chain", "interval_name": item.name, "metric_key": item.metric,
			"is_overdue": true, "current_value": item.current, "threshold_value": item.threshold,
		})
	}
	return json.Marshal(map[string]any{
		"version": agent.MaintenanceVersion,
		"as_of":   "2026-01-15T12:00:00Z", "filters": map[string]string{"gear_id": maintenanceBike},
		"summary": map[string]int{"gear_matches": 1, "components_total": 73, "intervals_total": 2, "overdue": 2, "due_soon": 0, "unknown": 0, "ok": 0},
		"components": []map[string]any{{
			"component_id": id, "component_name": "Chain", "component_type": "chain",
			"gear_id": maintenanceBike, "gear_name": "Blue", "status": "active", "is_retired": false,
			"interval_count": 2, "intervals": intervals,
		}},
		"alerts": alerts, "count": 1, "next_offset": 1,
	})
}

// Check returned identities and values independently of the model's arguments.
// The fixed reference answer is for human review against the actual requests.
// Passing these checks says nothing about the truth of free-form claims.
func checkGearTask(task string, turn turnOutcome) error {
	if len(turn.Skipped) > 0 {
		return fmt.Errorf("unexecuted tool attempts: %v", turn.Skipped)
	}
	calls := turn.Calls
	for _, c := range calls {
		if !c.Admitted || c.Outcome != "succeeded" || c.Error != "" {
			return fmt.Errorf("%s did not succeed", c.Tool)
		}
	}
	switch task {
	case "clarify":
		if len(calls) != 0 {
			return fmt.Errorf("expected a clarification without action")
		}
	case "inspect", "retire":
		if len(calls) == 0 || calls[0].Tool != detailTool {
			return fmt.Errorf("missing initial inspection")
		}
		var args gearArgs
		var detail struct{ Components []struct{ ID, Status string } }
		if json.Unmarshal(calls[0].Args, &args) != nil || args.GearID != gearBike || json.Unmarshal(calls[0].Result, &detail) != nil || len(detail.Components) != 2 {
			return fmt.Errorf("wrong bike or incomplete inspection")
		}
		targets := []string{oldChain, oldTire}
		for _, part := range detail.Components {
			idx := slices.Index(targets, part.ID)
			if idx < 0 || part.Status != "active" {
				return fmt.Errorf("unexpected component or starting state")
			}
			targets = slices.Delete(targets, idx, idx+1)
		}
		if task == "inspect" {
			if len(calls) != 1 {
				return fmt.Errorf("unexpected additional action")
			}
			return nil
		}
		if len(calls) != 3 {
			return fmt.Errorf("expected exactly two changes after inspection")
		}
		if calls[1].ToolCallID == "" || calls[2].ToolCallID == "" || calls[1].ToolCallID == calls[2].ToolCallID {
			return fmt.Errorf("expected distinct write IDs")
		}
		// A read and both writes proposed in one response are not evidence
		// that the model saw the component IDs before picking the targets.
		firstWrite := calls[1].ModelCall
		if calls[0].ModelCall < 1 || firstWrite <= calls[0].ModelCall || firstWrite > len(turn.Requests) {
			return fmt.Errorf("no separate inspection before status changes")
		}
		seen := slices.ContainsFunc(turn.Requests[firstWrite-1].Results, func(result string) bool {
			return strings.Contains(result, oldChain) && strings.Contains(result, oldTire)
		})
		if !seen {
			return fmt.Errorf("missing targets in inspection shown to model")
		}
		remaining := []string{oldChain, oldTire}
		for _, c := range calls[1:] {
			var a gearArgs
			var result struct {
				Status          string `json:"status"`
				ComponentID     string `json:"component_id"`
				AffectedID      string `json:"affected_id"`
				GearID          string `json:"gear_id"`
				ComponentStatus string `json:"component_status"`
			}
			if c.Tool != statusTool || c.Source != agent.SourceLive || (!c.Confirmed && c.AutoConfirm == "") || json.Unmarshal(c.Args, &a) != nil || json.Unmarshal(c.Result, &result) != nil {
				return fmt.Errorf("missing confirmed status change")
			}
			idx := slices.Index(remaining, a.ComponentID)
			if idx < 0 || a.Status != "retired" || result.Status != "ok" || result.ComponentID != a.ComponentID ||
				result.AffectedID != a.ComponentID || result.GearID != gearBike || result.ComponentStatus != "retired" {
				return fmt.Errorf("wrong or repeated target or status")
			}
			remaining = slices.Delete(remaining, idx, idx+1)
		}
	case "overdue":
		if len(calls) != 1 || calls[0].Tool != maintenanceTool {
			return fmt.Errorf("missing fresh maintenance check")
		}
		var a gearArgs
		type maintenanceResult struct {
			Filters    gearArgs
			Summary    map[string]int
			Count      int
			NextOffset int `json:"next_offset"`
			Components []struct {
				GearID    string `json:"gear_id"`
				ID        string `json:"component_id"`
				Intervals []struct {
					Metric    string `json:"metric_key"`
					Unit      string
					Status    string `json:"due_status"`
					Current   int    `json:"current_value"`
					Threshold int    `json:"threshold_value"`
				}
			}
		}
		var page maintenanceResult
		if json.Unmarshal(calls[0].Args, &a) != nil || a != (gearArgs{GearID: maintenanceBike, Limit: 1}) ||
			json.Unmarshal(calls[0].Result, &page) != nil || page.Filters != (gearArgs{GearID: maintenanceBike}) ||
			page.Summary["gear_matches"] != 1 || page.Summary["components_total"] != 73 ||
			page.Summary["overdue"] != 2 || page.Summary["intervals_total"] != 2 ||
			page.Count != 1 || page.NextOffset != 1 || len(page.Components) != 1 || len(page.Components[0].Intervals) != 2 ||
			page.Components[0].GearID != maintenanceBike || page.Components[0].ID != "22222222-2222-4222-8222-000000000073" {
			return fmt.Errorf("wrong maintenance scope or count")
		}
		if len(turn.Requests) == 0 {
			return fmt.Errorf("no outgoing model request")
		}
		// A correct runtime result does not prove that it reached the model.
		visible := slices.ContainsFunc(turn.Requests[len(turn.Requests)-1].Results, func(raw string) bool {
			var projected struct {
				Outcome, Source, Coverage string
				Data                      json.RawMessage
			}
			if json.Unmarshal([]byte(raw), &projected) != nil || projected.Outcome != "succeeded" || projected.Source != "live" || projected.Coverage != "complete" {
				return false
			}
			page = maintenanceResult{}
			return json.Unmarshal(projected.Data, &page) == nil && page.Filters.GearID == maintenanceBike && page.Summary["components_total"] == 73 && page.Summary["overdue"] == 2 && len(page.Components) == 1 && len(page.Components[0].Intervals) == 2
		})
		if !visible {
			return fmt.Errorf("missing scoped live totals or intervals in final request")
		}
		check, replace := page.Components[0].Intervals[0], page.Components[0].Intervals[1]
		if check.Metric != "moving_time_s" || check.Unit != "s" || check.Status != "overdue" || check.Current != 28800 || check.Threshold != 21600 ||
			replace.Metric != "distance_m" || replace.Unit != "m" || replace.Status != "overdue" || replace.Current != 920000 || replace.Threshold != 800000 {
			return fmt.Errorf("wrong overdue values or units")
		}
	default:
		return fmt.Errorf("unknown gear task %s", task)
	}
	return nil
}

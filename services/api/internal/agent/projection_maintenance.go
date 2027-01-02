package agent

import "maps"

const maintenanceTool = "query_gear_maintenance"

// MaintenanceVersion marks the result form of query_gear_maintenance in which
// every due date says whether it is an estimate.
const MaintenanceVersion = 2

// OwnTasksFilter says in the filters of a result that it has only the tasks of
// the gear itself and not those of its components.
const OwnTasksFilter = "own_tasks_only"

// maintenanceDueFields belong together: a date without the rest would read
// like a fixed one.
var maintenanceDueFields = []string{"next_due_at", "next_due_estimated", "next_due_window", "fixed_due_at",
	"estimate_missing_days", "estimate_missing_uses"}

// CopyMaintenanceDue copies the due date of an interval with everything that
// qualifies it.
func CopyMaintenanceDue(to, interval map[string]any) {
	maps.Copy(to, pickFields(interval, maintenanceDueFields...))
}

// Keep each summary inseparable from its target and timestamp. Advance a
// cursor only over a visible prefix, even after several reductions.
func fitMaintenance(data map[string]any, try func(any) bool) bool {
	base := pickFields(data, "version", "summary", "filters", "as_of", "offset", "interval_offset")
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
	// The first n intervals of a component, or all with a negative n.
	compact := func(item any, n int, names, dates bool) map[string]any {
		c, _ := item.(map[string]any)
		keys := []string{"component_id", "gear_id", "interval_count"}
		if names {
			keys = append(keys, "component_name", "gear_name", "review_status", "gear_review_status")
		}
		out := pickFields(c, keys...)
		intervals, _ := c["intervals"].([]any)
		if n < 0 {
			n = len(intervals)
		}
		rows := make([]any, 0, n)
		for _, raw := range intervals[:n] {
			interval, _ := raw.(map[string]any)
			row := pickFields(interval, "interval_id", "metric_key", "unit", "threshold_value", "current_value", "due_status", "reported_status")
			if names && interval["interval_name"] != nil {
				row["interval_name"] = interval["interval_name"]
			}
			if dates {
				CopyMaintenanceDue(row, interval)
			}
			rows = append(rows, row)
		}
		out["intervals"] = rows
		if n > 0 && intervalOffset+n < resultCount(c["interval_count"]) {
			out["next_interval_offset"] = intervalOffset + n
		}
		return out
	}
	// Dates stay only if they cost no interval and no name.
	dated := make([]any, len(components))
	for i, item := range components {
		dated[i] = compact(item, -1, true, true)
	}
	if len(dated) > 0 && try(page(dated)) {
		return true
	}
	// A page of one target is read in order, and the next page continues after
	// its last entry. Show fewer entries then, or no names, but their dates.
	filters, _ := data["filters"].(map[string]any)
	if len(components) == 1 && (filters["component_id"] != nil || filters[OwnTasksFilter] != nil) {
		c, _ := components[0].(map[string]any)
		intervals, _ := c["intervals"].([]any)
		for _, names := range []bool{true, false} {
			if fitPrefix(len(intervals), 1, func(n int) bool { return try(page([]any{compact(c, n, names, true)})) }) {
				return true
			}
		}
	}
	// Prefer urgent intervals to optional names, ratios and usage fields.
	var visible []any
	for _, item := range components {
		c, _ := item.(map[string]any)
		intervals, _ := c["intervals"].([]any)
		var best map[string]any
		kept := -1
		for _, names := range []bool{true, false} {
			for n := len(intervals); n > kept; n-- {
				if n == 0 && len(intervals) > 0 {
					break
				}
				row := compact(item, n, names, false)
				if try(page(append(visible, row))) {
					best = row
					kept = n
					break
				}
			}
			if kept == len(intervals) {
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

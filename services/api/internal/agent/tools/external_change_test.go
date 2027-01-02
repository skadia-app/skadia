package tools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Every change a program can make says for itself what happens, also where a
// program reads the first sentence alone. None uses the name of the argument
// that the endpoint adds.
func TestTextsOfExternalChanges(t *testing.T) {
	reg := catalogTestRegistry()
	enabled := 0
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Permission == PermissionRead {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tool.inputFor(agent.ExternalAccess(syntheticAccess)), &schema); err != nil {
			t.Fatal(err)
		}
		if _, taken := schema.Properties["request_id"]; taken {
			t.Errorf("%s has a request_id of its own", name)
		}
		for _, field := range tool.ExternalWrite.ServerFields {
			if _, shown := schema.Properties[field]; shown {
				t.Errorf("%s shows %s", name, field)
			}
		}
		if !tool.ExternalWrite.Enabled() {
			continue
		}
		enabled++
		text := tool.ExternalDescription
		first, _, _ := strings.Cut(text, ". ")
		if text == "" || utf8.RuneCountInString(first) > 90 || strings.Contains(strings.ToLower(text), "confirmation") {
			t.Errorf("%s: %q", name, text)
		}
		asks, waits := strings.HasPrefix(text, "Ask the user to let"), strings.Contains(text, "Nothing changes until the user approves it in Skadia")
		always := tool.externalApproval() == ApprovalAlways
		if asks != always || waits != always {
			t.Errorf("%s (%s): %q", name, tool.externalApproval(), text)
		}
		if sometimes := strings.Contains(text, "the user has to approve") || strings.Contains(text, "The user has to approve"); sometimes != (tool.externalApproval() == ApprovalSometimes) {
			t.Errorf("%s (%s): %q", name, tool.externalApproval(), text)
		}
		if tool.externalArea() == "" {
			t.Errorf("%s belongs to no area", name)
		}
	}
	if enabled != 26 {
		t.Errorf("%d changes from outside", enabled)
	}
}

// A program that adds to a row with a measured value does not move the day of
// the reading, neither for an instant nor for a source that named only a day.
func TestHealthDayFromOutside(t *testing.T) {
	const stored = `{"weight_g":{"source":"garmin_fit","at":1}%s}`
	for name, tc := range map[string]struct{ at, meta, day string }{
		"an instant":     {"2026-03-04 12:00Z", fmt.Sprintf(stored, ""), "2026-03-05"},
		"only a day":     {"2026-03-04 12:00Z", fmt.Sprintf(stored, `,"date_only":true`), "2026-03-04"},
		"without values": {"", "", "2026-03-04"},
	} {
		t.Run(name, func(t *testing.T) {
			_, user := executionEnvelopeTestDB(t)
			owner := testdb.Open(t)
			if _, err := owner.Exec(t.Context(), `UPDATE users SET timezone='Pacific/Tongatapu' WHERE id=$1`, user); err != nil {
				t.Fatal(err)
			}
			if tc.at != "" {
				if _, err := owner.Exec(t.Context(), `INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,source_type,metric_meta) VALUES($1,$2,68000,'garmin_fit',$3)`, user, tc.at, tc.meta); err != nil {
					t.Fatal(err)
				}
			}
			access := storedAccess(t, user, "health")
			if _, err := owner.Exec(t.Context(), `UPDATE agent_accesses SET write_scopes='["health"]' WHERE id=$1`, access.ExternalID()); err != nil {
				t.Fatal(err)
			}
			db := singleToolDB(t)
			reg := NewRegistry()
			reg.Register(RecordHealthMetricTool())
			gateway := NewGateway(reg, &Deps{DB: db, Readonly: db.ReadonlyPool, Access: agent.StoredAccess(db)})
			for _, args := range []string{`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":68}`, `{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":68,"body_fat_pct":20}`} {
				got, _ := gateway.Change(t.Context(), OperationRequest{UserID: user, Access: access, RequestID: uuid.NewString(), ToolName: "record_health_metric", Args: json.RawMessage(args)})
				if got.Outcome != agent.OutcomeSucceeded {
					t.Fatal(got.Summary)
				}
				var day string
				if err := owner.QueryRow(t.Context(), `SELECT health_local_day(measured_at_utc, metric_meta, source_type, 'Pacific/Tongatapu')::text FROM health_weight_entries WHERE user_id=$1`, user).Scan(&day); err != nil || day != tc.day {
					t.Errorf("after %s: %s, want %s (%v)", args, day, tc.day, err)
				}
			}
		})
	}
}

// What a program sends adds values and corrects ordinary entries. Measured
// values, confirmed ones and those of unknown origin stay, each for itself.
func TestHealthValuesFromOutside(t *testing.T) {
	const manual, measured, confirmed = `{"source":"manual","at":1}`, `{"source":"garmin_fit","at":1}`, `{"source":"manual_override","at":1}`
	weight := func(source, meta string, grams int, fat string) string {
		return fmt.Sprintf(`INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,body_fat_pct,source_type,metric_meta) VALUES($1,'2026-03-04 12:00Z',%d,%s,'%s','%s')`, grams, fat, source, meta)
	}
	sleep := func(source, meta string) string {
		return fmt.Sprintf(`INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,light_seconds,rem_seconds,source_type,metric_meta)
			VALUES($1,'2026-03-04','2026-03-03 22:00Z','2026-03-04 06:00Z',3600,18000,3600,'%s','%s')`, source, meta)
	}
	const weigh = `{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":68}`
	const weighFat = `{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":68,"body_fat_pct":20}`
	const night = `{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":400}`
	const grams = `SELECT weight_g::text FROM health_weight_entries WHERE user_id=$1`
	const gramsFat = `SELECT concat(weight_g, ' ', body_fat_pct) FROM health_weight_entries WHERE user_id=$1`
	const stages = `SELECT concat(deep_seconds, ' ', light_seconds, ' ', rem_seconds) FROM health_sleep WHERE user_id=$1`
	const hrv = `{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-03-04T07:15:00Z","value_ms":59}`
	const rmssd = `SELECT rmssd_ms::text FROM health_snapshots WHERE user_id=$1`
	for name, tc := range map[string]struct {
		insert, args, read, want string
		stays                    bool
	}{
		"new":                      {"", weigh, grams, "68000", false},
		"entered by hand":          {weight("manual", `{"weight_g":`+manual+`}`, 70000, "NULL"), weigh, grams, "68000", false},
		"measured":                 {weight("garmin_fit", `{"weight_g":`+measured+`}`, 70000, "NULL"), weigh, grams, "70000", true},
		"measured and equal":       {weight("garmin_fit", `{"weight_g":`+measured+`}`, 68000, "NULL"), weigh, grams, "68000", false},
		"confirmed":                {weight("manual_override", `{"weight_g":`+confirmed+`}`, 70000, "NULL"), weigh, grams, "70000", true},
		"from a phone":             {weight("mobile", `{}`, 70000, "NULL"), weigh, grams, "70000", true},
		"origin never recorded":    {weight("manual", `{}`, 70000, "NULL"), weigh, grams, "70000", true},
		"added beside a measured":  {weight("garmin_fit", `{"weight_g":`+measured+`}`, 68000, "NULL"), weighFat, gramsFat, "68000 20", false},
		"one of two was measured":  {weight("manual", `{"weight_g":`+manual+`,"body_fat_pct":`+measured+`}`, 70000, "15"), weighFat, gramsFat, "70000 15", true},
		"beside a measured":        {weight("manual", `{"weight_g":`+manual+`,"body_fat_pct":`+measured+`}`, 70000, "15"), weigh, gramsFat, "68000 15", false},
		"measured night":           {sleep("garmin", `{}`), night, stages, "3600 18000 3600", true},
		"measured light sleep":     {sleep("manual", `{"deep_seconds":`+manual+`,"rem_seconds":`+manual+`,"light_seconds":`+measured+`}`), night, stages, "3600 18000 3600", true},
		"night entered by hand":    {sleep("manual", `{"deep_seconds":`+manual+`,"rem_seconds":`+manual+`,"light_seconds":`+manual+`,"sleep_start_utc":`+manual+`}`), night, stages, "3600 16800 3600", false},
		"measured heart rate data": {`INSERT INTO health_snapshots(user_id,measured_at_utc,rmssd_ms,source_type) VALUES($1,'2026-03-04 07:15Z',42,'garmin_fit')`, hrv, rmssd, "42", true},
		"new heart rate data":      {"", hrv, rmssd, "59", false},
	} {
		t.Run(name, func(t *testing.T) {
			_, user := executionEnvelopeTestDB(t)
			owner := testdb.Open(t)
			if _, err := owner.Exec(t.Context(), `UPDATE users SET timezone='UTC' WHERE id=$1`, user); err != nil {
				t.Fatal(err)
			}
			if tc.insert != "" {
				if _, err := owner.Exec(t.Context(), tc.insert, user); err != nil {
					t.Fatal(err)
				}
			}
			access := storedAccess(t, user, "health")
			if _, err := owner.Exec(t.Context(), `UPDATE agent_accesses SET write_scopes='["health"]' WHERE id=$1`, access.ExternalID()); err != nil {
				t.Fatal(err)
			}
			db := singleToolDB(t)
			reg := NewRegistry()
			reg.Register(RecordHealthMetricTool())
			gateway := NewGateway(reg, &Deps{DB: db, Readonly: db.ReadonlyPool, Access: agent.StoredAccess(db)})
			change := func(args string) agent.ToolRuntimeResult {
				got, _ := gateway.Change(t.Context(), OperationRequest{UserID: user, Access: access, RequestID: uuid.NewString(), ToolName: "record_health_metric", Args: json.RawMessage(args)})
				return got
			}
			stored := func() (out string) {
				t.Helper()
				if err := owner.QueryRow(t.Context(), tc.read, user).Scan(&out); err != nil {
					t.Fatal(err)
				}
				return out
			}
			got := change(tc.args)
			if refused := got.Outcome != agent.OutcomeSucceeded; refused != tc.stays || stored() != tc.want {
				t.Fatalf("%q, stored %s", got.Summary, stored())
			}
			if tc.stays && !strings.Contains(got.Summary, "nothing was changed: a measured value") {
				t.Errorf("reason: %q", got.Summary)
			}
			if name == "measured and equal" {
				// The same value does not turn a measured one into an own entry.
				if change(strings.Replace(tc.args, "68", "67", 1)); stored() != tc.want {
					t.Errorf("the second change replaced it: %s", stored())
				}
			}
		})
	}
}

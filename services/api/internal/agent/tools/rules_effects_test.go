package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f rulePreviewFixture) effects(id, options string) (map[string]any, error) {
	req := f.request(uuid.NewString(), "effects")
	req.Args = json.RawMessage(`{"rule_id":"` + id + `","view":"effects"` + options + `}`)
	out := f.finish(f.start(f.t.Context(), req))
	result, _ := out.value.(map[string]any)
	return result, out.err
}

func (f rulePreviewFixture) mustEffects(id, options string) map[string]any {
	f.t.Helper()
	out, err := f.effects(id, options)
	if err != nil {
		f.t.Fatal(err)
	}
	if out["check"] != "saved_rule_effects" || out["rule_id"] != id {
		f.t.Fatalf("unmarked result %v", out)
	}
	return out
}

func (f rulePreviewFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.seed.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

const onRunning = `[{"field":"sport_type","op":"eq","value":"running"}]`

// store inserts a rule as it may exist from earlier versions, unchecked.
func (f rulePreviewFixture) store(conditions, actions, systemType string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO automation_rules(id,user_id,name,is_system,system_type,is_active,conditions,conditions_logic,actions,trigger_event)
		VALUES($1,$2,'Private name',$3::text<>'',NULLIF($3::text,''),true,$4,'AND',$5,'on_enrichment_complete')`, id, f.owner, systemType, conditions, actions)
	return id
}

func tagAction(action, tag string) string {
	return `{"action":"` + action + `","params":{"tag_id":"` + tag + `"}}`
}

// newRuleEffectsFixture starts without activities.
func newRuleEffectsFixture(t *testing.T) rulePreviewFixture {
	f := newRulePreviewFixture(t)
	f.exec(`DELETE FROM activities WHERE id=$1`, f.activity)
	return f
}

// The chat and the app agree on every effect, reason and total, for each page
// and at the limit of the selection.
func TestRuleEffectsMatchApp(t *testing.T) {
	f := newRuleEffectsFixture(t)
	tag, other := insertActivityToolTag(t, f.seed, f.owner, "Forest"), insertActivityToolTag(t, f.seed, f.owner, "Example")
	system := insertActivityToolTag(t, f.seed, f.owner, "Loop")
	f.exec(`UPDATE tags SET is_system=true,system_code='round_trip' WHERE id=$1`, system)
	ids := map[string]string{
		"several effects": f.store(onRunning, `[`+strings.Join([]string{
			tagAction("add_tag", tag), tagAction("add_tag", other), tagAction("add_tag", uuid.NewString()),
			`{"action":"set_name","params":{"template":"private-text"}}`, `{"action":"set_counting","params":{"areas":["heatmap","records"],"counts":false}}`,
			`{"action":"notify","params":{"template":"private-text"}}`,
		}, ",")+`]`, ""),
		"retraction": f.store(onRunning, `[`+tagAction("add_tag", system)+`]`, "round_trip"),
		"inactive":   f.store(onRunning, `[`+tagAction("add_tag", tag)+`]`, ""),
	}
	f.exec(`UPDATE automation_rules SET is_active=false WHERE id=$1`, ids["inactive"])
	branches := f.store(`[]`, `[]`, "")
	f.exec(`UPDATE automation_rules SET branches=$2 WHERE id=$1`, branches, `[{"type":"if","condition_groups":[{"logic":"and","conditions":`+onRunning+`}],"actions":[`+
		tagAction("add_tag", tag)+`]},{"type":"else","actions":[`+tagAction("remove_tag", other)+`,`+tagAction("add_tag", tag)+`]}]`)
	ids["else branch"] = branches
	have := 0
	for _, n := range []int{0, 50, 500, 501} {
		// The odd ones are not matched. Some already carry a tag, some lost it by
		// hand, some have a title or a counting area of their own.
		f.exec(`WITH a AS (INSERT INTO activities(user_id,title,sport_type,started_at,title_is_manual,manual_fields)
				SELECT $1,'Ride '||i,CASE WHEN i%2=0 THEN 'running' ELSE 'cycling' END,'2026-03-01Z'::timestamptz+i*interval '1 hour',i%4=0,
					CASE WHEN i%3=0 THEN '{exclude_from_records}'::text[] ELSE '{}' END
				FROM generate_series($2::int,$3::int) i RETURNING id,extract(hour FROM started_at)::int h),
			t AS (INSERT INTO activity_tags(activity_id,tag_id,assigned_by) SELECT id,$4::uuid,'manual' FROM a WHERE h%5=0
				UNION ALL SELECT id,$6::uuid,CASE WHEN h%3=0 THEN 'manual' ELSE 'system' END FROM a WHERE h%6<4)
			INSERT INTO activity_tag_removals(activity_id,tag_id) SELECT id,$4::uuid FROM a WHERE h%5=1 UNION ALL SELECT id,$5::uuid FROM a WHERE h%3=1`,
			f.owner, have+1, n, tag, other, system)
		have = n
		for name, id := range ids {
			t.Run(fmt.Sprintf("%d %s", n, name), func(t *testing.T) {
				counts := appCounts{evaluated: min(n, 500), matched: min(n, 500) / 2}
				if name == "else branch" {
					counts.otherwise = counts.evaluated - counts.matched
				}
				f.compareWithApp(t, id, "", database.ActivityRuleFilter{}, counts)
			})
		}
	}
	// Activity i starts i hours after midnight of March 1.
	for _, tc := range []struct {
		from, to, sport string
		counts          appCounts
	}{
		{"2026-03-02", "2026-03-03", "", appCounts{48, 24, 0}},
		{"2026-03-02", "", "running", appCounts{239, 239, 0}},
		{"", "2026-03-01", "cycling", appCounts{12, 0, 0}},
		{"2027-01-01", "", "", appCounts{}},
	} {
		filter, err := database.ParseActivityRuleFilter(tc.from, tc.to, tc.sport)
		if err != nil {
			t.Fatal(err)
		}
		args := map[string]string{}
		for key, value := range map[string]string{"since": tc.from, "until": tc.to, "sport_type": tc.sport} {
			if value != "" {
				args[key] = value
			}
		}
		raw, _ := json.Marshal(args)
		t.Run(string(raw), func(t *testing.T) {
			f.compareWithApp(t, ids["several effects"], `,"filter":`+string(raw), filter, tc.counts)
		})
	}
}

// appCounts are the decisions the app does not report.
type appCounts struct{ evaluated, matched, otherwise int }

func (f rulePreviewFixture) compareWithApp(t *testing.T, id, options string, filter database.ActivityRuleFilter, counts appCounts) {
	f.t = t
	app := func(offset, limit int) map[string]any {
		out, err := automation.SimulateSavedRulesWithOptions(f.account(t.Context()), f.db, f.owner, id, false, offset, limit, automation.ApplyOptions{Filter: filter})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	number := func(v any) int { n, _ := v.(float64); return int(n) }
	all := app(0, 500)
	executable := 0
	for _, match := range all["matches"].([]map[string]any) {
		for _, hit := range match["rules"].([]map[string]any) {
			if hit["suppressed"] == false {
				executable++
				break
			}
		}
	}
	total := all["total_matches"].(int)
	t.Logf("%d reported, %d executable, %d removals", total, executable, all["suppressed_tag_removals_total"])
	for _, offset := range []int{0, 7, max(total-3, 0)} {
		want := app(offset, 10)
		got := f.mustEffects(id, fmt.Sprintf(`,"limit":10,"offset":%d`, offset)+options)
		for key, appKey := range map[string]string{"total_activities": "total_activities", "total_evaluated": "scanned_activities", "total_matches": "total_matches",
			"suppressed_tag_removals_total": "suppressed_tag_removals_total", "suppressed_tag_removal_activities_total": "suppressed_tag_removal_activities_total",
			"kept_manual_values_total": "kept_manual_values_total"} {
			if number(got[key]) != want[appKey].(int) {
				t.Errorf("%s = %v, app has %v", key, got[key], want[appKey])
			}
		}
		if got["scan_capped"] != want["scan_capped"] || got["truncated"] != want["truncated"] || number(got["total_executable"]) != executable ||
			number(got["total_evaluated"]) != counts.evaluated || number(got["condition_matched"]) != counts.matched || number(got["else_matched"]) != counts.otherwise ||
			number(got["total_matched"]) != counts.matched+counts.otherwise || number(got["no_match"]) != counts.evaluated-counts.matched-counts.otherwise || number(got["skipped"])+number(got["invalid"]) != 0 {
			t.Errorf("offset %d: totals %v, want %d executable, app %v", offset, got, executable, want)
		}
		matches, examples := want["matches"].([]map[string]any), got["examples"].([]any)
		if len(matches) != len(examples) {
			t.Fatalf("%d examples, app has %d", len(examples), len(matches))
		}
		for i, match := range matches {
			example := examples[i].(map[string]any)
			var hits []map[string]any
			for _, raw := range example["effects"].([]any) {
				e := raw.(map[string]any)
				hit := map[string]any{"rule_name": "Private name", "action": e["action"], "suppressed": e["suppressed"]}
				if e["tag"] != nil {
					hit["action"] = e["action"].(string) + ": " + e["tag"].(string)
				}
				for _, key := range []string{"area", "counts", "retracted_field", "reason"} {
					if e[key] != nil {
						hit[key] = e[key]
					}
				}
				hits = append(hits, hit)
			}
			// The app shows the day in the time zone of the server.
			hours, _ := strconv.Atoi(strings.TrimPrefix(example["title"].(string), "Ride "))
			day := time.Date(2026, 3, 1, hours, 0, 0, 0, time.UTC).Format(time.DateOnly)
			if example["activity_id"] != match["activity_id"] || example["title"] != match["activity_title"] || example["day_utc"] != day || !reflect.DeepEqual(hits, match["rules"]) {
				t.Fatalf("example %v\napp %v", example, match)
			}
		}
	}
}

func TestRuleEffectsTotals(t *testing.T) {
	f := newRuleEffectsFixture(t)
	tag := insertActivityToolTag(t, f.seed, f.owner, "For\u202eest\n")
	activity := insertActivityToolActivity(t, f.seed, f.owner, "Test run")
	check := func(actions string, reported, executable, removals int, want ...string) map[string]any {
		t.Helper()
		out := f.mustEffects(f.store(onRunning, `[`+actions+`]`, ""), "")
		if out["total_matched"] != float64(1) || out["total_matches"] != float64(reported) || out["total_executable"] != float64(executable) || out["suppressed_tag_removals_total"] != float64(removals) || out["suppressed_tag_removal_activities_total"] != float64(min(removals, 1)) {
			t.Fatalf("%s: %v", actions, out)
		}
		row := out["examples"].([]any)[0].(map[string]any)
		var got []string
		for _, raw := range row["effects"].([]any) {
			e := raw.(map[string]any)
			got = append(got, fmt.Sprint(e["action"], " ", e["tag"], " ", e["suppressed"], " ", e["reason"]))
		}
		if row["activity_id"] != activity || row["branch_type"] != "if" || !reflect.DeepEqual(got, want) {
			t.Fatalf("%v, want %q", row, want)
		}
		return out
	}
	// Both can run and leave everything as it was.
	check(tagAction("add_tag", tag)+","+tagAction("remove_tag", tag), 1, 1, 0, "add_tag For est false <nil>", "remove_tag For est false <nil>")
	f.exec(`INSERT INTO activity_tag_removals(activity_id,tag_id) VALUES($1,$2)`, activity, tag)
	check(tagAction("add_tag", tag), 1, 0, 1, "add_tag For est true removed_by_user")
	check(tagAction("add_tag", tag)+`,{"action":"set_name","params":{"template":"private-text"}}`, 1, 1, 1, "add_tag For est true removed_by_user", "set_name <nil> false <nil>")
	f.exec(`UPDATE activities SET manual_fields='{exclude_from_records}' WHERE id=$1`, activity)
	kept := check(`{"action":"set_counting","params":{"areas":["records","load"],"counts":false}}`, 1, 1, 0, "set_counting <nil> false <nil>", "set_counting <nil> true set_by_hand")
	if kept["kept_manual_values_total"] != float64(1) {
		t.Fatal(kept)
	}
	check(tagAction("add_tag", uuid.NewString()), 1, 0, 0, "add_tag <nil> true missing_target")
	out := check(`{"action":"webhook","params":{"url":"https://private-text.example/x"}}`, 1, 0, 0, "webhook <nil> true external_suppressed")
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), "private-text") || strings.Contains(string(raw), "Private name") {
		t.Fatal(string(raw))
	}
	// The only action that can run comes last. A shortened list would hide it.
	many := f.mustEffects(f.store(onRunning, `[`+strings.Repeat(tagAction("add_tag", tag)+",", 12)+`{"action":"set_name","params":{"template":"x"}}]`, ""), "")
	row := many["examples"].([]any)[0].(map[string]any)
	if row["effects"] != nil || row["effects_truncated"] != true || row["effects_total"] != float64(13) || row["effects_executable"] != float64(1) || many["total_executable"] != float64(1) || many["details_limited"] != true || many["suppressed_tag_removals_total"] != float64(12) {
		t.Fatal(many)
	}
	var stored string
	if err := f.seed.QueryRow(t.Context(), `SELECT string_agg(args::text||result_detail::text,' ') FROM agent_audit_log WHERE user_id=$1`, f.owner).Scan(&stored); err != nil || strings.Contains(stored, "private-text") || !strings.Contains(stored, `"view": "effects"`) {
		t.Fatalf("audit %s: %v", stored, err)
	}
}

func TestRuleEffectsUncheckable(t *testing.T) {
	f := newRuleEffectsFixture(t)
	tag := insertActivityToolTag(t, f.seed, f.owner, "Forest")
	add := `[` + tagAction("add_tag", tag) + `]`
	old := func(value string) string { return `{"field":"time_of_day","op":"in","value":["morgen"` + value + `]}` }
	for _, n := range []int{0, 1} {
		if n == 1 {
			insertActivityToolActivity(t, f.seed, f.owner, "Test run")
		}
		for name, tc := range map[string]struct{ conditions, actions, reason string }{
			"old time":              {`[` + old("") + `]`, add, "legacy_time_of_day"},
			"missing tag condition": {`[{"field":"has_tag","op":"eq","value":"` + uuid.NewString() + `"}]`, add, "invalid_reference"},
			"valid":                 {onRunning, add, ""},
			"unknown field":         {`[{"field":"unknown","op":"eq","value":1}]`, add, "error"},
			"later value":           {`[` + old(`,"unknown"`) + `]`, add, "error"},
			"later action":          {`[` + old("") + `]`, `[{"action":"add_tag","params":{}}]`, "error"},
		} {
			out, err := f.effects(f.store(tc.conditions, tc.actions, ""), "")
			if tc.reason == "error" {
				if out != nil || err == nil {
					t.Errorf("%d %s: %v", n, name, out)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			reason, _ := out["reason"].(string)
			skipped := 0
			if tc.reason != "" {
				skipped = n
			}
			if reason != tc.reason || out["skipped"] != float64(skipped) || out["total_evaluated"] != float64(n) || out["no_match"] != float64(0) || out["total_matches"] != float64(n-skipped) || out["filter"] == nil {
				t.Errorf("%d %s: %v", n, name, out)
			}
		}
	}
	pending := insertActivityToolActivity(t, f.seed, f.owner, "Unfinished import")
	f.exec(`UPDATE activities SET import_pending_hash='unfinished' WHERE id=$1`, pending)
	if out := f.mustEffects(f.store(onRunning, add, ""), ""); out["skipped"] != float64(1) || out["total_matched"] != float64(1) || out["total_matches"] != float64(1) || out["reason"] != "source_unavailable" {
		t.Errorf("one recording without its sources: %v", out)
	}
	f.exec(`DELETE FROM activities WHERE id=$1`, pending)
	manual := f.store(`[]`, `[]`, "indoor_sync")
	if out := f.mustEffects(manual, ""); out["reason"] != "not_manual" || out["total_matched"] != nil || out["total_matches"] != nil || out["examples"] != nil {
		t.Errorf("not applicable by hand: %v", out)
	}
	rule := f.store(onRunning, add, "")
	before := f.mustEffects(rule, "")
	f.exec(`UPDATE automation_rules SET is_active=false,version=version+1,conditions='[{"field":"sport_type","op":"eq","value":"cycling"}]' WHERE id=$1`, rule)
	after := f.mustEffects(rule, "")
	if before["is_active"] != true || before["assumes_active"] != nil || before["total_matches"] != float64(1) ||
		after["is_active"] != false || after["assumes_active"] != true || after["total_matches"] != float64(0) || after["rule_version"] == before["rule_version"] {
		t.Errorf("before %v\nafter %v", before, after)
	}
}

func TestRuleEffectsArguments(t *testing.T) {
	id := uuid.NewString()
	for args, ok := range map[string]bool{
		`{"rule_id":"` + id + `","view":"effects","limit":2,"offset":1,"filter":{"since":"2026-03-01"}}`: true,
		`{"rule_id":"` + id + `","view":"conditions","sample_size":20}`:                                  true,
		`{"rule_body":` + sampleBody + `,"view":"conditions"}`:                                           true,
		`{"rule_body":` + sampleBody + `,"view":"effects"}`:                                              false,
		`{"rule_id":"` + id + `","view":"effects","sample_size":50}`:                                     false,
		`{"rule_id":"` + id + `","view":"private-text"}`:                                                 false,
		`{"rule_id":"` + id + `","view":""}`:                                                             false,
		`{"rule_id":"` + id + `","view":null}`:                                                           false,
	} {
		_, _, err := decodeDryRunRuleArgs(json.RawMessage(args))
		if (err == nil) != ok || err != nil && strings.Contains(err.Error(), "private") {
			t.Errorf("%s: %v", args, err)
		}
		if public := string(agent.PublicRulePreviewArgs(json.RawMessage(args))); strings.Contains(public, "private") || ok != strings.Contains(public, `"view"`) {
			t.Errorf("%s shown as %s", args, public)
		}
	}
}

// sqlLog collects the statements of a pool.
type sqlLog struct{ statements []string }

func (l *sqlLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.statements = append(l.statements, data.SQL)
	return ctx
}
func (l *sqlLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Without the right to gear, nothing about it is read, and a rule that names
// gear anywhere is refused before it is evaluated.
func TestRuleEffectsWithoutGearRight(t *testing.T) {
	f := newRuleEffectsFixture(t)
	scopes := []agent.ReadScope{agent.ScopeActivities, agent.ScopeTags}
	f.gateway.Deps.Access = func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) {
		return &agent.AccessSettings{ReadScopes: scopes}, nil
	}
	log := &sqlLog{}
	cfg, err := pgxpool.ParseConfig(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Accounts.InstallReadonly(cfg); err != nil {
		t.Fatal(err)
	}
	traced := func(cfg *pgxpool.Config) *pgxpool.Pool {
		cfg.ConnConfig.Tracer = log
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	f.gateway.Deps.Readonly, f.db.Pool = traced(cfg), traced(f.db.Pool.Config())
	readsGear := func() (found []string) {
		for _, sql := range log.statements {
			if strings.Contains(sql, "FROM gear") || strings.Contains(sql, "activity_gear_assignments") || strings.Contains(sql, "workshop_assignment_reviews") {
				found = append(found, sql)
			}
		}
		return found
	}
	tag := insertActivityToolTag(t, f.seed, f.owner, "Forest")
	activity := insertActivityToolActivity(t, f.seed, f.owner, "Own title")
	f.exec(`UPDATE activities SET title_is_manual=true WHERE id=$1`, activity)
	rule := f.store(onRunning, `[`+tagAction("add_tag", tag)+`,{"action":"set_name","params":{"template":"x"}}]`, "")
	out := f.mustEffects(rule, "")
	effects := out["examples"].([]any)[0].(map[string]any)["effects"].([]any)
	if effects[1].(map[string]any)["reason"] != "manual_title" || out["total_executable"] != float64(1) {
		t.Errorf("title protection lost: %v", out)
	}
	if found := readsGear(); len(found) != 0 {
		t.Errorf("read gear: %q", found)
	}
	// With the right, open proposals are read on the application pool.
	scopes = append(scopes, agent.ScopeGear)
	f.mustEffects(rule, "")
	if found := readsGear(); len(found) == 0 {
		t.Error("the log misses reads of gear")
	}
	scopes = scopes[:2]
	gear := `{"action":"set_gear","params":{"gear_id":"` + uuid.NewString() + `"}}`
	branches := f.store(`[]`, `[]`, "")
	f.exec(`UPDATE automation_rules SET branches=$2 WHERE id=$1`, branches,
		`[{"type":"if","condition_groups":[{"logic":"and","conditions":`+onRunning+`}],"actions":[`+tagAction("add_tag", tag)+`]},{"type":"else","actions":[`+gear+`]}]`)
	template := f.store(onRunning, `[{"action":"set_name","params":{"template":"{gear_name}"}}]`, "")
	for _, id := range []string{branches, template, f.store(onRunning, `[`+gear+`]`, "")} {
		out, err := f.effects(id, "")
		if _, denied := errors.AsType[*agent.AccessDeniedError](err); !denied || out != nil {
			t.Errorf("rule on gear: %v, %v", out, err)
		}
	}
}

func TestRuleEffectsOfAnotherAccount(t *testing.T) {
	f := newRuleEffectsFixture(t)
	foreign := newRulePreviewFixture(t)
	_, missing := f.effects(uuid.NewString(), "")
	out, err := f.effects(foreign.rule, "")
	if missing == nil || err == nil || err.Error() != missing.Error() || out != nil {
		t.Fatalf("%v, %v; want %v", out, err, missing)
	}
	reads := bindRulePreviewReads(f.gateway.Deps, f.owner)
	if _, err := reads.previewReads.TagRemovals(f.account(t.Context()), nil, foreign.owner, []string{foreign.activity}); err == nil {
		t.Error("read the tags of another account")
	}
	if err := reads.previewReads.OwnClimbs(f.account(t.Context()), nil, foreign.owner, nil); err == nil {
		t.Error("read the climbs of another account")
	}
}

// Both views of a rule on climbs leave out the climbs ridden in a lift. The
// restricted role of the preview may not read the lifts.
func TestRulePreviewLeavesLiftsOutOfClimbs(t *testing.T) {
	f := newRuleEffectsFixture(t)
	activity := insertActivityToolActivity(t, f.seed, f.owner, "Lift day")
	f.exec(`UPDATE activities SET ended_at=started_at+interval '10 minutes',elapsed_time_s=600 WHERE id=$1`, activity)
	var start time.Time
	if err := f.seed.QueryRow(t.Context(), `SELECT started_at FROM activities WHERE id=$1`, activity).Scan(&start); err != nil {
		t.Fatal(err)
	}
	points := make([]model.StreamPoint, 121)
	for i := range points {
		points[i] = model.StreamPoint{Time: start.Add(time.Duration(i) * 5 * time.Second), DistanceM: new(float64(i) * 15), AltitudeM: new(1000 + float64(i)*3)}
	}
	if err := (&database.DB{Pool: f.seed}).InsertStreams(t.Context(), activity, points); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO activity_climbs(activity_id,climb_number,start_distance_m,end_distance_m,length_m,elevation_gain_m,avg_gradient_pct,max_gradient_pct,category)
		VALUES($1,1,0,1800,1800,360,20,20,'2')`, activity)
	f.exec(`INSERT INTO activity_lift_candidates(activity_id,started_at,ended_at,duration_s,ascent_m,descent_m,distance_m,confidence,confirmed)
		VALUES($1,$2,$3,600,360,0,1800,'high',true)`, activity, start, start.Add(10*time.Minute))
	f.exec(`UPDATE activities SET lift_count=1 WHERE id=$1`, activity)
	rule := f.store(`[{"field":"climb_count","op":"eq","value":0}]`, `[`+tagAction("add_tag", insertActivityToolTag(t, f.seed, f.owner, "No climb"))+`]`, "")
	f.rule = rule
	out := f.finish(f.start(t.Context(), f.request(uuid.NewString(), "conditions")))
	if sample, _ := out.value.(map[string]any); out.err != nil || sample["total_matched"] != 1.0 {
		t.Errorf("conditions: %v, %v; want one match", out.value, out.err)
	}
	if effects, err := f.effects(rule, ""); err != nil || effects["total_matches"] != 1.0 {
		t.Errorf("effects: %v, %v; want one match", effects, err)
	}
}

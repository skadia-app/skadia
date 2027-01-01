package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const bulkTag, bulkGear, bulkRecompute = "bulk_tag_activities", "batch_set_activity_gear", "start_recompute_activities"

// selectionProcesses are two API processes whose user has a tag and a gear for
// changes to many recordings.
type selectionProcesses struct {
	*boundProcesses
	t         *testing.T
	tag, gear string
}

func newSelectionProcesses(t *testing.T) *selectionProcesses {
	t.Helper()
	p := newBoundProcesses(t)
	RegisterActivityTools(p.a.Registry)
	for _, tool := range []*Tool{BatchSetActivityGearTool(), StartRecomputeActivitiesTool()} {
		if _, ok := p.a.Registry.Get(tool.Name); !ok {
			registerWorking(p.a.Registry, tool)
		}
	}
	cfg, err := pgxpool.ParseConfig(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.accounts.InstallReadonly(cfg); err != nil {
		t.Fatal(err)
	}
	reader, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	p.a.Deps.Readonly, p.b.Deps.Readonly = reader, reader
	f := &selectionProcesses{boundProcesses: p, t: t, tag: insertActivityToolTag(t, p.setup, p.user, "Sample")}
	f.gear = gearToolFixture{pool: p.setup, userID: p.user}.insertGear(t, "Bike", "bike", "bike", false)
	f.allowWrites(bulkTag, bulkGear, bulkRecompute)
	return f
}

func (f *selectionProcesses) allowWrites(tools ...string) {
	f.t.Helper()
	access := database.AgentAccess{ReadScopes: []string{"activities", "gear"}, WriteEnabled: true, AllowedWriteTools: tools}
	if err := (&database.DB{Pool: f.setup}).SaveAssistantAccess(f.t.Context(), f.user, access); err != nil {
		f.t.Fatal(err)
	}
}

// many inserts n recordings, one minute apart, newest first.
func (f *selectionProcesses) many(n int) (ids []string) {
	f.t.Helper()
	rows, err := f.setup.Query(f.t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,distance_m)
		SELECT $1,'cycling',now()-i*interval '1 minute',10000 FROM generate_series(1,$2) i RETURNING id::text`, f.user, n)
	if err != nil {
		f.t.Fatal(err)
	}
	var id string
	for rows.Next() {
		if err := rows.Scan(&id); err != nil {
			f.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	if n >= 1000 {
		// Without current statistics the planner still expects an empty table.
		f.exec(f.t, `ANALYZE activities`)
	}
	return ids
}

func (f *selectionProcesses) ref(selection string) string {
	f.t.Helper()
	return previewRef(f.t, f.a.Deps, f.user, f.session, selection)
}

func (f *selectionProcesses) args(tool, ref string) string {
	switch tool {
	case bulkTag:
		return fmt.Sprintf(`{"selection_ref":%q,"tag_name":"Sample","mode":"add"}`, ref)
	case bulkGear:
		return fmt.Sprintf(`{"selection_ref":%q,"gear_id":%q,"role_key":"primary"}`, ref, f.gear)
	}
	return fmt.Sprintf(`{"selection_ref":%q,"scope":["lift_stats"]}`, ref)
}

func (f *selectionProcesses) change(id, tool, args string) agent.ToolRuntimeRequest {
	return agent.ToolRuntimeRequest{UserID: f.user, SessionID: f.session, ToolCallID: id, ToolName: tool, Args: json.RawMessage(args)}
}

// refused sends a change that must not take a slot.
func (f *selectionProcesses) refused(call agent.ToolRuntimeRequest) error {
	f.t.Helper()
	sink := &toolsCaptureSink{}
	got, err := f.b.Execute(f.t.Context(), call, sink)
	if err == nil || len(sink.events) != 0 {
		f.t.Errorf("%s %s was accepted: %+v %v", call.ToolName, call.Args, got, sink.events)
	}
	var slots int
	if err := f.setup.QueryRow(f.t.Context(), `SELECT count(*) FROM agent_audit_log WHERE session_id=$1 AND tool_call_id=$2`, call.SessionID, call.ToolCallID).Scan(&slots); err != nil || slots != 0 {
		f.t.Errorf("%s left %d entries: %v", call.ToolName, slots, err)
	}
	return err
}

// saved runs a change that the user confirms.
func (f *selectionProcesses) saved(call agent.ToolRuntimeRequest) agent.ToolRuntimeResult {
	f.t.Helper()
	event, _, done := f.runCall(f.t, f.t.Context(), call)
	f.confirm(f.t, call.ToolCallID, event)
	got := <-done
	if got.Outcome != agent.OutcomeSucceeded {
		f.t.Fatalf("%s: %+v", call.ToolName, got)
	}
	return got
}

func TestSelectionPreviewRefusesInvalidInput(t *testing.T) {
	f := newActivityFixture(t)
	own := insertActivityToolActivity(t, f.pool, f.userID, "Run")
	foreign := insertActivityToolActivity(t, f.pool, f.insertUser(t), "Private")
	many := idList(slices.Repeat([]string{own}, maxBulkTagActivityIDs+1)...)
	for _, tc := range []struct{ args, want string }{
		{`{"activity_ids":[]}`, "activity_ids"},
		{`{"activity_ids":["` + own + `","rejected"]}`, "activity_ids"},
		{`{"activity_ids":["` + own + `",""]}`, "activity_ids"},
		{`{"activity_ids":["` + strings.ReplaceAll(own, "-", "") + `"]}`, "activity_ids"},
		{`{"activity_ids":["{` + own + `}"]}`, "activity_ids"},
		{`{"activity_ids":["urn:uuid:` + own + `"]}`, "activity_ids"},
		{`{"activity_ids":` + many + `}`, "activity_ids"},
		{`{"activity_ids":["` + own + `","` + uuid.NewString() + `"]}`, "unknown or unavailable"},
		// Missing and foreign recordings read the same, and come first.
		{`{"activity_ids":["` + own + `","` + foreign + `"],"sport_type":"swimming"}`, "unknown or unavailable"},
		{`{"activity_ids":["` + own + `"],"sport_type":"swimming"}`, "excluded by the selection filters"},
		{`{"country_codes":[]}`, "country_codes"},
		{`{"country_codes":["DE","rejected","FR"]}`, "country_codes"},
		{`{"country_codes":["DE"," F"]}`, "country_codes"},
		{`{"country_codes":["DE","ÄÖ"]}`, "country_codes"},
		{`{"country_codes":"DE"}`, "country_codes"},
		{`{"days":0}`, "days"},
		{`{"days":1.5}`, "days"},
		{`{"days":null}`, "days"},
		{`{"days":1e30}`, "days"},
		{`{"date_from":null}`, "date_from"},
		{`{"date_from":"0000-01-01"}`, "date_from"},
		{`{"date_from":"2026-02-30"}`, "date_from"},
		{`{"date_from":"2026-02-02","date_to":"2026-02-01"}`, "date_to"},
		{`{"min_distance_km":-1}`, "min_distance_km"},
		{`{"min_distance_km":2,"max_distance_km":1}`, "min_distance_km"},
		{`{"max_distance_km":1e306}`, "max_distance_km"},
		{`{"min_distance_km":1e999999}`, "min_distance_km"},
		{`{"sample_size":0}`, "sample_size"},
		{`{"sample_size":51}`, "sample_size"},
		{`{"sub_type":"  "}`, "sub_type"},
		{`{"gear_id":"rejected"}`, "gear_id"},
		{`{"sport_query":"rejected"}`, "sport_query"},
		{`{"rejected":true}`, "unknown field"},
		{`{"country_codes":["DE"],"consent":true}`, "unknown field"},
	} {
		_, err := runSelectionPreview(t, f.deps, f.userID, uuid.NewString(), tc.args)
		inputErr, ok := errors.AsType[agent.ToolInputError](err)
		if short := tc.args[:min(len(tc.args), 90)]; !ok || !strings.Contains(inputErr.Error(), tc.want) || strings.Contains(inputErr.Error(), "rejected") {
			t.Errorf("%s: %v, want an input error about %s", short, err, tc.want)
		}
	}
}

func TestSelectionPreviewCriteria(t *testing.T) {
	f := newActivityFixture(t)
	recent := insertActivityToolActivity(t, f.pool, f.userID, "Recent")
	old := insertActivityToolActivity(t, f.pool, f.userID, "Old")
	f.exec(t, `UPDATE activities SET started_at=now()-interval '90 days', sport_type='cycling', sub_type='', visited_country_codes='{DE,FR}' WHERE id=$1`, old)
	f.exec(t, `UPDATE activities SET sub_type='trail', visited_country_codes='{DE}', is_indoor=true WHERE id=$1`, recent)
	day := func(back int) string { return calendar.Day(time.Now()).AddDate(0, 0, -back).Format(time.DateOnly) }
	for _, tc := range []struct {
		args     string
		ids      []string
		ref      bool
		criteria map[string]any
	}{
		// Nothing was selected: the recent recordings only help to find a criterion.
		{`{}`, []string{recent}, false, map[string]any{"days": 30.0, "default_days_applied": true}},
		{`{"all_history":false,"title_search":"  ","date_to":" "}`, []string{recent}, false, map[string]any{"days": 30.0, "default_days_applied": true}},
		{`{"all_history":true}`, []string{recent, old}, true, map[string]any{"all_history": true}},
		{`{"country_codes":["fr","DE","De"]}`, []string{recent}, true, map[string]any{"country_codes": []any{"DE", "FR"}, "days": 30.0, "default_days_applied": true}},
		{`{"country_codes":["fr"]}`, nil, false, map[string]any{"country_codes": []any{"FR"}, "days": 30.0, "default_days_applied": true}},
		{`{"country_codes":["fr"],"all_history":true}`, []string{old}, true, map[string]any{"country_codes": []any{"FR"}, "all_history": true}},
		{`{"sub_type":"","all_history":true}`, []string{old}, true, map[string]any{"sub_type": "", "all_history": true}},
		{`{"is_indoor":false,"all_history":true}`, []string{old}, true, map[string]any{"is_indoor": false, "all_history": true}},
		{`{"activity_ids":[" ` + strings.ToUpper(old) + ` ","` + old + `"]}`, []string{old}, true, map[string]any{"activity_ids": []any{old}}},
		// Time bounds count for named recordings as well and replace the history.
		{`{"activity_ids":["` + recent + `"],"all_history":true,"days":7}`, []string{recent}, true, map[string]any{"activity_ids": []any{recent}, "days": 7.0}},
		{`{"date_to":"` + day(30) + `"}`, []string{old}, true, map[string]any{"date_to": day(30)}},
		{`{"date_from":"0001-01-01","date_to":"9999-12-31"}`, []string{recent, old}, true, map[string]any{"date_from": "0001-01-01", "date_to": "9999-12-31"}},
		// The last days and the bounds have no day in common.
		{`{"days":7,"date_to":"` + day(30) + `"}`, nil, false, map[string]any{"days": 7.0, "date_to": day(30)}},
	} {
		got := previewSelection(t, f.deps, f.userID, uuid.NewString(), tc.args)
		samples, _ := got["sample_activities"].([]any)
		var ids []string
		for _, s := range samples {
			ids = append(ids, s.(map[string]any)["id"].(string))
		}
		criteria, _ := got["criteria"].(map[string]any)
		if span, given := got["effective_range"]; given != (criteria["days"] != nil) || given && (span == nil) != strings.Contains(tc.args, `"days":7,"date_to"`) {
			t.Errorf("%s: effective range %v", tc.args, span)
		}
		if got["count"] != float64(len(tc.ids)) || !slices.Equal(ids, tc.ids) || !reflect.DeepEqual(criteria, tc.criteria) {
			t.Errorf("%s: %v", tc.args, got)
		}
		if _, ref := got["selection_ref"]; ref != tc.ref || got["executable"] != tc.ref || (got["note"] == SelectionNote) != tc.ref || (got["note"] == noteNoCriteria) != (!tc.ref && got["count"] != 0.0) || got["selection"] != nil {
			t.Errorf("%s: reference %v, executable %v, internal part %v", tc.args, got["selection_ref"], got["executable"], got["selection"])
		}
	}
}

func TestSelectionDaysAreLocalAndFixed(t *testing.T) {
	f := newActivityFixture(t)
	early := insertActivityToolActivity(t, f.pool, f.userID, "Before midnight")
	late := insertActivityToolActivity(t, f.pool, f.userID, "After midnight")
	f.exec(t, `UPDATE activities SET timezone='Asia/Tokyo', started_at=CASE WHEN id=$2 THEN '2026-05-09 14:59:59Z' ELSE '2026-05-09 15:00:00Z' END::timestamptz WHERE user_id=$1`, f.userID, early)
	if got := selectRecordings(t, f.deps, f.userID, `{"date_from":"2026-05-10","date_to":"2026-05-10"}`); !slices.Equal(got.IDs, []string{late}) {
		t.Errorf("local day: %v", got)
	}
	reference := referenceTo(t, f.deps, f.userID, `{"date_from":"2026-05-10","date_to":"2026-05-10"}`)
	// A corrected zone moves the other recording into the day.
	f.exec(t, `UPDATE activities SET timezone='Pacific/Auckland' WHERE id=$1`, early)
	if _, err := reference.readBound(t.Context(), f.deps, f.userID); err != errSelectionChanged {
		t.Errorf("a corrected zone went unnoticed: %v", err)
	}

	args, err := decodePreviewSelection(json.RawMessage(`{"days":2,"date_from":"2026-05-01"}`))
	if err != nil {
		t.Fatal(err)
	}
	on := func(date string) func() (time.Time, error) {
		return func() (time.Time, error) { return time.Parse(time.DateOnly, date) }
	}
	selection, err := prepareActivitySelection(args.activitySelectionCriteria, on("2026-05-10"))
	if err != nil {
		t.Fatal(err)
	}
	response := selectionPreview{selection: selection}.response()
	if response["effective_range"] != (calendar.Range{From: "2026-05-09", To: "2026-05-10"}) || response["criteria"].(map[string]any)["days"] != 2 {
		t.Errorf("response %v", response)
	}
	// The change on the next day still means the days of the preview.
	detail, _ := json.Marshal(map[string]any{storedSelectionKey: selection.stored(selectedRecordings{Count: 1, IDs: []string{late}})})
	completed := time.Date(2026, 5, 11, 0, 0, 1, 0, time.UTC)
	kept := referenceFrom(&database.AgentAuditRow{Args: json.RawMessage(`{"days":2,"date_from":"2026-05-01"}`), ResultDetail: detail, CompletedAt: &completed})
	if kept == nil || kept.selection.dates != (calendar.Range{From: "2026-05-09", To: "2026-05-10"}) || !kept.expires.Equal(completed.Add(5*time.Minute)) {
		t.Errorf("kept %+v", kept)
	}

	broken := func() (time.Time, error) { return time.Time{}, errors.New("no account day") }
	for raw, fails := range map[string]bool{
		`{}`: true, `{"days":1}`: true, `{"country_codes":["DE"]}`: true,
		`{"all_history":true}`: false, `{"date_to":"2026-05-10"}`: false, `{"activity_ids":["` + late + `"]}`: false,
	} {
		args, _ := decodePreviewSelection(json.RawMessage(raw))
		if _, err := prepareActivitySelection(args.activitySelectionCriteria, broken); (err != nil) != fails {
			t.Errorf("%s without an account day: %v", raw, err)
		}
	}
}

func TestSelectionLimitOfAChange(t *testing.T) {
	f := newSelectionProcesses(t)
	f.many(maxBulkTagActivityIDs)
	const all = `{"sport_type":"cycling","sample_size":50}`
	got := previewSelection(t, f.a.Deps, f.user, f.session, all)
	if got["count"] != 5000.0 || got["sample_count"] != 50.0 || got["truncated"] != true || got["executable"] != true {
		t.Fatalf("preview: count %v, samples %v", got["count"], got["sample_count"])
	}
	ref := got["selection_ref"].(string)
	action, err := f.a.PrepareAction(f.ctx(t.Context()), f.confirmable("full", bulkTag, f.args(bulkTag, ref)))
	if err != nil || action.Impact.Objects != 5000 {
		t.Fatalf("change of 5,000: %+v %v", action, err)
	}
	f.many(1)
	if got := previewSelection(t, f.a.Deps, f.user, f.session, all); got["count"] != 5001.0 || got["executable"] != false || got["selection_ref"] != nil || got["note"] != noteTooMany {
		t.Errorf("over the limit: count %v, reference %v", got["count"], got["selection_ref"])
	}
	if err := f.refused(f.change("late", bulkTag, f.args(bulkTag, ref))); err != errSelectionChanged {
		t.Errorf("a grown selection: %v", err)
	}
}

func (f *selectionProcesses) confirmable(id, tool, args string) ConfirmableActionRequest {
	return ConfirmableActionRequest{UserID: f.user, SessionID: f.session, ToolCallID: id, ToolName: tool, Args: json.RawMessage(args), Caller: CallerContext{Access: agent.Assistant(), Transport: "internal_chat"}}
}

func TestSelectionReferenceBelongsToItsSession(t *testing.T) {
	f := newSelectionProcesses(t)
	ids := f.many(3)
	named := `{"activity_ids":` + idList(ids...) + `}`
	db := &database.DB{Pool: f.setup}
	other, err := db.CreateSession(t.Context(), f.user)
	if err != nil {
		t.Fatal(err)
	}
	stranger := insertActivityToolUser(t, f.setup)
	entry := func(change string) string {
		ref := f.ref(named)
		id, _ := parseSelectionRef(ref)
		if change != "" {
			f.exec(t, `UPDATE agent_audit_log SET `+change+` WHERE id=$1`, id)
		}
		return ref
	}
	refs := map[string]string{
		"other session":     previewRef(t, f.a.Deps, f.user, other.ID, named),
		"other account":     entry(`user_id='` + stranger + `'`),
		"other tool":        entry(`tool_name='dry_run_rule'`),
		"unfinished":        entry(`result_status='pending'`),
		"failed":            entry(`result_status='error'`),
		"expired":           entry(`completed_at=now()-interval '5 minutes'`),
		"other version":     entry(`result_detail=jsonb_set(result_detail,'{selection,version}','2')`),
		"earlier preview":   entry(`result_detail=result_detail-'selection'`),
		"not executable":    entry(`result_detail=jsonb_set(result_detail,'{selection,executable}','false')`),
		"other request":     entry(`args='{"sport_type":"running"}'`),
		"unknown":           "s1:999999999999",
		"no number":         "s1:abc",
		"other spelling":    strings.Replace(f.ref(named), "s1:", "s1:0", 1),
		"without a version": strings.TrimPrefix(f.ref(named), "s1:"),
		"empty":             "",
	}
	for name, ref := range refs {
		for _, tool := range []string{bulkTag, bulkGear, bulkRecompute} {
			if err := f.refused(f.change(name, tool, f.args(tool, ref))); err != errNewPreviewNeeded {
				t.Errorf("%s, %s: %v", name, tool, err)
			}
		}
	}
	almost := entry(`completed_at=now()-interval '4 minutes 30 seconds'`)
	if _, err := f.b.PrepareAction(f.ctx(t.Context()), f.confirmable("in time", bulkTag, f.args(bulkTag, almost))); err != nil {
		t.Errorf("a reference in its last minute: %v", err)
	}
	// The same reference serves another change that the user asks for.
	if _, err := f.a.PrepareAction(f.ctx(t.Context()), f.confirmable("again", bulkGear, f.args(bulkGear, almost))); err != nil {
		t.Errorf("a second change: %v", err)
	}
}

// The end of a selection counts at the moment of the reservation, after every
// wait for the slot.
func TestSelectionExpiresWhileWaitingForTheSlot(t *testing.T) {
	f := newSelectionProcesses(t)
	f.many(2)
	req := f.confirmable("call", bulkTag, f.args(bulkTag, f.ref(`{"sport_type":"cycling"}`)))
	tool, _ := f.a.Registry.Get(bulkTag)
	ctx := f.ctx(t.Context())
	payload, expires, err := f.a.boundPayload(ctx, tool, req)
	if err != nil || time.Until(expires) > 5*time.Minute {
		t.Fatalf("payload until %v: %v", expires, err)
	}
	request, _ := tool.Bound.Request(req.Args)
	for name, tc := range map[string]struct {
		left time.Duration
		want error
	}{"in time": {time.Minute, nil}, "too late": {300 * time.Millisecond, errNewPreviewNeeded}} {
		req.ToolCallID = name
		tx := f.holdSlot(t, name)
		done := make(chan error, 1)
		go func() {
			_, _, err := f.a.reserveBoundWrite(ctx, tool, req, request, payload, time.Now().Add(tc.left), true)
			done <- err
		}()
		f.awaitSlotWaiter(t, tx)
		time.Sleep(350 * time.Millisecond)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != tc.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	var reserved []string
	if err := f.setup.QueryRow(t.Context(), `SELECT array_agg(tool_call_id) FROM agent_audit_log WHERE session_id=$1 AND tool_name=$2`, f.session, bulkTag).Scan(&reserved); err != nil || !slices.Equal(reserved, []string{"in time"}) {
		t.Errorf("reserved %v %v", reserved, err)
	}
}

func TestSelectionMustBeTheSameSet(t *testing.T) {
	for name, tc := range map[string]struct {
		sql  string
		same bool
	}{
		"other order":            {`UPDATE activities SET started_at=started_at-interval '1 day' WHERE id=$1`, true},
		"swap outside a sample":  {`WITH gone AS (DELETE FROM activities WHERE id=$1 RETURNING user_id) INSERT INTO activities(user_id,sport_type,started_at) SELECT user_id,'cycling',now()-interval '3 days' FROM gone`, false},
		"one no longer matches":  {`UPDATE activities SET sport_type='running' WHERE id=$1`, false},
		"one more matches":       {`INSERT INTO activities(user_id,sport_type,started_at) SELECT user_id,'cycling',now() FROM activities WHERE id=$1`, false},
		"other values, same set": {`UPDATE activities SET distance_m=1 WHERE id=$1`, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSelectionProcesses(t)
			ids := f.many(60)
			ref := f.ref(`{"sport_type":"cycling","sample_size":1}`)
			f.exec(t, tc.sql, ids[59])
			for _, tool := range []string{bulkTag, bulkGear} {
				call := f.change(tool, tool, f.args(tool, ref))
				if tc.same {
					if _, err := f.b.PrepareAction(f.ctx(t.Context()), f.confirmable(tool, tool, string(call.Args))); err != nil {
						t.Errorf("%s: %v", tool, err)
					}
				} else if err := f.refused(call); err != errSelectionChanged {
					t.Errorf("%s: %v", tool, err)
				}
			}
			if err := f.refused(f.change("recompute", bulkRecompute, f.args(bulkRecompute, ref))); err == nil || !strings.Contains(err.Error(), "explicit activity_ids") {
				t.Errorf("recompute of a filter: %v", err)
			}
		})
	}
}

// Both events must say what is agreed on, whatever the result card shows later.
func TestSelectionIsShownForConfirmation(t *testing.T) {
	f := newSelectionProcesses(t)
	ids := f.many(7)
	f.exec(t, `UPDATE activities SET visited_country_codes='{AT}' WHERE user_id=$1`, f.user)
	f.exec(t, `INSERT INTO activity_tags(activity_id,tag_id) SELECT id,$2 FROM activities WHERE user_id=$1 ORDER BY started_at DESC LIMIT 2`, f.user, f.tag)
	f.exec(t, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) SELECT user_id,id,$2,'primary','user' FROM activities WHERE user_id=$1`, f.user, f.gear)
	today := calendar.Day(time.Now())
	from, to := today.AddDate(0, 0, -29).Format(time.DateOnly), today.Format(time.DateOnly)
	filtered := map[string]any{"country_codes": []any{"AT"}, "date_from": from, "date_to": to}
	named := map[string]any{"activity_id_count": 7.0}
	store := agent.NewMemoryTrustStore()
	store.AddSession(f.user, f.session)
	store.SetMaxAutoConfirmSetting("auto_all")
	writeTrustRuntimeEnv{userID: f.user, sessionID: f.session, store: store}.setLevel(t, agent.TrustAutoAll)
	for n, tc := range []struct {
		tool, selection string
		want            map[string]any
	}{
		{bulkTag, `{"country_codes":["at"]}`, map[string]any{"criteria": filtered, "tag_name": "Sample", "mode": "add", "count": 7.0, "activity_count": 5.0, "unchanged": 2.0}},
		{bulkGear, `{"country_codes":["at"]}`, map[string]any{"criteria": filtered, "gear_id": f.gear, "gear_name": "Bike", "role_key": "primary", "activity_count": 7.0}},
		{bulkGear, `{"gear_id":"` + f.gear + `","all_history":true}`, map[string]any{"criteria": map[string]any{"gear_name": "Bike", "all_history": true}, "gear_id": f.gear, "gear_name": "Bike", "role_key": "primary", "activity_count": 7.0}},
		{bulkRecompute, `{"activity_ids":` + idList(ids...) + `}`, map[string]any{"criteria": named, "scope": []any{"lift_stats"}, "activity_count": 7.0, "gear_usage_may_change": true}},
	} {
		for _, automatic := range []bool{false, true} {
			if automatic && tc.tool == bulkRecompute {
				continue // It always asks.
			}
			id := fmt.Sprintf("%s-%d-%t", tc.tool, n, automatic)
			call := f.change(id, tc.tool, f.args(tc.tool, f.ref(tc.selection)))
			if automatic {
				call.WriteTrust = agent.NewWriteTrustTurn(store, f.user, f.session, trustTestModel)
			}
			event, _, done := f.runCall(t, t.Context(), call)
			if (event.Type == agent.EventToolAutoConfirmed) != automatic {
				t.Errorf("%s: event %s", id, event.Type)
			}
			if !automatic {
				f.b.Deps.Confirm.ResolveChat(f.ctx(t.Context()), f.user, f.session, agent.ChatAnswer{ToolCallID: id, ConfirmationID: event.ConfirmationID})
			}
			<-done
			raw, _ := json.Marshal(event.Preview)
			var got map[string]any
			_ = json.Unmarshal(raw, &got)
			samples, _ := got["sample_ids"].([]any)
			delete(got, "sample_ids")
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s shows\n%v, want\n%v", id, got, tc.want)
			}
			if len(samples) != 5 || slices.ContainsFunc(samples, func(s any) bool { return !slices.Contains(ids, s.(string)) }) {
				t.Errorf("%s: examples %v", id, samples)
			}
		}
	}
}

func TestSelectionIsFixedOnceReserved(t *testing.T) {
	f := newSelectionProcesses(t)
	ids := f.many(3)
	const tagged = `{"tag_name":"Sample","all_history":true}`
	f.exec(t, `INSERT INTO activity_tags(activity_id,tag_id) SELECT id,$2 FROM activities WHERE user_id=$1`, f.user, f.tag)
	remove := f.change("remove", bulkTag, fmt.Sprintf(`{"selection_ref":%q,"tag_name":"Sample","mode":"remove"}`, f.ref(tagged)))
	event, _, done := f.runCall(t, t.Context(), remove)
	f.many(1)
	f.exec(t, `UPDATE activities SET sport_type='running' WHERE id=$1`, ids[0])
	f.exec(t, `UPDATE agent_audit_log SET completed_at=completed_at-interval '10 minutes' WHERE session_id=$1 AND tool_name=$2`, f.session, previewSelectionTool)
	sink := &toolsCaptureSink{}
	if got, err := f.b.Execute(t.Context(), remove, sink); err != nil || got.ReasonCode != "in_progress" || len(sink.events) != 0 {
		t.Errorf("open change after the preview expired: %+v %v", got, err)
	}
	f.confirm(t, "remove", event)
	if got := <-done; got.Outcome != agent.OutcomeSucceeded || !strings.Contains(got.Summary, `"affected":3`) {
		t.Fatalf("remove: %+v", got)
	}
	// The change emptied its own selection. The same call still knows its outcome.
	got, err := f.b.Execute(t.Context(), remove, &toolsCaptureSink{})
	if err != nil || got.Source != agent.SourcePriorAction || !strings.Contains(got.Summary, `"affected":3`) {
		t.Errorf("repeat: %+v %v", got, err)
	}
	if again := previewSelection(t, f.b.Deps, f.user, f.session, tagged); again["count"] != 0.0 || again["selection_ref"] != nil {
		t.Errorf("new preview: %v", again)
	}
	other := remove
	other.Args = json.RawMessage(strings.Replace(string(remove.Args), `"remove"`, `"add"`, 1))
	if _, err := f.b.Execute(t.Context(), other, &toolsCaptureSink{}); !errors.Is(err, agent.ErrConfirmationConflict) {
		t.Errorf("other mode under the same call: %v", err)
	}
	other = remove
	other.ToolCallID = "new"
	if err := f.refused(other); err != errNewPreviewNeeded {
		t.Errorf("new call with an expired reference: %v", err)
	}
}

func TestBoundRecordingsMustAllExist(t *testing.T) {
	for _, tool := range []string{bulkTag, bulkGear, bulkRecompute} {
		t.Run(tool, func(t *testing.T) {
			f := newSelectionProcesses(t)
			ids := f.many(3)
			call := f.change("call", tool, f.args(tool, f.ref(`{"activity_ids":`+idList(ids...)+`}`)))
			event, _, done := f.runCall(t, t.Context(), call)
			f.exec(t, `DELETE FROM activities WHERE id=$1`, ids[1])
			f.confirm(t, "call", event)
			if got := <-done; got.Outcome == agent.OutcomeSucceeded {
				t.Errorf("result %+v", got)
			}
			var touched int
			if err := f.setup.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM activity_tags WHERE tag_id=$1)+(SELECT count(*) FROM activity_gear_assignments WHERE gear_id=$2)
				+(SELECT count(*) FROM background_jobs WHERE user_id=$3)`, f.tag, f.gear, f.user).Scan(&touched); err != nil || touched != 0 {
				t.Errorf("%d changes to the rest: %v", touched, err)
			}
			if status, _ := f.entry(t, "call"); status != "error" {
				t.Errorf("stored %s", status)
			}
		})
	}
}

// All recordings of an accepted recompute stay until the acceptance is saved.
func TestRecomputeHoldsItsRecordings(t *testing.T) {
	f := newSelectionProcesses(t)
	ids := f.many(3)
	tool, _ := f.a.Registry.Get(bulkRecompute)
	execute := tool.ExecuteWrite
	tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
		result, err := execute(ctx, d, user, args)
		for _, id := range ids {
			tx, beginErr := f.setup.Begin(ctx)
			if beginErr != nil {
				return nil, beginErr
			}
			_, _ = tx.Exec(ctx, `SET LOCAL lock_timeout='50ms'`)
			if _, held := tx.Exec(ctx, `DELETE FROM activities WHERE id=$1`, id); held == nil || !strings.Contains(held.Error(), "55P03") {
				t.Errorf("could delete a recording: %v", held)
			}
			_ = tx.Rollback(ctx)
		}
		*d.AfterCommit = nil // The process stops after the commit.
		return result, err
	}
	call := f.change("call", bulkRecompute, f.args(bulkRecompute, f.ref(`{"activity_ids":`+idList(ids...)+`}`)))
	got := f.saved(call)
	repeat, err := f.b.Execute(t.Context(), call, &toolsCaptureSink{})
	for _, summary := range []string{got.Summary, repeat.Summary} {
		if err != nil || !strings.Contains(summary, `"status":"accepted"`) || !strings.Contains(summary, "does not prove") || strings.Contains(summary, `"started"`) {
			t.Errorf("claims a start: %s %v", summary, err)
		}
	}
}

// Calls in the format of earlier versions only find what became of them.
func TestEarlierBulkCallsOnlyRepeat(t *testing.T) {
	f := newSelectionProcesses(t)
	ids := f.many(2)
	stored := func(id, tool, args, status string) {
		f.t.Helper()
		f.exec(t, `INSERT INTO agent_audit_log(user_id,session_id,tool_call_id,tool_name,args,result_status,result_detail,completed_at)
			VALUES($1,$2,$3,$4,$5::jsonb,$6,$7::jsonb,CASE WHEN $6<>'pending' THEN now()-interval '1 day' END)`, f.user, f.session, id, tool, args, status,
			`{"caller":{"transport":"internal_chat"},"interactive":true,"result":{"status":"started","activity_count":2,"job_id":"`+uuid.NewString()+`"}}`)
	}
	upper := strings.ToUpper(ids[0])
	tagCall := `{"tag_name":" Gone ","mode":"add","selection":{"activity_ids":["` + upper + `","` + ids[1] + `","` + ids[0] + `"]}}`
	tagEntry := `{"tag_name":"Gone","mode":"add","selection":{"activity_ids":` + idList(ids...) + `},"prepared":true,"prepared_tag_id":"` + uuid.NewString() +
		`","prepared_activity_ids":` + idList(ids...) + `,"prepared_count":2,"prepared_criteria":{}}`
	gearCall := fmt.Sprintf(`{"gear_id":%q,"role_key":"primary","activity_ids":%s}`, f.gear, idList(ids...))
	recompute := func(scope string) string { return `{"activity_ids":` + idList(ids...) + scope + `}` }
	for name, tc := range map[string]struct {
		tool, entry, call string
		status            string
		found             bool
	}{
		"tag":                        {bulkTag, tagEntry, tagCall, "executed", true},
		"tag, still open":            {bulkTag, tagEntry, tagCall, "pending", true},
		"tag, other mode":            {bulkTag, tagEntry, strings.Replace(tagCall, `"add"`, `"remove"`, 1), "executed", false},
		"tag, other selection":       {bulkTag, tagEntry, `{"tag_name":"Gone","mode":"add","selection":{"all_history":true}}`, "executed", false},
		"recompute, no scope":        {bulkRecompute, recompute(`,"scope":["gear_usage","lift_stats"]`), recompute(""), "executed", true},
		"recompute, other IDs first": {bulkRecompute, recompute(`,"scope":["lift_stats"]`), `{"scope":["lift_stats"],"activity_ids":` + idList(ids[1], ids[0]) + `}`, "executed", true},
		"tag, other IDs first":       {bulkTag, tagEntry, `{"tag_name":"Gone","mode":"add","selection":{"activity_ids":` + idList(ids[1], ids[0]) + `}}`, "executed", true},
		"recompute, empty scope":     {bulkRecompute, recompute(`,"scope":["gear_usage","lift_stats"]`), recompute(`,"scope":[]`), "executed", true},
		"recompute, scope order":     {bulkRecompute, recompute(`,"scope":["gear_usage","lift_stats"]`), recompute(`,"scope":["lift_stats","gear_usage"]`), "executed", false},
		"gear cannot be compared":    {bulkGear, gearCall, gearCall, "executed", false},
	} {
		stored(name, tc.tool, tc.entry, tc.status)
		sink := &toolsCaptureSink{}
		got, err := f.b.Execute(t.Context(), f.change(name, tc.tool, tc.call), sink)
		switch {
		case !tc.found:
			if !errors.Is(err, agent.ErrConfirmationConflict) || got.Result != nil {
				t.Errorf("%s: %+v %v", name, got, err)
			}
		case tc.status == "pending":
			if err != nil || got.ReasonCode != reasonOutcomeUnknown {
				t.Errorf("%s: %+v %v", name, got, err)
			}
		default:
			if err != nil || got.Outcome != agent.OutcomeSucceeded || got.Source != agent.SourcePriorAction || (tc.tool == bulkRecompute) == strings.Contains(got.Summary, `"started"`) {
				t.Errorf("%s: %+v %v", name, got, err)
			}
		}
		if len(sink.events) != 0 {
			t.Errorf("%s asked: %v", name, sink.events)
		}
		// Without an entry the format is refused like any other wrong input.
		if err := f.refused(f.change(name+" new", tc.tool, tc.call)); err == nil || !strings.Contains(err.Error(), "selection_ref is required") {
			t.Errorf("%s started anew: %v", name, err)
		}
	}
	f.allowWrites(bulkGear)
	got, err := f.b.Execute(t.Context(), f.change("tag", bulkTag, tagCall), &toolsCaptureSink{})
	if _, denied := errors.AsType[*agent.AccessDeniedError](err); !denied || got.Source == agent.SourcePriorAction {
		t.Errorf("without the right: %+v %v", got, err)
	}
	// The entry of a new call is never found with the old format.
	f.allowWrites(bulkTag)
	f.many(1)
	call := f.change("new", bulkTag, f.args(bulkTag, f.ref(`{"activity_ids":`+idList(ids...)+`}`)))
	f.saved(call)
	call.Args = json.RawMessage(`{"tag_name":"Sample","mode":"add","selection":{"activity_ids":` + idList(ids...) + `}}`)
	if _, err := f.b.Execute(t.Context(), call, &toolsCaptureSink{}); !errors.Is(err, agent.ErrConfirmationConflict) {
		t.Errorf("old format on a new entry: %v", err)
	}
}

// A change with nothing to do is finished without a question. It must not store
// or tell anything for a session that was deleted meanwhile.
func TestFinishedSelectionOfADeletedSession(t *testing.T) {
	f := newSelectionProcesses(t)
	f.many(2)
	f.saved(f.change("first", bulkTag, f.args(bulkTag, f.ref(`{"all_history":true}`))))
	ref := f.ref(`{"all_history":true}`)
	f.exec(t, `DELETE FROM chat_sessions WHERE id=$1`, f.session)
	if err := f.refused(f.change("again", bulkTag, f.args(bulkTag, ref))); !errors.Is(err, errNotRegistered) {
		t.Errorf("deleted session: %v", err)
	}
}

// The prepared form is only made by the server, and a request never contains it.
func TestPreparedRecordingsAreNoInput(t *testing.T) {
	f := newSelectionProcesses(t)
	ids := f.many(2)
	for tool, args := range map[string]string{
		bulkTag:       fmt.Sprintf(`{"tag_id":%q,"tag_name":"Sample","mode":"add","activity_ids":%s}`, f.tag, idList(ids...)),
		bulkGear:      fmt.Sprintf(`{"gear_id":%q,"role_key":"primary","activity_ids":%s,"selection_ref":"s1:1"}`, f.gear, idList(ids...)),
		bulkRecompute: fmt.Sprintf(`{"activity_ids":%s,"scope":["gear_usage"],"selection_ref":"s1:1"}`, idList(ids...)),
	} {
		if err := f.refused(f.change(tool, tool, args)); err == nil {
			t.Errorf("%s took prepared arguments", tool)
		}
		registered, _ := f.a.Registry.Get(tool)
		if err := registered.checkPreparedArgs(json.RawMessage(f.args(tool, "s1:1"))); err == nil {
			t.Errorf("%s would execute a request", tool)
		}
	}
}

func TestSelectionWithOneConnectionPerPool(t *testing.T) {
	f := newSelectionProcesses(t)
	ids := f.many(2)
	single := singleToolDB(t)
	f.a.Deps.DB, f.a.Deps.Readonly = single, single.ReadonlyPool
	f.a.Deps.Audit, f.a.Deps.Access = agent.NewAuditWriter(single), agent.StoredAccess(single)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, tool := range []string{bulkTag, bulkGear, bulkRecompute} {
			f.saved(f.change(tool, tool, f.args(tool, f.ref(`{"activity_ids":`+idList(ids...)+`}`))))
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("waits for a second connection")
	}
}

func TestLongIDListsStayInside(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	ids := make([]string, maxReplayedActivityIDs+1)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	everything := agent.DefaultAccessSettings()
	everything.WriteEnabled, everything.AllowedWriteTools = true, writeToolNames(reg)
	rights := agent.NewAccessRights(everything)
	for tool, format := range map[string]string{
		previewSelectionTool: `{"activity_ids":%s}`,
		bulkTag:              `{"tag_name":"Sample","mode":"add","selection":{"activity_ids":%s}}`,
		bulkGear:             `{"gear_id":"` + ids[0] + `","role_key":"primary","activity_ids":%s}`,
		bulkRecompute:        `{"activity_ids":%s}`,
	} {
		registered, _ := reg.Get(tool)
		for n, want := range map[int]bool{maxReplayedActivityIDs: true, maxReplayedActivityIDs + 1: false} {
			if got := reg.mayReplay(registered, fmt.Appendf(nil, format, idList(ids[:n]...)), agent.Assistant(), rights, nil); got != want {
				t.Errorf("%s with %d IDs: replay %v", tool, n, got)
			}
		}
	}
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess()}))
	for n, want := range map[int]string{5: `{"activity_ids":` + idList(ids[:5]...) + `}`, 6: `{"activity_id_count":6,"activity_id_examples":` + idList(ids[:5]...) + `}`} {
		if got, ok := runtime.PublicToolCallArgs(previewSelectionTool, json.RawMessage(`{"activity_ids":`+idList(ids[:n]...)+`}`)); !ok || !jsonEqualRaw(got, json.RawMessage(want)) {
			t.Errorf("shown arguments for %d IDs: %s", n, got)
		}
	}
}

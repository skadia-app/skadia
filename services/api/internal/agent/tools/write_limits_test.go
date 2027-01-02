package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// boundTools runs the registered write tools the way a chat does, on
// connections that take the rights of the account and of the assistant
// from the database. Fixtures and checks use the installer's connection.
type boundTools struct {
	t       *testing.T
	fx      gearToolFixture
	db      *database.DB
	gateway *Gateway
	ran     map[string]int
	refused *refusedStatements
	// jobs holds background work a call registered until run executes it.
	jobs holdJobs
	// places lists the tags whose location refresh a call started.
	places []string
	// after, if set, checks every call once its work has ended.
	after func(tool string)
}

// refusedStatements keeps the statements the database refused for lack of
// a right, so that a failing tool names what it needed.
type refusedStatements struct {
	mu         sync.Mutex
	statements []string
}

type tracedStatement struct{}

func (r *refusedStatements) add(sql string, err error) {
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok && pg.Code == "42501" {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.statements = append(r.statements, strings.Join(strings.Fields(sql), " ")+" ["+pg.Where+"]")
	}
}

func (r *refusedStatements) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements)
}

func (r *refusedStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, tracedStatement{}, data.SQL)
}

func (r *refusedStatements) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(tracedStatement{}).(string)
	r.add(sql, data.Err)
}

func (r *refusedStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *refusedStatements) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.add(data.SQL, data.Err)
}

func (r *refusedStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func newBoundTools(t *testing.T, fx gearToolFixture, observers ...pgx.QueryTracer) *boundTools {
	t.Helper()
	b := &boundTools{t: t, fx: fx, ran: map[string]int{}, refused: &refusedStatements{}, jobs: make(holdJobs, 8)}
	pool, accounts := strict.Open(t, append(observers, b.refused)...)
	// A rule application and a refresh that a call asks for register with an
	// engine that hands the job to the test, which runs it to its end before
	// the next call. Other follow-up work is only queued: the runner that
	// would take it does not run here.
	worker := uuid.NewString()
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["skadia.worker_id"] = worker
	stamped, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stamped.Close)
	engine, err := tasks.New(stamped, tasks.Config{WorkerID: worker, Spawner: b.jobs}, tasks.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	old := tasks.Default()
	tasks.SetDefault(engine)
	t.Cleanup(func() { tasks.SetDefault(old) })
	testdb.CleanupUserJobs(t, fx.pool, fx.userID)
	b.db = &database.DB{Pool: stamped, Accounts: accounts}
	if err := b.db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.db.ReadonlyPool.Close)
	reg := NewRegistry()
	RegisterAll(reg)
	confirm := agent.NewConfirmationManager(5 * time.Minute)
	t.Cleanup(confirm.Close)
	b.gateway = NewGateway(reg, &Deps{DB: b.db, Readonly: b.db.ReadonlyPool, Audit: agent.NewAuditWriter(b.db),
		Confirm: confirm, Access: grantedAccess(writeToolNames(reg)...),
		StartTagLocationBackfill: func(_ context.Context, userID, tagID string) { b.places = append(b.places, userID+" "+tagID) }})
	// Work after the commit runs before the call returns.
	b.gateway.launchSaved = func(work func()) { work() }
	return b
}

// run confirms and executes one call and runs the rule applications and
// refreshes it registered. check is a query on the installer's connection that tells
// whether the call had its effect. The result is what the tool returned.
func (b *boundTools) run(tool, args, check string, values ...any) map[string]any {
	b.t.Helper()
	return b.runOn(nil, tool, args, check, values...)
}

// runOn is run for a change that refers to a preview of the selected activities.
func (b *boundTools) runOn(selected []string, tool, args, check string, values ...any) map[string]any {
	b.t.Helper()
	b.ran[tool]++
	ctx := dbaccount.Authenticated(b.t.Context(), b.fx.userID, false, false)
	req := ToolExecutionRequest{Access: agent.Assistant(), UserID: b.fx.userID, SessionID: uuid.NewString(), ToolName: tool,
		ToolCallID: fmt.Sprintf("%s-%d", tool, b.ran[tool]), Args: json.RawMessage(args)}
	if len(selected) > 0 {
		req.Args = json.RawMessage(strings.Replace(args, "{", fmt.Sprintf(`{"selection_ref":%q,`, previewRef(b.t, b.gateway.Deps, req.UserID, req.SessionID, `{"activity_ids":`+idList(selected...)+`}`)), 1))
	}
	if _, err := b.gateway.PrepareConfirmation(ctx, req); err != nil {
		b.t.Fatalf("%s: prepare %s: %v", tool, args, err)
	}
	confirmEnvelopeTool(b.t, b.gateway.ExecutionEnvelope, req.SessionID, req.ToolCallID)
	result, err := b.gateway.ExecuteConfirmed(ctx, req)
	if err != nil {
		b.t.Fatalf("%s: execute %s: %v\nrefused statements: %q", tool, args, err, b.refused.list())
	}
	for len(b.jobs) > 0 {
		job := <-b.jobs
		job.run(b.t.Context())
	}
	var done bool
	if err := b.fx.pool.QueryRow(b.t.Context(), "SELECT "+check, values...).Scan(&done); err != nil || !done {
		b.t.Fatalf("%s: %s had no effect (%s): %v", tool, args, check, err)
	}
	if b.after != nil {
		b.after(tool)
	}
	var out map[string]any
	raw, err := json.Marshal(result)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		b.t.Fatalf("%s: result %s: %v", tool, raw, err)
	}
	return out
}

// finished checks the background job that a call returned: its kind, what
// it works on, and that it ran to the end for every activity.
func (b *boundTools) finished(result map[string]any, kind, entity string) {
	b.t.Helper()
	id, _ := result["job_id"].(string)
	var row string
	var ok bool
	err := b.fx.pool.QueryRow(b.t.Context(), `SELECT j::text, job_type=$3 AND coalesce(entity_id,'')=$4 AND status='completed'
            AND progress_total>0 AND progress_current=progress_total AND coalesce(error,'')=''
        FROM background_jobs j WHERE id::text=$1 AND user_id=$2`, id, b.fx.userID, kind, entity).Scan(&row, &ok)
	if err != nil || !ok {
		b.t.Fatalf("job %q of %v: %v, %s", id, result, err, row)
	}
}

// accountDigest summarizes the rows of one account in every table the
// assistant may write, in the tables that hold work for later and in the
// takeover checks. It also returns the tables without a row of the account.
func accountDigest(t *testing.T, fx gearToolFixture, account string) (string, []string) {
	t.Helper()
	tables := testdb.AccountTables(t, fx.pool, `cardinality(l.insert_columns||l.update_columns)>0 OR l.may_delete OR c.rel IN ('activity_sport_changes',
        'activity_derived_recompute_queue','import_queue','background_jobs','workshop_takeover_checks')`)
	if len(tables) < 30 {
		t.Fatalf("tables to compare: %d", len(tables))
	}
	rows := testdb.AccountRows(t, fx.pool, tables, account)
	var digest strings.Builder
	var empty []string
	for _, table := range tables {
		if len(rows[table.Rel]) == 0 {
			empty = append(empty, table.Rel)
		}
		fmt.Fprintf(&digest, "%s %d %x\n", table.Rel, len(rows[table.Rel]), sha256.Sum256([]byte(strings.Join(rows[table.Rel], "\n"))))
	}
	return digest.String(), empty
}

// filledAccount is an account with rows in every compared table, whose names
// begin with the given one: its own tools wrote most of them, first on the
// plain inventory and then after the workshop took the account over.
func filledAccount(t *testing.T, name string) gearToolFixture {
	t.Helper()
	other := newGearToolFixture(t)
	ctx := t.Context()
	q := func(format string, a ...any) string { return fmt.Sprintf(format, a...) }
	ride := other.insertActivity(t, 1500, 700, 12, 12, 0, 0, 0)
	later := other.insertActivity(t, 2500, 900, 22, 22, 0, 0, 0)
	tag := insertActivityToolTag(t, other.pool, other.userID, name+" Tag")
	if _, err := other.db.AssignActivitiesToTag(ctx, tag, other.userID, []string{ride}); err != nil {
		t.Fatal(err)
	}
	chain, spare := other.insertComponent(t, name+" Chain", "bike.chain"), other.insertComponent(t, name+" Spare", "bike.chain")
	tyre := other.insertComponent(t, name+" Tyre", "bike.tire")
	old := other.insertGear(t, name+" Old Bike", "bike", "bike", false)
	insertAutomationRuleToolRule(t, other.db, other.userID, name+" Rule")
	var interval string
	if err := other.pool.QueryRow(ctx, `INSERT INTO gear_service_intervals(component_id,name,metric_key,interval_type,interval_value)
        VALUES ($1,'Wax','distance_m','distance_m',300000) RETURNING id`, chain).Scan(&interval); err != nil {
		t.Fatal(err)
	}
	other.maintenanceExec(t, `INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,rem_seconds,source_type)
        VALUES($1,'2026-05-12','2026-05-11 21:00Z','2026-05-12 05:00Z',3600,3600,'mobile')`, other.userID)
	if _, err := other.db.ReportSportConflict(ctx, other.userID, later, map[string]any{
		"activity_id": later, "platform_source": "import", "platform_sport": "running"}, nil); err != nil {
		t.Fatal(err)
	}

	b := newBoundTools(t, other)
	b.run("set_activity_gear", q(`{"activity_id":"%s","gear_id":"%s","role_key":"primary"}`, ride, other.gearID), `true`)
	b.run("set_activity_gear", q(`{"activity_id":"%s","gear_id":"%s","role_key":"primary"}`, ride, old), `true`)
	b.run("create_chain_rotation", q(`{"gear_id":"%s","name":"%s Rotation","component_ids":["%s","%s"]}`, other.gearID, name, chain, spare), `true`)
	b.run("record_gear_service_event", q(`{"component_id":"%s","interval_id":"%s","performed_at":"2026-05-13","description":"Waxed"}`, chain, interval), `true`)
	b.run("update_gear_component_status", q(`{"component_id":"%s","status":"stored"}`, tyre), `true`)
	b.run("update_gear_component_status", q(`{"component_id":"%s","status":"active"}`, tyre), `true`)
	b.run("record_health_metric", `{"metric_kind":"weight_kg","date_iso":"2026-05-12","kg":70}`, `true`)
	b.run("record_health_metric", `{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-05-12T06:00:00Z","value_ms":48}`, `true`)
	b.run("save_planned_route", string(savedRouteExampleArgs(t, other.db, other.userID)), `true`)
	useNativeProfiles(t)
	base := insertOwnRoutingProfile(t, other.db, other.userID, name+" Base", "gravel", `{}`, sport.ModifierFilters{})
	b.run("create_routing_profile_variant", q(`{"base_profile_key":"%s","changes":{"forest_bonus":0.7},"name":"%s Gravel"}`, base.ID, name), `true`)
	// The changed sport leaves a re-check and its job behind.
	b.run("update_activity_metadata", q(`{"activity_id":"%s","fields":{"sport_type":"running","sub_type":""}}`, ride), `true`)
	other.maintenanceExec(t, `INSERT INTO activity_tag_removals(activity_id,tag_id) VALUES ($1,$2)`, later, tag)
	other.maintenanceExec(t, `INSERT INTO tag_zones(tag_id,zone_type,center,radius_m) VALUES ($1,'circle',ST_SetSRID(ST_MakePoint(11.4,47.2),4326),150)`, tag)
	other.maintenanceExec(t, `INSERT INTO route_tags(route_id,tag_id) SELECT id,$2 FROM planned_routes WHERE user_id=$1`, other.userID, tag)
	other.maintenanceExec(t, `INSERT INTO activity_sport_changes(activity_id,moving_time) VALUES ($1,true)`, later)
	if res, err := other.db.RunWorkshopTakeover(ctx, other.userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover of the account: %+v %v", res, err)
	}
	b.run("add_gear_component", q(`{"gear_id":"%s","name":"%s Cassette","type":"cassette"}`, other.gearID, name), `true`)
	other.maintenanceExec(t, `INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source) VALUES ($1,$2,$3,now(),'import')`,
		other.userID, later, other.gearID)
	return other
}

func TestWriteToolsRunWithListedRights(t *testing.T) {
	other := filledAccount(t, "Other")
	before, empty := accountDigest(t, other, other.userID)
	if len(empty) != 0 {
		t.Fatalf("the second account has no row in %v", empty)
	}
	ran := map[string]int{}

	t.Run("activities, tags, rules, health, routes", func(t *testing.T) {
		fx := newGearToolFixture(t)
		b := newBoundTools(t, fx)
		ctx := t.Context()
		named := insertActivityToolActivity(t, fx.pool, fx.userID, "Morning Run")
		second := insertActivityToolActivity(t, fx.pool, fx.userID, "Evening Run")
		ride := fx.insertActivity(t, 1200, 600, 10, 10, 0, 0, 0)
		asked, err := fx.db.InsertActivity(ctx, fx.userID, &model.ActivityData{SportType: "cycling", SubType: "road", StartedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.db.ReportSportConflict(ctx, fx.userID, asked.ID, map[string]any{
			"activity_id": asked.ID, "platform_source": "import", "platform_sport": "running"}, nil); err != nil {
			t.Fatal(err)
		}
		tag := insertActivityToolTag(t, fx.pool, fx.userID, "Bound Tag")
		target := insertActivityToolTag(t, fx.pool, fx.userID, "Bound Target")
		doomed := insertActivityToolTag(t, fx.pool, fx.userID, "Bound Delete")
		// A rule set this tag on an activity.
		auto := insertActivityToolTag(t, fx.pool, fx.userID, "Bound Auto")
		fx.maintenanceExec(t, `WITH link AS (INSERT INTO activity_tags(activity_id,tag_id,assigned_by) VALUES ($1,$2,'rule'))
            UPDATE activities SET tags=array_append(tags,'Bound Auto') WHERE id=$1`, second, auto)
		// The rule to apply later changes this activity.
		fx.maintenanceExec(t, `UPDATE activities SET has_gps=true,is_indoor=true WHERE id=$1`, second)
		commute, _, err := database.EnsureSystemTagTx(ctx, fx.pool, fx.userID, "is_commute", "Commute", "#F59E0B", "#FFFFFF", "system", "")
		if err != nil {
			t.Fatal(err)
		}
		indoor, indoorName, err := database.EnsureSystemTagTx(ctx, fx.pool, fx.userID, "is_indoor", "Indoor", "#F59E0B", "#FFFFFF", "system", "")
		if err != nil {
			t.Fatal(err)
		}
		rule := insertAutomationRuleToolRule(t, fx.db, fx.userID, "Bound Rule")
		q := func(format string, a ...any) string { return fmt.Sprintf(format, a...) }

		b.run("rename_activity", q(`{"activity_id":"%s","title":"Renamed"}`, named),
			`title='Renamed' AND title_is_manual FROM activities WHERE id=$1`, named)
		b.run("update_activity_metadata", q(`{"activity_id":"%s","fields":{"title":"New","description":"d"}}`, named),
			`title='New' AND description='d' FROM activities WHERE id=$1`, named)
		// The sport choice answers the open question and queues the re-check.
		b.run("update_activity_metadata", q(`{"activity_id":"%s","fields":{"sport_type":"running","sub_type":""}}`, asked.ID),
			`sport_type='running' AND NOT sport_conflict_pending
                AND NOT EXISTS (SELECT FROM import_queue WHERE user_id=a.user_id AND queue_type='sport_conflict'
                    AND metadata->>'activity_id'=a.id::text AND status='pending')
                AND EXISTS (SELECT FROM activity_derived_recompute_queue WHERE activity_id=a.id)
                FROM activities a WHERE id=$1`, asked.ID)
		// A sub type with another moving threshold asks for a new moving time.
		pushed := insertActivityToolActivity(t, fx.pool, fx.userID, "Push")
		fx.maintenanceExec(t, `UPDATE activities SET sport_type='wheelchair_push',sub_type='walk_speed' WHERE id=$1`, pushed)
		b.run("update_activity_metadata", q(`{"activity_id":"%s","fields":{"sub_type":"run_speed"}}`, pushed),
			`sub_type='run_speed' AND EXISTS (SELECT FROM activity_sport_changes WHERE activity_id=a.id AND moving_time)
                FROM activities a WHERE id=$1`, pushed)
		b.run("tag_activity", q(`{"activity_id":"%s","tag_name":"Bound Tag","mode":"add"}`, named),
			`'Bound Tag'=ANY(tags) AND EXISTS (SELECT FROM activity_tags WHERE activity_id=a.id AND tag_id=$2)
                FROM activities a WHERE id=$1`, named, tag)
		b.runOn([]string{named, second, ride}, "bulk_tag_activities", `{"tag_name":"Bound Tag","mode":"add"}`,
			`count(*)=3 FROM activity_tags WHERE tag_id=$1`, tag)
		b.runOn([]string{second}, "bulk_tag_activities", `{"tag_name":"Bound Tag","mode":"remove"}`,
			`count(*)=2 FROM activity_tags WHERE tag_id=$1`, tag)
		b.run("tag_activity", q(`{"activity_id":"%s","tag_name":"Bound Tag","mode":"remove"}`, ride),
			`count(*)=1 FROM activity_tags WHERE tag_id=$1`, tag)
		// Removing what a rule assigned leaves a note, so that the rule
		// does not assign it again.
		b.run("tag_activity", q(`{"activity_id":"%s","tag_name":"Bound Auto","mode":"remove"}`, second),
			`NOT EXISTS (SELECT FROM activity_tags WHERE activity_id=$1 AND tag_id=$2)
                AND EXISTS (SELECT FROM activity_tag_removals WHERE activity_id=$1 AND tag_id=$2)`, second, auto)
		b.run("create_tag", `{"name":"Fresh Tag","color":"#112233","description":"new"}`,
			`EXISTS (SELECT FROM tags WHERE user_id=$1 AND name='Fresh Tag' AND NOT is_system)`, fx.userID)
		b.run("update_tag", q(`{"tag_id":"%s","fields":{"color":"#334455","description":"changed"}}`, tag),
			`color='#334455' AND description='changed' FROM tags WHERE id=$1`, tag)
		// The new name reaches the activities of the tag.
		b.run("update_tag", q(`{"tag_id":"%s","fields":{"name":"Bound Name"}}`, tag),
			`'Bound Name'=ANY(tags) AND NOT 'Bound Tag'=ANY(tags) FROM activities WHERE id=$1`, named)
		// A new place of a tag with activities starts the refresh of their
		// assignments. The test only notes that start.
		b.run("update_tag", q(`{"tag_id":"%s","fields":{"lat":47.2,"lng":11.4}}`, tag), `lat=47.2 AND lng=11.4 FROM tags WHERE id=$1`, tag)
		if !slices.Equal(b.places, []string{fx.userID + " " + tag}) {
			t.Fatalf("refresh after the new place: %v", b.places)
		}

		// A rule that names a tag is told when the tag goes.
		b.run("create_automation_rule", q(`{"name":"New Rule","trigger_event":"on_import","conditions":[{"field":"has_gps","op":"eq","value":true}],"actions":[{"action":"add_tag","params":{"tag_id":"%s"}}]}`, doomed),
			`EXISTS (SELECT FROM automation_rules WHERE user_id=$1 AND name='New Rule')
                AND (SELECT has_automation FROM tags WHERE id=$2)`, fx.userID, doomed)
		b.run("delete_tag", q(`{"tag_id":"%s"}`, doomed),
			`NOT EXISTS (SELECT FROM tags WHERE id=$1) AND (SELECT last_warning_code='invalid_reference'
                FROM automation_rules WHERE user_id=$2 AND name='New Rule')`, doomed, fx.userID)
		b.run("update_automation_rule", q(`{"rule_id":"%s","fields":{"name":"Changed Rule","priority":3}}`, rule.ID),
			`name='Changed Rule' AND priority=3 FROM automation_rules WHERE id=$1`, rule.ID)
		b.run("disable_automation_rule", q(`{"rule_id":"%s"}`, rule.ID), `NOT is_active FROM automation_rules WHERE id=$1`, rule.ID)
		b.run("enable_automation_rule", q(`{"rule_id":"%s"}`, rule.ID), `is_active FROM automation_rules WHERE id=$1`, rule.ID)
		// The job of each call is the one the call returned, and it ran to
		// its end: the rule changed the matching activity.
		applied := b.run("apply_automation_rule_retroactively", q(`{"rule_id":"%s"}`, rule.ID), `NOT is_indoor FROM activities WHERE id=$1`, second)
		b.finished(applied, database.JobTypeApplyRule, rule.ID)
		b.finished(b.runOn([]string{ride}, "start_recompute_activities", `{"scope":["gear_usage","lift_stats"]}`, `true`), derivedRefreshJobType, "")
		// An ordinary target takes over the activities of the source.
		b.run("merge_tags", q(`{"source_tag_id":"%s","target_tag_id":"%s"}`, tag, target),
			`'Bound Target'=ANY(tags) AND NOT 'Bound Name'=ANY(tags) AND NOT EXISTS (SELECT FROM tags WHERE id=$2)
                AND EXISTS (SELECT FROM activity_tags WHERE activity_id=a.id AND tag_id=$3)
                FROM activities a WHERE id=$1`, named, tag, target)
		tag = target
		target = insertActivityToolTag(t, fx.pool, fx.userID, "Bound Rest")
		// Merging into a modifier tag sets the modifier, which is an input of
		// the totals, removes the source and creates the modifier tags the
		// account does not have yet.
		var modifierTags int
		if err := fx.pool.QueryRow(ctx, `SELECT count(*) FROM tags WHERE user_id=$1 AND system_code IN ('is_virtual','is_electric')`,
			fx.userID).Scan(&modifierTags); err != nil || modifierTags != 0 {
			t.Fatalf("modifier tags before the merge: %d, %v", modifierTags, err)
		}
		b.run("merge_tags", q(`{"source_tag_id":"%s","target_tag_id":"%s"}`, tag, indoor),
			`is_indoor AND $3=ANY(tags) AND NOT EXISTS (SELECT FROM tags WHERE id=$2)
                AND EXISTS (SELECT FROM activity_derived_recompute_queue WHERE activity_id=a.id AND recheck_totals)
                AND (SELECT count(*)=2 FROM tags WHERE user_id=a.user_id AND is_system AND system_code IN ('is_virtual','is_electric'))
                FROM activities a WHERE id=$1`, named, tag, indoorName)
		b.run("merge_tags", q(`{"source_tag_id":"%s","target_tag_id":"%s"}`, target, commute),
			`NOT EXISTS (SELECT FROM tags WHERE id=$1)`, target)
		b.run("delete_automation_rule", q(`{"rule_id":"%s"}`, rule.ID), `NOT EXISTS (SELECT FROM automation_rules WHERE id=$1)`, rule.ID)

		// Each kind of health value has its own table. A night of sleep is
		// only corrected, never created.
		fx.maintenanceExec(t, `INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,rem_seconds,source_type)
            VALUES($1,'2026-05-12','2026-05-11 21:00Z','2026-05-12 05:00Z',3600,3600,'mobile')`, fx.userID)
		for _, value := range []struct{ args, check string }{
			{`"metric_kind":"weight_kg","date_iso":"2026-05-12","kg":82.4`,
				`weight_g=82400 FROM health_weight_entries WHERE user_id=$1`},
			{`"override":true,"metric_kind":"weight_kg","date_iso":"2026-05-12","kg":81.9,"body_fat_pct":17.5`,
				`weight_g=81900 AND body_fat_pct=17.5 FROM health_weight_entries WHERE user_id=$1`},
			{`"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-05-12T06:00:00Z","value_ms":55`,
				`rmssd_ms=55 FROM health_snapshots WHERE user_id=$1`},
			{`"override":true,"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-05-12T06:00:00Z","value_ms":61`,
				`rmssd_ms=61 FROM health_snapshots WHERE user_id=$1`},
			{`"override":true,"metric_kind":"sleep_hours","date_iso":"2026-05-12","total_minutes":420,"deep_minutes":80`,
				`deep_seconds=4800 FROM health_sleep WHERE user_id=$1`},
			{`"override":true,"metric_kind":"sleep_hours","date_iso":"2026-05-12","total_minutes":450,"rem_minutes":90`,
				`rem_seconds=5400 FROM health_sleep WHERE user_id=$1`},
		} {
			b.run("record_health_metric", "{"+value.args+"}", value.check, fx.userID)
		}

		b.run("save_planned_route", string(savedRouteExampleArgs(t, fx.db, fx.userID)),
			`EXISTS (SELECT FROM planned_routes WHERE user_id=$1 AND name='Summary Route')`, fx.userID)
		base := insertOwnRoutingProfile(t, fx.db, fx.userID, "Bound Base", "gravel", `{}`, sport.ModifierFilters{})
		b.run("create_routing_profile_variant", q(`{"base_profile_key":"%s","changes":{"forest_bonus":0.8},"name":"Bound Variant"}`, base.ID),
			`EXISTS (SELECT FROM routing_profiles WHERE user_id=$1 AND name='Bound Variant' AND base_profile='gravel')`, fx.userID)
		for tool, n := range b.ran {
			ran[tool] += n
		}
		forbiddenWrites(t, fx, other, ride, fx.insertComponent(t, "Chain", "bike.chain"))
	})

	// The workshop keeps the inventory of an account that it took over, which
	// is the usual state. Both paths write the same tables.
	for name, takeover := range map[string]bool{"inventory": false, "inventory in the workshop": true} {
		t.Run(name, func(t *testing.T) {
			fx := newGearToolFixture(t)
			ride := fx.insertActivity(t, 1200, 600, 10, 10, 0, 0, 0)
			later := fx.insertActivity(t, 2200, 900, 20, 20, 0, 0, 0)
			chain, spare := fx.insertComponent(t, "Chain A", "bike.chain"), fx.insertComponent(t, "Chain B", "bike.chain")
			tyre := fx.insertComponent(t, "Tyre", "bike.tire")
			old := fx.insertGear(t, "Old Bike", "bike", "bike", false)
			var interval string
			if err := fx.pool.QueryRow(t.Context(), `INSERT INTO gear_service_intervals(component_id,name,metric_key,interval_type,interval_value)
                VALUES ($1,'Wax','distance_m','distance_m',300000) RETURNING id`, chain).Scan(&interval); err != nil {
				t.Fatal(err)
			}
			if takeover {
				if res, err := fx.db.RunWorkshopTakeover(t.Context(), fx.userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover: %+v %v", res, err)
				}
			}
			b := newBoundTools(t, fx)
			if takeover {
				// Every entry in the history returns the revision it led
				// to, which is the one the account has afterwards.
				journal := []string{"add_gear_component", "create_chain_rotation", "create_gear", "record_gear_service_event",
					"retire_gear", "update_gear_component_status", "update_gear_default_predicates", "update_gear_metadata"}
				requests := 0
				b.after = func(tool string) {
					t.Helper()
					var n int
					var current, stored string
					if err := fx.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM workshop_requests WHERE user_id=$1),
                        (SELECT revision::text FROM workshop_accounts WHERE user_id=$1),
                        coalesce((SELECT result->>'revision' FROM workshop_requests WHERE user_id=$1 ORDER BY recorded_at DESC LIMIT 1),'')`,
						fx.userID).Scan(&n, &current, &stored); err != nil {
						t.Fatal(err)
					}
					if slices.Contains(journal, tool) && (n <= requests || stored != current) {
						t.Fatalf("%s: %d entries after %d, returned revision %q, revision of the account %q", tool, n, requests, stored, current)
					}
					requests = n
				}
			}
			q := func(format string, a ...any) string { return fmt.Sprintf(format, a...) }
			number := func() (n int64) {
				t.Helper()
				if err := fx.pool.QueryRow(t.Context(), `SELECT last_part_number FROM workshop_accounts WHERE user_id=$1`, fx.userID).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			first := number()

			b.run("create_gear", `{"name":"New Bike","gear_type":"bike","components":[{"name":"Chain","type":"chain"}]}`,
				`EXISTS (SELECT FROM gear g JOIN gear_components c ON c.gear_id=g.id WHERE g.user_id=$1 AND g.name='New Bike' AND c.part_number=$2)`,
				fx.userID, first+1)
			// A part gets the next number of its account.
			b.run("add_gear_component", q(`{"gear_id":"%s","name":"Cassette","type":"cassette","brand":"Acme"}`, fx.gearID),
				`EXISTS (SELECT FROM gear_components WHERE gear_id=$1 AND name='Cassette' AND part_number=$2)
                    AND (SELECT last_part_number FROM workshop_accounts WHERE user_id=$3)=$2`, fx.gearID, first+2, fx.userID)
			b.run("update_gear_metadata", q(`{"gear_id":"%s","fields":{"brand":"Acme","notes":"n"}}`, fx.gearID),
				`brand='Acme' AND notes='n' FROM gear WHERE id=$1`, fx.gearID)
			b.run("update_gear_default_predicates", q(`{"gear_id":"%s","predicates":[{"sport_type":"cycling"}]}`, fx.gearID),
				`jsonb_array_length(applicable_sport_predicates)=1 FROM gear WHERE id=$1`, fx.gearID)
			b.run("set_activity_gear", q(`{"activity_id":"%s","gear_id":"%s","role_key":"primary"}`, ride, fx.gearID),
				`EXISTS (SELECT FROM activity_gear_assignments WHERE activity_id=$1 AND gear_id=$2 AND role_key='primary')`, ride, fx.gearID)
			b.run("set_activity_gear", q(`{"activity_id":"%s","gear_id":"%s","role_key":"primary"}`, ride, old),
				`EXISTS (SELECT FROM activity_gear_assignments WHERE activity_id=$1 AND gear_id=$2 AND role_key='primary')`, ride, old)
			// One gear twice on an activity becomes one assignment that
			// keeps the usage values of both.
			fx.maintenanceExec(t, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source,distance_m_override,moving_time_s_override)
                VALUES ($1,$2,$3,'additional','user',20000,NULL), ($1,$2,$3,'carried','user',NULL,600)`, fx.userID, later, fx.gearID)
			b.runOn([]string{ride, later}, "batch_set_activity_gear", q(`{"gear_id":"%s","role_key":"primary"}`, fx.gearID),
				`count(*)=2 AND bool_and(role_key='primary') AND sum(distance_m_override)=20000 AND sum(moving_time_s_override)=600
                    FROM activity_gear_assignments WHERE gear_id=$1`, fx.gearID)
			rotation := `EXISTS (SELECT FROM chain_rotation_groups g JOIN chain_rotation_members m ON m.group_id=g.id WHERE g.gear_id=$1)`
			if takeover {
				rotation = `EXISTS (SELECT FROM workshop_operations o JOIN gear g ON g.user_id=o.user_id
                    WHERE g.id=$1 AND o.kind='rotation' AND o.source='assistant' AND o.target_id=g.id
                    AND o.payload::text LIKE '%%'||$2||'%%' AND o.payload::text LIKE '%%'||$3||'%%')`
			}
			b.run("create_chain_rotation", q(`{"gear_id":"%s","name":"Rotation","component_ids":["%s","%s"]}`, fx.gearID, chain, spare),
				strings.ReplaceAll(rotation, "%%", "%")+` AND $2<>$3`, fx.gearID, chain, spare)
			service := `EXISTS (SELECT FROM gear_service_events WHERE component_id=$1) AND
                    (SELECT last_service_at IS NOT NULL FROM gear_service_intervals WHERE id=$2)`
			if takeover {
				service = `EXISTS (SELECT FROM workshop_operations o JOIN gear_components c ON c.user_id=o.user_id
                    WHERE c.id=$1 AND o.kind='service' AND o.source='assistant' AND o.target_id=c.id
                    AND o.payload::text LIKE '%'||$2||'%')`
			}
			b.run("record_gear_service_event", q(`{"component_id":"%s","interval_id":"%s","performed_at":"2026-05-13","description":"Waxed"}`, chain, interval),
				service, chain, interval)
			b.run("update_gear_component_status", q(`{"component_id":"%s","status":"stored"}`, tyre),
				`status='stored' FROM gear_components WHERE id=$1`, tyre)
			// The workshop asks the user where a stored part goes back to.
			if !takeover {
				b.run("update_gear_component_status", q(`{"component_id":"%s","status":"active"}`, tyre),
					`status='active' FROM gear_components WHERE id=$1`, tyre)
			}
			b.run("update_gear_component_status", q(`{"component_id":"%s","status":"retired"}`, tyre),
				`is_retired FROM gear_components WHERE id=$1`, tyre)
			b.run("retire_gear", q(`{"gear_id":"%s"}`, old), `is_retired FROM gear WHERE id=$1`, old)
			if takeover {
				var entries int
				if err := fx.pool.QueryRow(t.Context(), `SELECT count(*) FROM workshop_operations WHERE user_id=$1 AND source='assistant'`, fx.userID).Scan(&entries); err != nil || entries == 0 {
					t.Fatalf("assistant entries in the workshop journal: %d, %v", entries, err)
				}
			}
			for tool, n := range b.ran {
				ran[tool] += n
			}
		})
	}

	// The first part of an account also creates the counter of its numbers.
	t.Run("first part", func(t *testing.T) {
		fx := newGearToolFixture(t)
		var counters int
		if err := fx.pool.QueryRow(t.Context(), `SELECT count(*) FROM workshop_accounts WHERE user_id=$1`, fx.userID).Scan(&counters); err != nil || counters != 0 {
			t.Fatalf("counter before the first part: %d, %v", counters, err)
		}
		b := newBoundTools(t, fx)
		b.run("add_gear_component", fmt.Sprintf(`{"gear_id":"%s","name":"First","type":"chain"}`, fx.gearID),
			`EXISTS (SELECT FROM gear_components WHERE gear_id=$1 AND name='First' AND part_number=1)
                AND (SELECT last_part_number FROM workshop_accounts WHERE user_id=$2)=1`, fx.gearID, fx.userID)
	})

	t.Run("objects of the other account", func(t *testing.T) { refusedObjects(t, other) })

	reg := NewRegistry()
	RegisterAll(reg)
	// Changes only for programs outside run in the tests of their operations.
	for _, tool := range assistantWriteToolNames(reg) {
		if ran[tool] == 0 {
			t.Errorf("%s did not run; add a case for every write tool", tool)
		}
	}
	if after, _ := accountDigest(t, other, other.userID); after != before {
		t.Fatalf("the other account changed:\n%s\n%s", before, after)
	}
}

// refusedObjects calls every write tool with an object of another account.
// The tool refuses it before or while it runs.
func refusedObjects(t *testing.T, other gearToolFixture) {
	t.Helper()
	fx := newGearToolFixture(t)
	b := newBoundTools(t, fx)
	id := func(sql string) (id string) {
		t.Helper()
		if err := other.pool.QueryRow(t.Context(), sql, other.userID).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	ride := id(`SELECT activity_id FROM activity_tags l JOIN activities a ON a.id=l.activity_id WHERE a.user_id=$1 LIMIT 1`)
	tag := id(`SELECT id FROM tags WHERE user_id=$1 AND name='Other Tag'`)
	rule := id(`SELECT id FROM automation_rules WHERE user_id=$1 AND name='Other Rule'`)
	part := id(`SELECT id FROM gear_components WHERE user_id=$1 AND name='Other Chain'`)
	spare := id(`SELECT id FROM gear_components WHERE user_id=$1 AND name='Other Spare'`)
	profile := id(`SELECT id FROM routing_profiles WHERE user_id=$1 AND name='Other Base'`)
	own := fx.insertActivity(t, 1200, 600, 10, 10, 0, 0, 0)
	ownTag := insertActivityToolTag(t, fx.pool, fx.userID, "Bound Tag")
	q := func(format string, a ...any) string { return fmt.Sprintf(format, a...) }
	// A change to several activities names a preview instead of them.
	session := uuid.NewString()
	theirs := previewRef(t, b.gateway.Deps, other.userID, session, q(`{"activity_ids":["%s"]}`, ride))
	mine := previewRef(t, b.gateway.Deps, fx.userID, session, q(`{"activity_ids":["%s"]}`, own))
	calls := map[string][]string{
		"rename_activity":                     {q(`{"activity_id":"%s","title":"Taken"}`, ride)},
		"update_activity_metadata":            {q(`{"activity_id":"%s","fields":{"title":"Taken"}}`, ride)},
		"tag_activity":                        {q(`{"activity_id":"%s","tag_name":"Bound Tag","mode":"add"}`, ride)},
		"bulk_tag_activities":                 {q(`{"selection_ref":"%s","tag_name":"Bound Tag","mode":"add"}`, theirs)},
		"update_tag":                          {q(`{"tag_id":"%s","fields":{"name":"Taken"}}`, tag)},
		"delete_tag":                          {q(`{"tag_id":"%s"}`, tag)},
		"merge_tags":                          {q(`{"source_tag_id":"%s","target_tag_id":"%s"}`, tag, ownTag), q(`{"source_tag_id":"%s","target_tag_id":"%s"}`, ownTag, tag)},
		"create_automation_rule":              {q(`{"name":"Taken","trigger_event":"on_import","conditions":[{"field":"has_gps","op":"eq","value":true}],"actions":[{"action":"add_tag","params":{"tag_id":"%s"}}]}`, tag)},
		"update_automation_rule":              {q(`{"rule_id":"%s","fields":{"name":"Taken"}}`, rule)},
		"enable_automation_rule":              {q(`{"rule_id":"%s"}`, rule)},
		"disable_automation_rule":             {q(`{"rule_id":"%s"}`, rule)},
		"delete_automation_rule":              {q(`{"rule_id":"%s"}`, rule)},
		"apply_automation_rule_retroactively": {q(`{"rule_id":"%s"}`, rule)},
		"start_recompute_activities":          {q(`{"selection_ref":"%s","scope":["gear_usage"]}`, theirs)},
		"save_planned_route":                  {string(savedRouteExampleArgs(t, other.db, other.userID))},
		"create_routing_profile_variant":      {q(`{"base_profile_key":"%s","changes":{"forest_bonus":0.8},"name":"Taken"}`, profile)},
		"update_gear_metadata":                {q(`{"gear_id":"%s","fields":{"notes":"Taken"}}`, other.gearID)},
		"update_gear_default_predicates":      {q(`{"gear_id":"%s","predicates":[{"sport_type":"cycling"}]}`, other.gearID)},
		"retire_gear":                         {q(`{"gear_id":"%s"}`, other.gearID)},
		"add_gear_component":                  {q(`{"gear_id":"%s","name":"Taken","type":"cassette"}`, other.gearID)},
		"update_gear_component_status":        {q(`{"component_id":"%s","status":"stored"}`, part)},
		"record_gear_service_event":           {q(`{"component_id":"%s","performed_at":"2026-05-13","description":"Taken"}`, part)},
		"create_chain_rotation":               {q(`{"gear_id":"%s","name":"Taken","component_ids":["%s","%s"]}`, fx.gearID, part, spare)},
		"set_activity_gear": {q(`{"activity_id":"%s","gear_id":"%s","role_key":"primary"}`, ride, fx.gearID),
			q(`{"activity_id":"%s","gear_id":"%s","role_key":"primary"}`, own, other.gearID)},
		"batch_set_activity_gear": {q(`{"selection_ref":"%s","gear_id":"%s","role_key":"primary"}`, theirs, fx.gearID),
			q(`{"selection_ref":"%s","gear_id":"%s","role_key":"primary"}`, mine, other.gearID)},
		"mount_workshop_parts": {q(`{"mounts":[{"part_id":"%s","holder_id":"%s","holder_kind":"gear","day":"2026-05-13"}]}`, part, fx.gearID)},
		// These name no object.
		"create_tag": nil, "create_gear": nil, "record_health_metric": nil,
	}
	ctx := dbaccount.Authenticated(t.Context(), fx.userID, false, false)
	before, _ := accountDigest(t, fx, fx.userID)
	for _, tool := range writeToolNames(b.gateway.Registry) {
		if _, ok := calls[tool]; !ok {
			t.Errorf("%s: add a call with an object of another account", tool)
		}
		for i, args := range calls[tool] {
			req := ToolExecutionRequest{Access: agent.Assistant(), UserID: fx.userID, SessionID: session, ToolName: tool,
				ToolCallID: fmt.Sprintf("%s-%d", tool, i), Args: json.RawMessage(args)}
			_, err := b.gateway.PrepareConfirmation(ctx, req)
			if err == nil {
				confirmEnvelopeTool(t, b.gateway.ExecutionEnvelope, req.SessionID, req.ToolCallID)
				_, err = b.gateway.ExecuteConfirmed(ctx, req)
			}
			if err == nil {
				t.Errorf("%s: %s was accepted", tool, args)
			}
		}
	}
	if after, _ := accountDigest(t, fx, fx.userID); after != before {
		t.Errorf("a refused call changed the account of the caller:\n%s\n%s", before, after)
	}
}

// forbiddenWrites tries what no tool does, on a session bound to the
// assistant's write role the way the workshop opens it.
func forbiddenWrites(t *testing.T, fx, other gearToolFixture, activity, part string) {
	t.Helper()
	var foreignGear, foreignTag string
	if err := other.pool.QueryRow(t.Context(), `SELECT (SELECT id FROM gear WHERE user_id=$1 LIMIT 1), (SELECT id FROM tags WHERE user_id=$1 LIMIT 1)`,
		other.userID).Scan(&foreignGear, &foreignTag); err != nil {
		t.Fatal(err)
	}
	type attempt struct {
		want, sql string
		args      []any
	}
	attempts := []attempt{
		// Fields that the database keeps for the account.
		{"denied", `UPDATE activities SET rule_pending_gear_ids='{}' WHERE id=$1`, []any{activity}},
		{"denied", `UPDATE activities SET rule_unavailable_sources='{}', rule_gear_handoff_until=NULL WHERE id=$1`, []any{activity}},
		{"denied", `UPDATE activities SET user_id=$2 WHERE id=$1`, []any{activity, other.userID}},
		{"denied", `DELETE FROM activities WHERE id=$1`, []any{activity}},
		{"denied", `UPDATE workshop_accounts SET taken_over_at=now() WHERE user_id=$1`, []any{fx.userID}},
		{"denied", `UPDATE workshop_accounts SET revision=revision+1 WHERE user_id=$1`, []any{fx.userID}},
		{"denied", `DELETE FROM workshop_accounts WHERE user_id=$1`, []any{fx.userID}},
		{"denied", `UPDATE tags SET is_system=true, system_code='is_indoor' WHERE user_id=$1`, []any{fx.userID}},
		{"denied", `UPDATE gear_components SET part_number=part_number+1 WHERE user_id=$1`, []any{fx.userID}},
		{"denied", `DELETE FROM gear WHERE id=$1`, []any{fx.gearID}},
		// Rows of another account.
		{"denied", `INSERT INTO gear_components(user_id,id,gear_id,name,type) VALUES ($1,gen_random_uuid(),$2,'Foreign part','chain')`, []any{fx.userID, foreignGear}},
		// The number of a part comes from the counter of its account, also
		// when the row itself would be skipped.
		{"denied", `INSERT INTO gear_components(user_id,id,gear_id,name,type) VALUES ($1,gen_random_uuid(),$2,'Foreign part','chain')`, []any{other.userID, foreignGear}},
		{"denied", `INSERT INTO gear_components(user_id,id,gear_id,name,type) VALUES ($1,$2,$3,'Foreign part','chain') ON CONFLICT (id) DO NOTHING`, []any{other.userID, part, foreignGear}},
		{"nothing", `UPDATE workshop_accounts SET last_part_number=99 WHERE user_id=$1`, []any{other.userID}},
		{"denied", `INSERT INTO tags(user_id,name) VALUES ($1,'Foreign tag')`, []any{other.userID}},
		{"refused", `INSERT INTO activity_tags(activity_id,tag_id) VALUES ($1,$2)`, []any{activity, foreignTag}},
		{"nothing", `UPDATE gear SET name='Taken' WHERE id=$1`, []any{foreignGear}},
		{"nothing", `UPDATE tags SET color='#123456' WHERE id=$1`, []any{foreignTag}},
		{"nothing", `DELETE FROM tags WHERE id=$1`, []any{foreignTag}},
		{"nothing", `UPDATE workshop_accounts SET zone='UTC' WHERE user_id=$1`, []any{other.userID}},
	}
	// Work for later, rights and credentials stay out of reach altogether.
	for _, table := range []string{"activity_sport_changes", "activity_derived_recompute_queue", "import_queue", "background_jobs",
		"users", "agent_accesses", "chat_write_trust", "user_api_keys", "oauth_connections", "object_access_grants"} {
		var column string
		if err := fx.pool.QueryRow(t.Context(), `SELECT quote_ident(attname) FROM pg_attribute
            WHERE attrelid=$1::regclass AND attnum>0 AND NOT attisdropped ORDER BY attnum LIMIT 1`, "public."+table).Scan(&column); err != nil {
			t.Fatal(err)
		}
		attempts = append(attempts,
			attempt{"denied", "INSERT INTO " + table + " DEFAULT VALUES", nil},
			attempt{"denied", "UPDATE " + table + " SET " + column + "=" + column + " WHERE false", nil},
			attempt{"denied", "DELETE FROM " + table + " WHERE false", nil})
	}
	var denied uint64
	for _, a := range attempts {
		if a.want == "denied" {
			denied++
		}
	}
	// A pool of its own counts exactly the refusals this control causes.
	pool, _ := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"permission denied": denied})
	ctx := dbaccount.AsAgent(dbaccount.As(t.Context(), fx.userID))
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if !dbaccount.AgentBound(tx) {
		t.Fatal("expected a session of the assistant")
	}
	for _, a := range attempts {
		var tag pgconn.CommandTag
		err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) (err error) {
			tag, err = sp.Exec(ctx, a.sql, a.args...)
			return err
		})
		pg, _ := errors.AsType[*pgconn.PgError](err)
		switch {
		case a.want == "denied" && (pg == nil || pg.Code != "42501"):
			t.Errorf("%s: expected a refusal, got %v (%d rows)", a.sql, err, tag.RowsAffected())
		// The link to another account's tag fails on the ownership check.
		case a.want == "refused" && (pg == nil || pg.Code == "42501"):
			t.Errorf("%s: expected a failed check, got %v (%d rows)", a.sql, err, tag.RowsAffected())
		case a.want == "nothing" && (err != nil || tag.RowsAffected() != 0):
			t.Errorf("%s: expected no row, got %v (%d rows)", a.sql, err, tag.RowsAffected())
		}
	}
}

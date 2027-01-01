package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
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
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestActivityToolsMetadata(t *testing.T) {
	reg := NewRegistry()
	RegisterActivityTools(reg)

	names := []string{"aggregate_stats", "aggregate_time_series", "compare_periods", "get_activity_detail", "query_activities", "query_records"}
	for _, name := range names {
		tool := reg.tools[name]
		if tool == nil {
			t.Fatalf("tool %q was not registered", name)
		}
		if tool.Permission != PermissionRead || !tool.IsUserOwned || tool.ExecuteRead == nil {
			t.Fatalf("unexpected metadata for %s: %#v", name, tool)
		}
	}
	if tool := reg.tools["preview_activity_selection"]; tool == nil {
		t.Fatal("tool \"preview_activity_selection\" was not registered")
	} else if tool.Permission != PermissionRead || tool.AuditMode != AuditPreview || tool.ExecutePreview == nil {
		t.Fatalf("unexpected preview metadata: %#v", tool)
	}
	for _, name := range []string{"update_activity_metadata", "rename_activity", "tag_activity", "bulk_tag_activities"} {
		tool := reg.tools[name]
		if tool == nil {
			t.Fatalf("write tool %q was not registered", name)
		}
		if tool.Permission != PermissionWriteSafe || !tool.RequiresConfirmation || !tool.IsUserOwned {
			t.Fatalf("unexpected write metadata for %s: %#v", name, tool)
		}
	}
	if err := reg.ValidateSchemas(); err != nil {
		t.Fatalf("activity tool schemas must validate: %v", err)
	}
}

func buildQueryActivitiesSQL(userID string, args queryActivitiesArgs, now time.Time) (string, []any, map[string]any, error) {
	return fixtureRecordings(userID, args.criteria(false), defaultActivitySelectionDays, now, args.query)
}

func buildQueryRecordsSQL(userID string, args queryRecordsArgs, now time.Time) (string, []any, map[string]any, error) {
	return fixtureRecordings(userID, args.criteria(args.AllHistory), defaultActivityTrendDays, now, args.query)
}

func fixtureRecordings(userID string, c activitySelectionCriteria, days int, now time.Time, query recordingQuery) (string, []any, map[string]any, error) {
	w, err := prepareWindow(c, days, func() (time.Time, error) { return database.CalendarDay(now), nil })
	if err != nil {
		return "", nil, nil, err
	}
	sql, params := query(userID, w, database.OutingCalendar{})
	return sql, params, w.criteria, nil
}

func TestBuildQueryActivitiesSQLFiltersByUserFirst(t *testing.T) {
	gearID := uuid.New().String()
	var input queryActivitiesArgs
	input.SportType = "running"
	input.IsVirtual = new(false)
	input.IsCommute = new(true)
	input.Days = new(14)
	input.MinDistanceKM = new(5.5)
	input.TitleSearch = "trail"
	input.GearID = gearID
	input.Limit = new(99)
	input.SortBy = "distance"
	sql, params, _, err := buildQueryActivitiesSQL("user-1", input, time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		" WHERE a.user_id = $1",
		"local_day >= $2::date",
		"local_day <= $3::date",
		"a.sport_type = $4",
		"a.is_virtual = $5",
		"a.is_commute = $6",
		"a.distance_m >= $7",
		"a.title ILIKE $8",
		"aga.activity_id = a.id AND aga.user_id = a.user_id AND aga.role_key = 'primary' AND aga.gear_id = $9",
		"ORDER BY net.net_distance_m DESC NULLS LAST LIMIT 50",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("query SQL missing %q:\n%s", want, sql)
		}
	}
	if strings.Contains(sql, "gear_id = '"+gearID+"'") {
		t.Fatalf("gear_id must be parameterized, got SQL:\n%s", sql)
	}
	wantParams := []any{"user-1", "2026-04-29", "2026-05-12", "running", false, true, 5500.0, "%trail%"}
	if !reflect.DeepEqual(params[:8], wantParams) {
		t.Fatalf("params prefix mismatch:\nwant %#v\ngot  %#v", wantParams, params[:8])
	}
	if _, ok := params[8].(uuid.UUID); !ok {
		t.Fatalf("gear_id param must be parsed uuid.UUID, got %T", params[8])
	}
}

func TestBuildQueryActivitiesSQLFiltersByVisitedCountryCodes(t *testing.T) {
	var input queryActivitiesArgs
	input.CountryCodes = []string{"ch", "IT", "bad"}
	sql, params, _, err := buildQueryActivitiesSQL("user-1", input, time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, "a.visited_country_codes && $4::text[]") {
		t.Fatalf("query SQL missing visited-country filter:\n%s", sql)
	}
	if !reflect.DeepEqual(params[3], []string{"CH", "IT"}) {
		t.Fatalf("country params = %#v, want CH/IT", params[3])
	}
}

func TestBuildQueryActivitiesSQLSupportsDateMaxDistanceAndTag(t *testing.T) {
	var input queryActivitiesArgs
	input.DateFrom = "2026-01-01"
	input.DateTo = "2026-01-31"
	input.MaxDistanceKM = new(12.5)
	input.TagName = "Intervalle"
	sql, params, _, err := buildQueryActivitiesSQL("user-1", input, time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		" WHERE a.user_id = $1",
		"local_day >= $2::date",
		"local_day <= $3::date",
		"a.distance_m <= $4",
		"t.user_id = $1 AND lower(t.name) = lower($5)",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("query SQL missing %q:\n%s", want, sql)
		}
	}
	wantParams := []any{
		"user-1",
		"2026-01-01",
		"2026-01-31",
		12500.0,
		"Intervalle",
	}
	if !reflect.DeepEqual(params, wantParams) {
		t.Fatalf("params mismatch:\nwant %#v\ngot  %#v", wantParams, params)
	}
}

func TestActivitySelectionDefaultsToBoundedRecentWindow(t *testing.T) {
	plan, err := buildActivitySelectionPlan("user-1", activitySelectionCriteria{SportType: "running"}, time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC), ownRecording)
	if err != nil {
		t.Fatal(err)
	}
	where := strings.Join(plan.Conditions, " AND ")
	if !strings.Contains(where, "a.user_id = $1") || !strings.Contains(where, "a.started_at >= $2") {
		t.Fatalf("selection did not apply default date bound:\n%s", where)
	}
	if got := plan.CriteriaForResponse["default_days_applied"]; got != true {
		t.Fatalf("default_days_applied = %#v, want true", got)
	}
	if got := plan.CriteriaForResponse["days"]; got != defaultActivitySelectionDays {
		t.Fatalf("days = %#v, want %d", got, defaultActivitySelectionDays)
	}
	if !reflect.DeepEqual(plan.Params[:2], []any{"user-1", dateOnly(2026, 4, 12)}) {
		t.Fatalf("params prefix = %#v", plan.Params[:2])
	}
}

func TestActivitySelectionResolvesNaturalSportQuery(t *testing.T) {
	plan, err := buildActivitySelectionPlan("user-1", activitySelectionCriteria{
		SportQuery: "last swim",
		Days:       new(365),
	}, time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC), ownRecording)
	if err != nil {
		t.Fatal(err)
	}
	where := strings.Join(plan.Conditions, " AND ")
	if !strings.Contains(where, "a.sport_type = $3") {
		t.Fatalf("selection did not add sport_type filter:\n%s", where)
	}
	if got := plan.Params[2]; got != "swimming" {
		t.Fatalf("sport_type param = %#v, want swimming", got)
	}
	if got := plan.CriteriaForResponse["sport_query"]; got != "last swim" {
		t.Fatalf("sport_query response = %#v, want original query", got)
	}
}

func (a activityAggregate) fixtureQuery(userID string, now time.Time) (string, []any, map[string]any, error) {
	selection, err := a.prepare(func() (time.Time, error) { return database.CalendarDay(now), nil })
	if err != nil {
		return "", nil, nil, err
	}
	sql, args := a.query(a.metrics[0], userID, selection, database.OutingCalendar{})
	return sql, args, selection.criteria, nil
}

func fixtureComparison(ctx context.Context, deps *Deps, userID string, now time.Time) (map[string]any, error) {
	from, to := sinceDate(now, 30).Format(time.DateOnly), sinceDate(now, -1).Format(time.DateOnly)
	raw, _ := json.Marshal(comparePeriodsArgs{Period1Start: from, Period1End: to, Period2Start: from, Period2End: to})
	result, err := executeComparePeriods(ctx, deps, userID, raw)
	if err != nil {
		return nil, err
	}
	return result.(map[string]any)["period1"].(map[string]any), nil
}

func TestStatisticsResolveNaturalSportQueryAndDefaultPeriod(t *testing.T) {
	now := time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC)
	var stats aggregateStatsArgs
	stats.SportQuery = "Freiwasserschwimmen"
	_, params, _, err := stats.aggregate().fixtureQuery("user-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{"user-1", "swimming", "open_water", "2026-04-13", "2026-05-12"}; !reflect.DeepEqual(params, want) {
		t.Errorf("aggregate params = %#v, want %#v", params, want)
	}
	var series aggregateTimeSeriesArgs
	series.SportQuery = "Gravel"
	_, params, criteria, err := series.aggregate().fixtureQuery("user-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{"user-1", "cycling", "gravel_cycling", "2025-05-13", "2026-05-12"}; !reflect.DeepEqual(params, want) {
		t.Errorf("time series params = %#v, want %#v", params, want)
	}
	if criteria["days"] != 365 {
		t.Errorf("time series days = %#v, want 365 by default", criteria["days"])
	}
	var records queryRecordsArgs
	records.SportQuery = "MTB"
	records.AllHistory = true
	_, params, criteria, err = buildQueryRecordsSQL("user-1", records, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{"user-1", "cycling", "mountain"}; !reflect.DeepEqual(params, want) || criteria["all_history"] != true {
		t.Errorf("records params = %#v, criteria = %v, want %#v", params, criteria, want)
	}
}

func TestActivitySelectionRejectsConflictingNaturalSportQuery(t *testing.T) {
	_, err := buildActivitySelectionPlan("user-1", activitySelectionCriteria{
		SportQuery: "last swim",
		SportType:  "running",
		Days:       new(365),
	}, time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC), ownRecording)
	if err == nil || !strings.Contains(err.Error(), "sport_query conflicts with sport_type") {
		t.Fatalf("err = %v, want sport_query conflict", err)
	}
}

func TestActivityToolsCountMergedRecordingsOnce(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	merged := insertActivityToolActivity(t, pool, userID, "Merged ride")
	source := insertActivityToolActivity(t, pool, userID, "Original recording")
	if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, merged, source); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3)`, merged, source, userID); err != nil {
		t.Fatal(err)
	}
	deps := &Deps{Readonly: pool}
	now := time.Now().UTC()

	sql, params, _, err := aggregateStatsArgs{Metric: "count"}.aggregate().fixtureQuery(userID, now)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil || len(rows) != 1 || rows[0]["activity_count"] != int64(1) {
		t.Fatalf("aggregate = %v, err = %v; want one activity", rows, err)
	}
	period, err := fixtureComparison(ctx, deps, userID, now)
	if err != nil || period["count"] != int64(1) {
		t.Fatalf("period = %v, err = %v; want one activity", period, err)
	}
	secondary := insertActivityToolActivity(t, pool, userID, "Group recording")
	if _, err := pool.Exec(ctx, `UPDATE activities SET is_group_secondary = true WHERE id = $1`, secondary); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_geo_tags (activity_id, category, name, ele_m)
		SELECT unnest($1::uuid[]), 'summit', 'Test Summit', 1234`, []string{merged, source, secondary}); err != nil {
		t.Fatal(err)
	}
	summits := queryGeoFeaturesArgs{FeatureType: "summit"}
	places, err := buildGeoVisitsSQL(userID, summits, now)
	if err != nil {
		t.Fatal(err)
	}
	var features int64
	if err := pool.QueryRow(ctx, places.countSQL(), places.params...).Scan(&features); err != nil || features != 1 {
		t.Fatalf("geo feature count = %d, err = %v; want one visit", features, err)
	}
	if rows, err := queryRowsForUser(ctx, deps, userID, places.listSQL(summits), places.params...); err != nil || len(rows) != 1 {
		t.Fatalf("geo features = %v, err = %v; want one visit", rows, err)
	}
	summits.ActivityIDs = []string{source}
	places, err = buildGeoVisitsSQL(userID, summits, now)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := queryRowsForUser(ctx, deps, userID, places.listSQL(summits), places.params...); err != nil || len(rows) != 1 {
		t.Fatalf("geo features of a named activity = %v, err = %v; want its visit", rows, err)
	}
	routesSQL, params, _, err := buildSearchRoutesSQL(userID, searchRoutesArgs{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := queryRowsForUser(ctx, deps, userID, routesSQL, params...); err != nil || len(rows) != 1 {
		t.Fatalf("routes = %v, err = %v; want one activity", rows, err)
	}
	found := selectRecordings(t, deps, userID, `{"days":30}`)
	if found.Count != 1 {
		t.Fatalf("activity search = %+v; want one activity", found)
	}
	for query, want := range map[string]int{"Merged": 1, "Original": 0, "Group": 0} {
		raw, err := json.Marshal(resolveEntityArgs{EntityType: "activity", Query: query})
		if err != nil {
			t.Fatal(err)
		}
		got, err := executeResolveEntity(ctx, deps, userID, raw)
		if err != nil {
			t.Fatal(err)
		}
		if n := got.(map[string]any)["count"]; n != want {
			t.Errorf("activities named %q = %v, want %d", query, n, want)
		}
	}
	named := selectRecordings(t, deps, userID, `{"activity_ids":`+idList(source)+`}`)
	if named.Count != 1 {
		t.Fatalf("activity named by ID = %+v; want it reachable", named)
	}
}

func TestActivityDetailAndRouteIDsAreText(t *testing.T) {
	f := newActivityFixture(t)
	id := insertActivityToolActivity(t, f.pool, f.userID, "Morning ride")
	args := fmt.Sprintf(`{"activity_id":%q}`, id)
	detail := f.read(t, "get_activity_detail", args)["activity"].(map[string]any)
	routes := f.read(t, "search_routes", args)["routes"].([]map[string]any)
	if len(routes) != 1 {
		t.Fatalf("expected one route, got %d", len(routes))
	}
	for name, row := range map[string]map[string]any{"get_activity_detail": detail, "search_routes": routes[0]} {
		if row["id"] != id {
			t.Errorf("%s returned id %v (%T), want %q", name, row["id"], row["id"], id)
		}
	}
}

func TestBuildActivityDetailSQLFiltersUserFirst(t *testing.T) {
	activityID := uuid.New().String()
	args, err := recordingInput("get_activity_detail", detailSchema, json.RawMessage(fmt.Sprintf(`{"activity_id":%q}`, activityID)))
	sql, params := buildActivityDetailSQL("user-1", args, database.OutingCalendar{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, "WHERE a.user_id = $1 AND a.id = $2") {
		t.Fatalf("detail SQL must filter user first:\n%s", sql)
	}
	if !strings.Contains(sql, "ap.user_id = a.user_id") {
		t.Fatalf("photo count must be user-scoped:\n%s", sql)
	}
	if params[0] != "user-1" {
		t.Fatalf("user id must be first param: %#v", params)
	}
	if _, ok := params[1].(uuid.UUID); !ok {
		t.Fatalf("activity_id param must be parsed uuid.UUID, got %T", params[1])
	}
}

func TestActivityArgDefaults(t *testing.T) {
	var args queryActivitiesArgs
	if err := json.Unmarshal([]byte(`{}`), &args); err != nil {
		t.Fatal(err)
	}
	_, _, criteria, err := buildQueryActivitiesSQL("user-1", args, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := criteria["days"]; got != 30 {
		t.Fatalf("default days = %v, want 30", got)
	}
	if got := args.limit(); got != 10 {
		t.Fatalf("default limit = %d, want 10", got)
	}
	if got := (queryRecordsArgs{Limit: new(99)}).limit(); got != 20 {
		t.Fatalf("records limit = %d, want at most 20", got)
	}
}

func TestQueryActivitiesExecutesWithOwnershipIsolation(t *testing.T) {
	pool := testdb.Open(t)
	userA := insertActivityToolUser(t, pool)
	userB := insertActivityToolUser(t, pool)
	ownActivity := insertActivityToolActivity(t, pool, userA, "Eigene Runde")
	insertActivityToolActivity(t, pool, userB, "Fremde Runde")

	deps := &Deps{DB: &database.DB{Pool: pool}, Readonly: testdb.OpenReadonly(t)}
	result, err := executeQueryActivities(t.Context(), deps, userA, json.RawMessage(`{"days":30,"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	activities := result.(map[string]any)["activities"].([]map[string]any)
	if len(activities) != 1 {
		t.Fatalf("activities len = %d, want 1: %#v", len(activities), activities)
	}
	if activities[0]["id"] != ownActivity || activities[0]["title"] != "Eigene Runde" {
		t.Fatalf("unexpected activity result: %#v", activities[0])
	}
}

func TestRenameActivityWriteToolUpdatesTitle(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	old := strings.Repeat("ü", 150)
	activityID := insertActivityToolActivity(t, pool, userID, old)
	detail, err := executeGetActivityDetail(t.Context(), &Deps{Readonly: testdb.OpenReadonly(t)}, userID, fmt.Appendf(nil, `{"activity_id":%q}`, activityID))
	if err != nil {
		t.Fatal(err)
	}
	displayed := detail.(map[string]any)["activity"].(map[string]any)["title"].(string)
	envelope := activityWriteEnvelope(t, pool, userID, "rename_activity")
	sessionID := uuid.NewString()
	args := json.RawMessage(fmt.Appendf(nil, `{"activity_id":%q,"title":%q}`, activityID, displayed+"\n\u202e mit\tAnna  "))

	card, err := envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-rename", ToolName: "rename_activity", Args: args,
	})
	if err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	if card.SummaryParams["title"] != old+" mit Anna" {
		t.Fatalf("unexpected title on card: %q", card.SummaryParams["title"])
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-rename")
	if _, err := envelope.ExecuteConfirmed(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-rename", ToolName: "rename_activity", Args: args,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	var title string
	if err := pool.QueryRow(context.Background(), `SELECT title FROM activities WHERE id = $1`, activityID).Scan(&title); err != nil {
		t.Fatalf("select title: %v", err)
	}
	if title != card.SummaryParams["title"] {
		t.Fatalf("stored title %q differs from card %q", title, card.SummaryParams["title"])
	}
}

func TestActivityWritesRejectEmptyCleanedTitle(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	id := insertActivityToolActivity(t, pool, user, "Original")
	for _, tool := range []*Tool{RenameActivityTool(), UpdateActivityMetadataTool()} {
		t.Run(tool.Name, func(t *testing.T) {
			env := activityWriteEnvelope(t, pool, user, tool.Name)
			for _, title := range []string{" \n\u202e", "\t", "\u200b"} {
				fields := fmt.Sprintf(`"title":%q`, title)
				if tool.Name == "update_activity_metadata" {
					fields = `"fields":{` + fields + `}`
				}
				args := json.RawMessage(fmt.Appendf(nil, `{"activity_id":%q,%s}`, id, fields))
				_, err := env.PrepareConfirmation(ctx, ToolExecutionRequest{
					Access: agent.Assistant(),
					UserID: user, SessionID: uuid.NewString(), ToolCallID: "empty", ToolName: tool.Name, Args: args,
				})
				if !errors.As(err, new(agent.ToolInputError)) {
					t.Errorf("prepare %q: want ToolInputError, got %v", title, err)
				}
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_, err = tool.ExecuteWrite(ctx, &WriteExecutionDeps{Deps: env.Deps, Tx: tx}, user, args)
				if !errors.As(err, new(agent.ToolInputError)) {
					t.Errorf("write %q: want ToolInputError, got %v", title, err)
				}
				var stored string
				var manual bool
				err = tx.QueryRow(ctx, `SELECT title, COALESCE(title_is_manual,false) FROM activities WHERE id=$1`, id).Scan(&stored, &manual)
				if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
					t.Fatal(rollbackErr)
				}
				if err != nil || stored != "Original" || manual {
					t.Errorf("after rejection: title %q, manual %t, err %v", stored, manual, err)
				}
			}
		})
	}
}

func TestUpdateActivityMetadataCleansTitleWithoutTruncating(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	id := insertActivityToolActivity(t, pool, user, "Original")
	env := activityWriteEnvelope(t, pool, user, "update_activity_metadata")
	long := strings.Repeat("ü", 150)
	req := ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: user, SessionID: uuid.NewString(), ToolCallID: "metadata", ToolName: "update_activity_metadata",
		Args: fmt.Appendf(nil, `{"activity_id":%q,"fields":{"title":%q}}`, id, long+"\n\u202e mit\tAnna  "),
	}
	if _, err := env.PrepareConfirmation(ctx, req); err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, env, req.SessionID, req.ToolCallID)
	if _, err := env.ExecuteConfirmed(ctx, req); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := pool.QueryRow(ctx, `SELECT title FROM activities WHERE id=$1`, id).Scan(&title); err != nil || title != long+" mit Anna" {
		t.Fatalf("stored title %q, err %v", title, err)
	}
}

func TestTagActivityWriteToolMissingTagAsksUser(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Tagrunde")
	envelope := activityWriteEnvelope(t, pool, userID, "tag_activity")
	args := json.RawMessage(`{"activity_id":"` + activityID + `","tag_name":"NochNichtDa","mode":"add"}`)

	_, err := envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-missing-tag", ToolName: "tag_activity", Args: args,
	})
	if !errors.Is(err, errTagNotFound) {
		t.Fatalf("PrepareConfirmation err = %v, want %v", err, errTagNotFound)
	}
}

func TestTagActivityWriteToolAddsExistingTag(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Tagrunde")
	tagID := insertActivityToolTag(t, pool, userID, "Liebling")
	envelope := activityWriteEnvelope(t, pool, userID, "tag_activity")
	sessionID := uuid.NewString()
	args := json.RawMessage(`{"activity_id":"` + activityID + `","tag_name":"Liebling","mode":"add"}`)

	if _, err := envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-tag", ToolName: "tag_activity", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-tag")
	if _, err := envelope.ExecuteConfirmed(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-tag", ToolName: "tag_activity", Args: args,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	var linked bool
	if err := pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2)`,
		activityID, tagID,
	).Scan(&linked); err != nil {
		t.Fatalf("select link: %v", err)
	}
	if !linked {
		t.Fatal("activity_tags link missing")
	}
}

func TestBulkTagActivitiesPrepareAndExecuteUsesPreparedIDsOnly(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userA := insertActivityToolUser(t, pool)
	userB := insertActivityToolUser(t, pool)
	ownMatch := insertActivityToolActivity(t, pool, userA, "Langer Lauf")
	ownNonMatch := insertActivityToolActivity(t, pool, userA, "Kurzer Lauf")
	otherUserActivity := insertActivityToolActivity(t, pool, userB, "Fremder Lauf")
	tagID := insertActivityToolTag(t, pool, userA, "Bulk")

	if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 15000 WHERE id = $1`, ownMatch); err != nil {
		t.Fatalf("update own match: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 3000 WHERE id = $1`, ownNonMatch); err != nil {
		t.Fatalf("update own non-match: %v", err)
	}

	db := &database.DB{Pool: pool}
	deps := &Deps{DB: db, Readonly: testdb.OpenReadonly(t)}
	prepared, err := prepareBulkTagActivities(ctx, deps, userA, json.RawMessage(`{"tag_name":"Bulk","mode":"add"}`),
		referenceTo(t, deps, userA, `{"sport_type":"running","min_distance_km":10,"days":30}`))
	if err != nil {
		t.Fatalf("prepareBulkTagActivities: %v", err)
	}
	var preparedArgs preparedBulkTag
	if err := json.Unmarshal(prepared.Args, &preparedArgs); err != nil {
		t.Fatalf("decode prepared args: %v", err)
	}
	if !reflect.DeepEqual(preparedArgs.ActivityIDs, []string{ownMatch}) {
		t.Fatalf("prepared ids = %#v, want only %s", preparedArgs.ActivityIDs, ownMatch)
	}
	// A request next to the prepared arguments is refused, not selected again.
	mixed := json.RawMessage(strings.Replace(string(prepared.Args), "{", `{"selection_ref":"s1:1",`, 1))
	if _, err := executeBulkTagActivities(ctx, &WriteExecutionDeps{Deps: &Deps{DB: db}}, userA, mixed); err == nil {
		t.Fatal("accepted a request as prepared arguments")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	result, execErr := executeBulkTagActivities(ctx, &WriteExecutionDeps{Deps: &Deps{DB: db}, Tx: tx}, userA, prepared.Args)
	if execErr != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("executeBulkTagActivities: %v", execErr)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if result.(map[string]any)["affected"] != 1 {
		t.Fatalf("result = %#v", result)
	}

	assertActivityTagLinked(t, pool, ownMatch, tagID, true)
	assertActivityTagLinked(t, pool, ownNonMatch, tagID, false)
	assertActivityTagLinked(t, pool, otherUserActivity, tagID, false)
}

func TestBulkTagActivitiesConcurrentWithSingleActivityWriterNoDeadlock(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := insertActivityToolUser(t, pool)
	db := &database.DB{Pool: pool}

	actIDs := make([]string, 6)
	for i := range actIDs {
		actIDs[i] = insertActivityToolActivity(t, pool, userID, fmt.Sprintf("BatchRace-%d", i))
	}
	tagID := insertActivityToolTag(t, pool, userID, "BatchRaceTag")

	addRaw, err := json.Marshal(preparedBulkTag{TagID: tagID, TagName: "BatchRaceTag", Mode: "add", ActivityIDs: actIDs})
	if err != nil {
		t.Fatalf("marshal add args: %v", err)
	}
	remRaw, err := json.Marshal(preparedBulkTag{TagID: tagID, TagName: "BatchRaceTag", Mode: "remove", ActivityIDs: actIDs})
	if err != nil {
		t.Fatalf("marshal remove args: %v", err)
	}

	const rounds = 12
	for r := range rounds {
		start := make(chan struct{})
		errc := make(chan error, 3)
		var wg sync.WaitGroup

		// Worker 1: bulk_tag_activities over all 6 activities in one transaction.
		batchPayload := addRaw
		if r%2 == 1 {
			batchPayload = remRaw
		}
		wg.Go(func() {
			<-start
			tx, err := pool.Begin(ctx)
			if err != nil {
				errc <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := executeBulkTagActivities(ctx, &WriteExecutionDeps{Deps: &Deps{DB: db}, Tx: tx}, userID, batchPayload); err != nil {
				errc <- fmt.Errorf("bulk_tag_activities round %d: %w", r, err)
				return
			}
			errc <- tx.Commit(ctx)
		})

		// Worker 2: single-activity AssignActivitiesToTag on the last activity (reverse lock risk if batch didn't prelock).
		wg.Go(func() {
			<-start
			if _, err := db.AssignActivitiesToTag(ctx, tagID, userID, []string{actIDs[len(actIDs)-1]}); err != nil {
				errc <- fmt.Errorf("AssignActivitiesToTag round %d: %w", r, err)
				return
			}
			errc <- nil
		})

		// Worker 3: single-activity AssignAgentTagTx on a middle activity.
		wg.Go(func() {
			<-start
			tx, err := pool.Begin(ctx)
			if err != nil {
				errc <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, _, err := db.AssignAgentTagTx(ctx, tx, tagID, userID, []string{actIDs[len(actIDs)/2]}, "add"); err != nil {
				errc <- fmt.Errorf("AssignAgentTagTx round %d: %w", r, err)
				return
			}
			errc <- tx.Commit(ctx)
		})

		close(start)
		wg.Wait()
		close(errc)
		for err := range errc {
			if err != nil {
				t.Fatalf("round %d deadlock or error: %v", r, err)
			}
		}
	}

	// The names at the activities match the assignments after concurrent batch + single writes.
	var differing int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM tags t JOIN activities a ON a.user_id = t.user_id
		WHERE t.id = $1 AND (t.name = ANY(COALESCE(a.tags, '{}')))
		   <> EXISTS (SELECT 1 FROM activity_tags WHERE activity_id = a.id AND tag_id = t.id)
	`, tagID).Scan(&differing); err != nil {
		t.Fatalf("compare names and assignments: %v", err)
	}
	if differing != 0 {
		t.Fatalf("%d activities whose names and assignments differ, want none", differing)
	}
}

func insertActivityToolUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.New().String()
	email := fmt.Sprintf("agent-tools-%s@example.com", id[:8])
	username := fmt.Sprintf("agenttools_%s", id[:8])
	_, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, display_name, timezone, email_verified, registration_source)
		VALUES ($1, $2, $3, 'Agent Tools Test', 'UTC', true, 'test')
	`, id, username, email)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id)
	})
	return id
}

func insertActivityToolActivity(t *testing.T, pool *pgxpool.Pool, userID, title string) string {
	t.Helper()
	id := uuid.New().String()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO activities (
			id, user_id, title, sport_type, started_at, distance_m, elapsed_time_s,
			avg_speed_ms, elevation_gain_m, is_electric, is_indoor, is_virtual, is_commute
		)
		VALUES ($1, $2, $3, 'running', now() - interval '1 day', 5000, 1800, 2.77, 42, false, false, false, false)
	`, id, userID, title)
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return id
}

func insertActivityToolTag(t *testing.T, pool *pgxpool.Pool, userID, name string) string {
	t.Helper()
	id := uuid.NewString()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO tags (id, user_id, name, color, text_color, category) VALUES ($1, $2, $3, '#6366F1', '#FFFFFF', 'custom')`,
		id, userID, name,
	)
	if err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	return id
}

func assertActivityTagLinked(t *testing.T, pool *pgxpool.Pool, activityID, tagID string, want bool) {
	t.Helper()
	var linked bool
	if err := pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2)`,
		activityID, tagID,
	).Scan(&linked); err != nil {
		t.Fatalf("select activity tag link: %v", err)
	}
	if linked != want {
		t.Fatalf("activity %s tag link = %v, want %v", activityID, linked, want)
	}
}

func activityWriteEnvelope(t *testing.T, pool *pgxpool.Pool, userID string, allowedTools ...string) *ExecutionEnvelope {
	t.Helper()
	db := &database.DB{Pool: pool}
	reg := NewRegistry()
	for _, tool := range WriteActivityTools() {
		registerWorking(reg, tool)
	}
	return NewExecutionEnvelope(reg, &Deps{
		DB:       db,
		Readonly: pool,
		Audit:    agent.NewAuditWriter(db),
		Confirm:  agent.NewConfirmationManager(5 * time.Minute),
		Access:   grantedAccess(allowedTools...),
	})
}

func TestDurationAndBatchSelectionKeepParentAndLeg(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	parent := insertActivityToolActivity(t, pool, user, "Combined")
	leg := insertActivityToolActivity(t, pool, user, "Leg")
	if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id=CASE WHEN id=$2 THEN $3::uuid END, moving_time_s=60 WHERE user_id=$1`, user, leg, parent); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	query, args, _, err := aggregateStatsArgs{Metric: "total_duration", AllHistory: true}.aggregate().fixtureQuery(user, now)
	if err != nil {
		t.Fatal(err)
	}
	var hours float64
	var count int
	if err := pool.QueryRow(ctx, query, args...).Scan(&hours, &count); err != nil || count != 1 || hours != 0.5 {
		t.Fatalf("hours %v count %v error %v", hours, count, err)
	}
	selection := selectRecordings(t, &Deps{Readonly: testdb.OpenReadonly(t)}, user, `{"all_history":true}`)
	if selection.Count != 2 || len(selection.IDs) != 2 || !slices.Contains(selection.IDs, parent) || !slices.Contains(selection.IDs, leg) {
		t.Fatalf("batch: %+v", selection)
	}
}

// A search and the write tools reach every visible activity, also those that
// sums leave out.
func TestAssistantSelectsVisibleActivities(t *testing.T) {
	now := time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC)
	counted, visible := database.CountedActivitySQL(database.CountingTotals), database.VisibleActivitySQL()
	check := func(name, conditions string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(conditions, visible) || strings.Contains(conditions, counted) {
			t.Errorf("%s selects the wrong activities:\n%s", name, conditions)
		}
	}
	sql, _, _, err := buildQueryActivitiesSQL("user-1", queryActivitiesArgs{}, now)
	_, where, _ := strings.Cut(sql, " WHERE a.user_id = $1 AND local_day")
	check("search", where, err)
	plan, err := buildActivitySelectionPlan("user-1", activitySelectionCriteria{}, now, ownRecording)
	if err != nil {
		t.Fatal(err)
	}
	check("selection for write tools", strings.Join(plan.Conditions, " AND "), nil)
}

// The sums of the assistant follow the statistics, also with the rights of its
// restricted database login.
func TestActivityToolSumsLeaveOutExcludedActivities(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	insertActivityToolActivity(t, pool, userID, "Counted ride")
	excluded := insertActivityToolActivity(t, pool, userID, "Excluded race")
	leg := insertActivityToolActivity(t, pool, userID, "Leg of the race")
	if _, err := pool.Exec(ctx, `UPDATE activities SET exclude_from_stats = (id = $1), parent_id = CASE WHEN id = $2 THEN $1::uuid END
		WHERE id IN ($1, $2)`, excluded, leg); err != nil {
		t.Fatal(err)
	}
	deps := &Deps{Readonly: testdb.OpenReadonly(t)}
	now := time.Now().UTC()
	sql, params, _, err := aggregateStatsArgs{Metric: "count"}.aggregate().fixtureQuery(userID, now)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil || len(rows) != 1 || rows[0]["activity_count"] != int64(1) {
		t.Errorf("aggregate = %v, err = %v; want one activity", rows, err)
	}
	period, err := fixtureComparison(ctx, deps, userID, now)
	if err != nil || period["count"] != int64(1) {
		t.Errorf("period = %v, err = %v; want one activity", period, err)
	}
	sql, params, _, err = buildQueryRecordsSQL(userID, queryRecordsArgs{}, now)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil || len(rows) != 1 || rows[0]["title"] != "Counted ride" {
		t.Errorf("records = %v, err = %v; want the counted ride", rows, err)
	}
	sql, params, _, err = buildQueryActivitiesSQL(userID, queryActivitiesArgs{}, now)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil || len(rows) != 3 {
		t.Fatalf("listed = %d, err = %v; want all activities", len(rows), err)
	}
	for _, row := range rows {
		if want := row["title"] != "Counted ride"; row["excluded_from_stats"] != want {
			t.Errorf("%v: excluded = %v, want %t", row["title"], row["excluded_from_stats"], want)
		}
	}
}

// Insert between comparison reads. A second transaction would see two
// activities in the second half even though the ranges overlap exactly.
type comparisonTrace struct {
	reads  int
	change func()
}

func (tr *comparisonTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, " AS total_duration_s") {
		tr.reads++
		if tr.reads == 2 {
			tr.change()
		}
	}
	return ctx
}
func (*comparisonTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestActivityComparisonSharesCalendarSnapshot(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	insert := func(zone string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO activities(user_id,started_at,sport_type,timezone) VALUES($1,'2025-12-31 23:30:00Z','running',$2)`, user, zone); err != nil {
			t.Fatal(err)
		}
	}
	insert("Europe/Berlin")
	insert("Unknown/Zone")
	insert("+15:00")
	cfg := testdb.OpenReadonly(t).Config()
	tr := &comparisonTrace{change: func() { insert("UTC+14:00") }}
	cfg.ConnConfig.Tracer = tr
	cfg.ConnConfig.RuntimeParams["timezone"] = "Pacific/Honolulu"
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	deps := &Deps{Readonly: reader}
	const args = `{"period1_start":" 2026-01-01 ","period1_end":"2026-01-01","period2_start":"2026-01-01","period2_end":"2026-01-01"}`
	for _, want := range []int64{1, 2} {
		result, err := executeComparePeriods(ctx, deps, user, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"period1", "period2"} {
			row := result.(map[string]any)[key].(map[string]any)
			if row["count"] != want || row["range"] != "2026-01-01 - 2026-01-01" {
				t.Errorf("%s: %+v", key, row)
			}
		}
	}
	if _, err := executeAggregateStats(ctx, deps, user, json.RawMessage(`{}`)); err == nil {
		t.Error("defaulted despite missing profile reader")
	}
	for _, tc := range []struct{ bucket, key string }{{"day", "2026-01-01"}, {"week", "2025-12-29"}, {"month", "2026-01-01"}, {"year", "2026-01-01"}} {
		result, err := executeAggregateTimeSeries(ctx, deps, user, fmt.Appendf(nil, `{"date_from":"2026-01-01","metric":"avg_heart_rate","bucket":%q}`, tc.bucket))
		if err != nil {
			t.Fatal(err)
		}
		rows := result.(map[string]any)["data"].([]map[string]any)
		if len(rows) != 1 || rows[0]["period"] != tc.key || rows[0]["activity_count"] != int64(2) || rows[0]["value"] != nil {
			t.Error(rows)
		}
	}
}

func TestActivityCalendarKeepsUnrelatedParameterError(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO activities(user_id,started_at,sport_type,timezone) VALUES($1,'2026-01-01Z','running','Unknown/Zone')`, user); err != nil {
		t.Fatal(err)
	}
	calls := 0
	err := withStatistics(ctx, &Deps{Readonly: testdb.OpenReadonly(t)}, user, func(tx pgx.Tx, _ database.OutingCalendar) error {
		calls++
		_, err := tx.Exec(ctx, `SELECT jsonb_array_length('{}'::jsonb)`)
		return err
	})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "22023" || calls != 1 {
		t.Errorf("%d reads, got %v", calls, err)
	}
}

func TestRecordingCadenceUnits(t *testing.T) {
	// The activity view checks this same fixture against its field labels.
	raw, err := os.ReadFile("testdata/cadence_units.json")
	if err != nil {
		t.Fatal(err)
	}
	var units map[string]string
	if err := json.Unmarshal(raw, &units); err != nil {
		t.Fatal(err)
	}
	sports := sport.AllSports()
	if len(units) != len(sports) {
		t.Fatalf("got %d cadence units for %d sports", len(units), len(sports))
	}
	for _, s := range sports {
		if got, want := cadenceUnit(s.SportType), units[s.SportType]; got != want {
			t.Errorf("%s: got %q, want %q", s.SportType, got, want)
		}
	}
}

func TestRecordingDetails(t *testing.T) {
	f := newActivityFixture(t)
	seed := testdb.SeedOutings(t, f.pool)
	f.userID = seed.UserID
	id := seed.Activities
	read := func(name, section string) map[string]any {
		t.Helper()
		args := fmt.Sprintf(`{"activity_id":" %s ","section":%q}`, strings.ToUpper(id[name]), section)
		result := f.read(t, "get_activity_detail", args)
		if result["section"] != section {
			t.Fatal(result)
		}
		return result["activity"].(map[string]any)
	}
	f.exec(t, `UPDATE activities SET computed_tss=0,tss=35,tss_method='hr_avg',workout_rpe=4,workout_feel=2,
	is_round_trip=false,source='manual',source_device='Recorder',max_cadence=0 WHERE id=$1`, id["ride"])
	row := read("ride", "effort")
	load := row["effort"].(map[string]any)
	if load["source"] != "computed_tss" || load["method"] != "hr_avg" || load["training_load"] != 0.0 || load["workout_rpe"] != 4.0 || load["workout_feel"] != 2.0 || numberValue(row["tss"]) != 35 {
		t.Fatal(row)
	}
	// A load that still counts while a new one is due is given as such.
	if load["calculation_pending"] != false {
		t.Fatal(load)
	}
	f.exec(t, `INSERT INTO activity_derived_recompute_queue (activity_id, user_id) VALUES ($1, $2)`, id["ride"], f.userID)
	load = read("ride", "effort")["effort"].(map[string]any)
	if load["source"] != "computed_tss" || load["calculation_pending"] != true {
		t.Fatal(load)
	}
	f.exec(t, `DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id["ride"])
	for _, pending := range []string{"load", "totals"} {
		f.exec(t, `UPDATE activities SET rule_unavailable_sources=ARRAY[$2::text] WHERE id=$1`, id["ride"], pending)
		load = read("ride", "effort")["effort"].(map[string]any)
		if load["source"] != "tss" || load["training_load"] != 35.0 || load["method"] != nil || load["calculation_pending"] != true {
			t.Fatal(load)
		}
	}
	recording := read("ride", "recording")["recording"].(map[string]any)
	if recording["is_round_trip"] != false || recording["device"] != "Recorder" || recording["source"] != "manual" {
		t.Fatal(recording)
	}
	f.exec(t, `UPDATE activities SET source='Creator export-123.gpx' WHERE id=$1`, id["ride"])
	if got := read("ride", "recording")["recording"].(map[string]any)["source"]; got != "unknown" {
		t.Errorf("unknown creator returned as source: %v", got)
	}
	f.exec(t, `UPDATE activities SET lift_descent_m=500 WHERE id=$1`, id["triathlon bike"])
	metrics := read("triathlon", "metrics")["metrics"].(map[string]any)
	checkLiftPair(t, metrics, "elevation_loss_m", 50, 450)
	for _, name := range []string{"triathlon", "triathlon bike"} {
		f.exec(t, `UPDATE activities SET exclude_lift_subtraction=id=$1 WHERE id IN ($2,$3)`, id[name], id["triathlon"], id["triathlon bike"])
		checkLiftPair(t, read("triathlon", "metrics")["metrics"].(map[string]any), "elevation_loss_m", 450, 450)
	}
	if v, ok := read("duathlon", "metrics")["metrics"].(map[string]any)["elevation_loss_m"]; !ok || v != nil {
		t.Error("missing descent must be null")
	}
	metrics = read("ride", "metrics")["metrics"].(map[string]any)
	if metrics["max_cadence"] != 0.0 || metrics["cadence_unit"] != "U/min" || metrics["avg_cadence"] != nil {
		t.Error(metrics)
	}
	if w := read("ride", "weather")["weather"].(map[string]any); w["reading_type"] != "unknown" || w["temp_c"] != nil {
		t.Error(w)
	}
	f.exec(t, `INSERT INTO activity_weather(id,activity_id,reading_type,temp_c,wind_speed_ms,precipitation_mm,condition)
	VALUES ('00000000-0000-4000-8000-000000000002',$1,'midpoint',21,3,4,'free text'),
	       ('00000000-0000-4000-8000-000000000001',$1,'summit',0,NULL,0,'free text')`, id["ride"])
	row = read("ride", "weather")
	w := row["weather"].(map[string]any)
	if w["reading_type"] != "summit" || w["wind_speed_ms"] != nil || w["precipitation_mm"] != 0.0 || w["temp_c"] != row["weather_temp_c"] || w["condition"] != nil {
		t.Fatal(row)
	}
	f.exec(t, `UPDATE activities SET timezone=NULL,started_at='2026-05-02 23:30Z' WHERE id=$1`, id["source"])
	row = read("source", "metrics")
	if row["parent_id"] != nil || row["is_fusion_source"] != true || row["local_date"] != "2026-05-02" || row["excluded_from_stats"] != true {
		t.Error(row)
	}
	for _, tool := range []string{"get_activity_detail", "get_activity_tags"} {
		for _, missing := range []string{id["other ride"], uuid.NewString()} {
			got := f.read(t, tool, fmt.Sprintf(`{"activity_id":%q}`, missing))
			if !reflect.DeepEqual(got, map[string]any{"status": "not_found"}) {
				t.Error(got)
			}
		}
	}
}

func TestRecordingDeviceText(t *testing.T) {
	for _, label := range []string{
		`Watch {"apiKey":"fixture"}`, "Watch api-key=fixture", "GPS Pass\u200bwort: fixture",
		"mot de passe : fixture", "contraseña=fixture", "chiave API: fixture",
		"API-Schlu\u0308ssel: fixture", "cle\u0301 API: fixture",
		"GPS Bearer fixture", "https://example:fixture@example.invalid/",
		middleware.APITokenPrefix + strings.Repeat("x", 43), "sk-" + strings.Repeat("z", 36),
	} {
		if recordingDeviceLabel(label) != nil {
			t.Error("expected a withheld label")
		}
	}
	if got := recordingDeviceLabel("Modèle Q\nFile 008"); got != "Modèle Q File 008" {
		t.Errorf("device = %v", got)
	}
}

func TestRecordingDeviceLabel(t *testing.T) {
	f := newActivityFixture(t)
	activity := insertActivityToolActivity(t, f.pool, f.userID, "Test ride")
	const imported = "Model Q - File 008"
	var device string
	if err := f.pool.QueryRow(t.Context(), `INSERT INTO devices(user_id,type,serial_number)
        VALUES ($1,'recorder',873295125) RETURNING id`, f.userID).Scan(&device); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE activities SET recording_device_id=$2 WHERE id=$1`, activity, device)
	check := func(want any) {
		t.Helper()
		data := f.read(t, "get_activity_detail", fmt.Sprintf(`{"activity_id":%q,"section":"recording"}`, activity))
		recording := data["activity"].(map[string]any)["recording"].(map[string]any)
		if got, ok := recording["device"]; !ok || got != want {
			t.Errorf("device = %#v, want %#v", got, want)
		}
		raw, err := json.Marshal(data)
		if err != nil || strings.Contains(string(raw), device) || strings.Contains(string(raw), "873295125") {
			t.Error("unexpected device metadata")
		}
	}
	// Compare the detail returned to ActivityContextCard with the same recording in chat.
	for _, custom := range []any{nil, "", "Restored watch"} {
		for _, product := range []any{nil, "", imported} {
			f.exec(t, `UPDATE devices SET custom_name=$2,product_name=$3 WHERE id=$1`, device, custom, product)
			for _, source := range []any{nil, "", "Track recorder"} {
				f.exec(t, `UPDATE activities SET source_device=$2 WHERE id=$1`, activity, source)
				app, err := f.db.GetActivity(t.Context(), activity)
				if err != nil {
					t.Fatal(err)
				}
				var want any
				for _, label := range []*string{app.RecordingDeviceName, app.SourceDevice} {
					if label != nil && *label != "" {
						want = *label
						break
					}
				}
				check(want)
			}
		}
	}
	for _, change := range []struct {
		name string
		want any
	}{{"Blue watch", "Blue watch"}, {"GPS password: fixture", nil}, {"", imported}} {
		if d, err := f.db.UpdateHWDeviceCustomName(t.Context(), device, change.name); err != nil || d == nil {
			t.Fatalf("rename: %v", err)
		}
		check(change.want)
	}
	f.exec(t, `UPDATE devices SET user_id=$2, custom_name='Other watch' WHERE id=$1`, device, insertActivityToolUser(t, f.pool))
	check("Track recorder")
	f.exec(t, `UPDATE activities SET recording_device_id=NULL,source_device='GPS API-Schlüssel: fixture' WHERE id=$1`, activity)
	check(nil)
}

func TestRecordingTags(t *testing.T) {
	f := newActivityFixture(t)
	seed := testdb.SeedOutings(t, f.pool)
	f.userID = seed.UserID
	id := seed.Activities
	read := func(name string, offset int) map[string]any {
		t.Helper()
		return f.read(t, "get_activity_tags", fmt.Sprintf(`{"activity_id":%q,"offset":%d}`, id[name], offset))
	}
	f.exec(t, `WITH grp AS (INSERT INTO recording_groups (user_id,primary_activity_id,primary_choice) VALUES ($1,$2,'user') RETURNING id)
 INSERT INTO recording_group_members(group_id,activity_id) SELECT grp.id,m.id FROM grp,unnest(ARRAY[$2,$3]::uuid[]) m(id)`, seed.UserID, id["triathlon"], id["ride"])
	f.exec(t, `INSERT INTO activity_tags(activity_id,tag_id,assigned_by) VALUES($1,$2,'rule')`, id["ride"], seed.Brick)
	// SeedOutings deliberately attaches the other account's ride to this
	// triathlon. Require that relationship for the negative control.
	var linked bool
	if err := f.pool.QueryRow(t.Context(), `SELECT parent_id=$1 AND user_id=$2 FROM activities WHERE id=$3`, id["triathlon"], seed.OtherID, id["other ride"]).Scan(&linked); err != nil || !linked {
		t.Fatalf("inconsistent parent fixture: linked=%v, err=%v", linked, err)
	}
	f.exec(t, `WITH foreign_tag AS (INSERT INTO tags(user_id,name,color) VALUES($1,'brick','#112233') RETURNING id)
 INSERT INTO activity_tags(activity_id,tag_id) SELECT $2,id FROM foreign_tag`, seed.OtherID, id["other ride"])
	got := read("triathlon", 0)
	tags := got["tags"].([]map[string]any)
	if got["total"] != int64(3) || len(tags) != 3 || tags[0]["source"] != "own" || tags[0]["is_system"] != true || tags[1]["source"] != "part" || tags[1]["tag_id"] != seed.Brick || tags[1]["assigned_by"] != "manual" || tags[2]["source"] != "recording" || tags[1]["activity_id"] != nil {
		t.Fatal(got)
	}
	if got := read("ride", 0)["tags"].([]map[string]any)[0]; got["source"] != "own" || got["assigned_by"] != "rule" {
		t.Error(got)
	}
	for _, name := range []string{"source", "triathlon bike"} {
		if got := read(name, 0); got["total"] != int64(0) || got["count"] != 0 {
			t.Error(got)
		}
	}
	f.exec(t, `WITH added AS (INSERT INTO tags(user_id,name,color) SELECT $1,'T'||i,'#112233' FROM generate_series(1,11)i RETURNING id)
 INSERT INTO activity_tags(activity_id,tag_id,assigned_by) SELECT $2,id,'other' FROM added`, seed.UserID, id["merged"])
	if got := read("merged", 0); got["count"] != 10 || got["next_offset"] != int64(10) || got["tags"].([]map[string]any)[0]["assigned_by"] != "unknown" {
		t.Error(got)
	}
	for raw, offset := range map[string]int{"1.0": 1, "1e1": 10, "2.147483647e9": 2147483647} {
		t.Run(raw, func(t *testing.T) {
			got := f.read(t, "get_activity_tags", fmt.Sprintf(`{"activity_id":%q,"offset":%s}`, id["merged"], raw))
			if !reflect.DeepEqual(got, read("merged", offset)) {
				t.Errorf("offset %s returned a different page than %d", raw, offset)
			}
		})
	}
	for offset, count := range map[int]int{10: 1, 2147483647: 0} {
		if got := read("merged", offset); got["total"] != int64(11) || got["count"] != count || got["next_offset"] != nil {
			t.Error(got)
		}
	}
}

func TestRecordingCalendar(t *testing.T) {
	f := newActivityFixture(t)
	seed := testdb.SeedOutings(t, f.pool)
	f.userID = seed.UserID
	id := seed.Activities
	f.exec(t, `UPDATE activities SET timezone=CASE WHEN id=$2 THEN 'Europe/Berlin' ELSE 'broken' END,
	started_at=CASE WHEN id=$3 THEN '2026-03-29 22:01Z' ELSE '2026-03-29 21:59Z' END::timestamptz,
	exclude_from_stats=id=$2 WHERE id=$1 OR parent_id=$1`, id["triathlon"], id["triathlon swim"], id["triathlon run"])
	f.exec(t, `UPDATE activities SET timezone=NULL WHERE id=$1`, id["triathlon run"])
	for _, zone := range []string{"-03:00", "+14:00"} {
		f.exec(t, `UPDATE users SET timezone=$1 WHERE id=$2`, zone, f.userID)
		detail := f.read(t, "get_activity_detail", fmt.Sprintf(`{"activity_id":%q}`, id["triathlon run"]))["activity"].(map[string]any)
		if detail["local_date"] != "2026-03-30" || detail["parent_id"] != id["triathlon"] {
			t.Fatal(detail)
		}
		list := f.read(t, "query_activities", `{"date_from":"2026-03-30","date_to":"2026-03-30","sport_type":"running"}`)["activities"].([]map[string]any)
		records := f.read(t, "query_records", `{"date_from":"2026-03-29","date_to":"2026-03-29","sport_type":"running","tag_name":"race"}`)
		ranked := records["records"].([]map[string]any)
		if len(list) != 1 || len(ranked) != 1 || ranked[0]["outing_day"] != "2026-03-29" || records["tag_filter_scope"] != "outing" {
			t.Fatalf("list %v records %v", list, records)
		}
		for _, row := range []map[string]any{list[0], ranked[0]} {
			if row["date"] != detail["local_date"] || row["local_date"] != nil || row["id"] != detail["id"] {
				t.Error(row)
			}
		}
	}
	f.exec(t, `UPDATE activities SET timezone='-03:00' WHERE id=$1`, id["triathlon"])
	if row := f.read(t, "get_activity_detail", fmt.Sprintf(`{"activity_id":%q}`, id["triathlon run"]))["activity"].(map[string]any); row["local_date"] != "2026-03-29" {
		t.Error(row)
	}
	for _, name := range []string{"query_activities", "query_records"} {
		got := f.read(t, name, `{"days":1,"date_to":"0001-01-01"}`)
		if r, ok := got["effective_range"]; !ok || r != nil {
			t.Error(got)
		}
		tool, _ := f.reg.Get(name)
		for _, args := range []string{`{"days":2147483647}`, `{"date_from":"0000-01-01"}`, `{"date_to":"2026-02-29"}`} {
			if _, err := tool.ExecuteRead(t.Context(), f.deps, f.userID, json.RawMessage(args)); err == nil {
				t.Error(name, args)
			}
		}
	}
}

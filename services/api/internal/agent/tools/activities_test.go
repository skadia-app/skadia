package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		activityNetJoin + " WHERE a.user_id = $1",
		"a.started_at >= $2",
		"a.sport_type = $3",
		"a.is_virtual = $4",
		"a.is_commute = $5",
		"a.distance_m >= $6",
		"a.title ILIKE $7",
		"aga.activity_id = a.id AND aga.user_id = a.user_id AND aga.role_key = 'primary' AND aga.gear_id = $8",
		"ORDER BY a.distance_m DESC NULLS LAST LIMIT 50",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("query SQL missing %q:\n%s", want, sql)
		}
	}
	if strings.Contains(sql, "gear_id = '"+gearID+"'") {
		t.Fatalf("gear_id must be parameterized, got SQL:\n%s", sql)
	}
	wantParams := []any{"user-1", time.Date(2026, 4, 28, 0, 0, 0, 0, time.UTC), "running", false, true, 5500.0, "%trail%"}
	if !reflect.DeepEqual(params[:7], wantParams) {
		t.Fatalf("params prefix mismatch:\nwant %#v\ngot  %#v", wantParams, params[:7])
	}
	if _, ok := params[7].(uuid.UUID); !ok {
		t.Fatalf("gear_id param must be parsed uuid.UUID, got %T", params[7])
	}
}

func TestBuildQueryActivitiesSQLFiltersByVisitedCountryCodes(t *testing.T) {
	var input queryActivitiesArgs
	input.CountryCodes = []string{"ch", "IT", "bad"}
	sql, params, _, err := buildQueryActivitiesSQL("user-1", input, time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, "a.visited_country_codes && $3::text[]") {
		t.Fatalf("query SQL missing visited-country filter:\n%s", sql)
	}
	if !reflect.DeepEqual(params[2], []string{"CH", "IT"}) {
		t.Fatalf("country params = %#v, want CH/IT", params[2])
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
		activityNetJoin + " WHERE a.user_id = $1",
		"a.started_at >= $2",
		"a.started_at < $3",
		"a.distance_m <= $4",
		"t.user_id = $1 AND lower(t.name) = lower($5)",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("query SQL missing %q:\n%s", want, sql)
		}
	}
	wantParams := []any{
		"user-1",
		dateOnly(2026, 1, 1),
		dateOnly(2026, 2, 1),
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
	sql, args := a.query(userID, selection, database.OutingCalendar{})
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
	found, err := resolveActivitySelectionIDs(ctx, pool, userID, activitySelectionCriteria{Days: new(30)}, now, 10)
	if err != nil || found.Count != 1 {
		t.Fatalf("activity search = %+v, err = %v; want one activity", found, err)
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
	named, err := resolveActivitySelectionIDs(ctx, pool, userID, activitySelectionCriteria{ActivityIDs: []string{source}}, now, 10)
	if err != nil || named.Count != 1 {
		t.Fatalf("activity named by ID = %+v, err = %v; want it reachable", named, err)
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
	sql, params, err := buildActivityDetailSQL("user-1", getActivityDetailArgs{ActivityID: activityID})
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

	result, err := executeQueryActivities(context.Background(), &Deps{Readonly: pool}, userA, json.RawMessage(`{"days":30,"limit":10}`))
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
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-missing-tag", ToolName: "tag_activity", Args: args,
	})
	if err == nil || !strings.Contains(err.Error(), "TAG_NOT_FOUND") {
		t.Fatalf("PrepareConfirmation err = %v, want TAG_NOT_FOUND", err)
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
		UserID: userID, SessionID: sessionID, ToolCallID: "call-tag", ToolName: "tag_activity", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-tag")
	if _, err := envelope.ExecuteConfirmed(context.Background(), ToolExecutionRequest{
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
	prepared, err := prepareBulkTagActivities(ctx, &Deps{DB: db, Readonly: pool}, userA, json.RawMessage(`{
		"tag_name":"Bulk",
		"mode":"add",
		"selection":{"sport_type":"running","min_distance_km":10,"days":30}
	}`))
	if err != nil {
		t.Fatalf("prepareBulkTagActivities: %v", err)
	}
	var preparedArgs bulkTagActivitiesArgs
	if err := json.Unmarshal(prepared.Args, &preparedArgs); err != nil {
		t.Fatalf("decode prepared args: %v", err)
	}
	if !reflect.DeepEqual(preparedArgs.PreparedActivityIDs, []string{ownMatch}) {
		t.Fatalf("prepared ids = %#v, want only %s", preparedArgs.PreparedActivityIDs, ownMatch)
	}

	preparedArgs.Selection = activitySelectionCriteria{ActivityIDs: []string{otherUserActivity, ownNonMatch}, AllHistory: true}
	executeRaw, err := json.Marshal(preparedArgs)
	if err != nil {
		t.Fatalf("marshal execute args: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	result, execErr := executeBulkTagActivities(ctx, &WriteExecutionDeps{Deps: &Deps{DB: db}, Tx: tx}, userA, executeRaw)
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

	addRaw, err := json.Marshal(bulkTagActivitiesArgs{
		TagName:             "BatchRaceTag",
		Mode:                "add",
		Prepared:            true,
		PreparedTagID:       tagID,
		PreparedActivityIDs: actIDs,
		PreparedCount:       len(actIDs),
	})
	if err != nil {
		t.Fatalf("marshal add args: %v", err)
	}
	remRaw, err := json.Marshal(bulkTagActivitiesArgs{
		TagName:             "BatchRaceTag",
		Mode:                "remove",
		Prepared:            true,
		PreparedTagID:       tagID,
		PreparedActivityIDs: actIDs,
		PreparedCount:       len(actIDs),
	})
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
		reg.Register(tool)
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
	criteria := activitySelectionCriteria{AllHistory: true}
	preview, err := previewActivitySelection(ctx, pool, user, criteria, now, 5)
	if err != nil || preview.Count != 2 {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	selection, err := resolveActivitySelectionIDs(ctx, pool, user, criteria, now, 5)
	if err != nil || len(selection.IDs) != 2 || !slices.Contains(selection.IDs, parent) || !slices.Contains(selection.IDs, leg) {
		t.Fatalf("batch: %+v %v", selection, err)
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
	_, where, _ := strings.Cut(sql, activityNetJoin+" WHERE a.user_id = $1")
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

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestGearToolsSchemaValidAndUserOwned(t *testing.T) {
	reg := NewRegistry()
	for _, tool := range GearTools() {
		reg.Register(tool)
		if !tool.IsUserOwned {
			t.Fatalf("%s IsUserOwned = false, want true", tool.Name)
		}
		if tool.ExecuteWrite != nil || tool.RequiresConfirmation {
			if tool.Permission != PermissionWriteSafe || !tool.RequiresConfirmation {
				t.Fatalf("%s write flags permission=%s confirmation=%v", tool.Name, tool.Permission, tool.RequiresConfirmation)
			}
			continue
		}
		if tool.Permission != PermissionRead {
			t.Fatalf("%s Permission = %s, want read", tool.Name, tool.Permission)
		}
	}
	if err := reg.ValidateSchemas(); err != nil {
		t.Fatalf("ValidateSchemas: %v", err)
	}
}

func TestEscapeLikePrefixEscapesWildcardsBeforeAppendingPrefixWildcard(t *testing.T) {
	got := escapeLikePrefix(`bike\_%`)
	if got != `bike\\\_\%%` {
		t.Fatalf("escapeLikePrefix = %q, want escaped literal prefix with trailing wildcard", got)
	}
}

func TestGetGearDocumentsIncludesExtractedDataAndCostSummaryWhenOptedIn(t *testing.T) {
	fx := newGearToolFixture(t)
	if _, err := fx.db.UpsertChatPrefs(context.Background(), fx.userID, database.ChatUserPreferences{
		ExposeDocumentExtractedData: true,
	}); err != nil {
		t.Fatalf("upsert chat prefs: %v", err)
	}
	docID := uuid.NewString()
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO gear_documents
			(id, user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes,
			 document_amount, document_currency, extracted_data, processing_status)
		VALUES
			($1, $2, $3, 'receipt', 'receipt.pdf', 'application/pdf', 123,
			 12.34, 'EUR', '{"vendor":"Shop","total_amount":12.34,"currency":"EUR"}'::jsonb, 'processed')`,
		docID, fx.userID, fx.gearID,
	)
	if err != nil {
		t.Fatalf("insert gear document: %v", err)
	}

	got, err := executeGetGearDocuments(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{"gear_id":"`+fx.gearID+`"}`))
	if err != nil {
		t.Fatalf("executeGetGearDocuments: %v", err)
	}
	result := got.(map[string]any)
	if result["count"] != 1 {
		t.Fatalf("count = %v, want 1", result["count"])
	}
	if result["total_cost"] != 12.34 {
		t.Fatalf("total_cost = %#v, want 12.34", result["total_cost"])
	}
	docs := result["documents"].([]map[string]any)
	extracted, ok := docs[0]["extracted_data"].(map[string]any)
	if !ok {
		t.Fatalf("extracted_data = %#v, want object", docs[0]["extracted_data"])
	}
	if extracted["vendor"] != "Shop" {
		t.Fatalf("vendor = %#v, want Shop", extracted["vendor"])
	}
}

func TestGetGearDocumentsHidesExtractedDataByDefault(t *testing.T) {
	fx := newGearToolFixture(t)
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO gear_documents
			(id, user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes,
			 document_amount, document_currency, extracted_data, processing_status)
		VALUES
			($1, $2, $3, 'receipt', 'receipt.pdf', 'application/pdf', 123,
			 12.34, 'EUR', '{"vendor":"Shop","total_amount":12.34,"currency":"EUR"}'::jsonb, 'processed')`,
		uuid.NewString(), fx.userID, fx.gearID,
	)
	if err != nil {
		t.Fatalf("insert gear document: %v", err)
	}

	got, err := executeGetGearDocuments(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{"gear_id":"`+fx.gearID+`"}`))
	if err != nil {
		t.Fatalf("executeGetGearDocuments: %v", err)
	}
	docs := got.(map[string]any)["documents"].([]map[string]any)
	if docs[0]["extracted_data"] != nil {
		t.Fatalf("extracted_data = %#v, want nil by default", docs[0]["extracted_data"])
	}
	if got.(map[string]any)["total_cost"] != 12.34 {
		t.Fatalf("total_cost = %#v, want 12.34", got.(map[string]any)["total_cost"])
	}
}

func TestGetGearDocumentsHidesExtractedDataWhenOptedOut(t *testing.T) {
	fx := newGearToolFixture(t)
	if _, err := fx.db.UpsertChatPrefs(context.Background(), fx.userID, database.ChatUserPreferences{
		ExposeDocumentExtractedData: false,
	}); err != nil {
		t.Fatalf("upsert chat prefs: %v", err)
	}
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO gear_documents
			(id, user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes,
			 extracted_data, processing_status)
		VALUES
			($1, $2, $3, 'manual', 'manual.pdf', 'application/pdf', 123,
			 '{"serial":"ABC-123"}'::jsonb, 'processed')`,
		uuid.NewString(), fx.userID, fx.gearID,
	)
	if err != nil {
		t.Fatalf("insert gear document: %v", err)
	}

	got, err := executeGetGearDocuments(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{"gear_id":"`+fx.gearID+`"}`))
	if err != nil {
		t.Fatalf("executeGetGearDocuments: %v", err)
	}
	docs := got.(map[string]any)["documents"].([]map[string]any)
	if docs[0]["extracted_data"] != nil {
		t.Fatalf("extracted_data = %#v, want nil when opted out", docs[0]["extracted_data"])
	}
}

func TestGearDocumentModelScanIncludesExtractedData(t *testing.T) {
	fx := newGearToolFixture(t)
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO gear_documents
			(id, user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes,
			 extracted_data, processing_status)
		VALUES
			($1, $2, $3, 'manual', 'manual.pdf', 'application/pdf', 123,
			 '{"serial":"ABC-123"}'::jsonb, 'processed')`,
		uuid.NewString(), fx.userID, fx.gearID,
	)
	if err != nil {
		t.Fatalf("insert gear document: %v", err)
	}

	docs, err := fx.db.ListGearDocuments(context.Background(), fx.gearID)
	if err != nil {
		t.Fatalf("ListGearDocuments: %v", err)
	}
	if len(docs) != 1 {
		t.Fatalf("docs len = %d, want 1", len(docs))
	}
	var extracted map[string]any
	if err := json.Unmarshal(docs[0].ExtractedData, &extracted); err != nil {
		t.Fatalf("unmarshal ExtractedData: %v", err)
	}
	if extracted["serial"] != "ABC-123" {
		t.Fatalf("serial = %#v, want ABC-123", extracted["serial"])
	}
}

func TestGearServiceEventsDoesNotReturnEventType(t *testing.T) {
	fx := newGearToolFixture(t)
	componentID := fx.insertComponent(t, "Chain", "chain")
	eventID := uuid.NewString()
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO gear_service_events (id, component_id, performed_at, description, notes)
		VALUES ($1, $2, $3, 'Cleaned', 'No event_type column here')`,
		eventID, componentID, time.Now().UTC(),
	)
	if err != nil {
		t.Fatalf("insert service event: %v", err)
	}

	got, err := executeGearServiceEvents(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{"gear_id":"`+fx.gearID+`"}`))
	if err != nil {
		t.Fatalf("executeGearServiceEvents: %v", err)
	}
	events := got.(map[string]any)["events"].([]map[string]any)
	if len(events) != 1 {
		t.Fatalf("events len = %d, want 1", len(events))
	}
	if _, ok := events[0]["event_type"]; ok {
		t.Fatalf("event_type returned in event row: %#v", events[0])
	}
}

// A part kept in stock has no gear; its records stay reachable by its ID.
func TestGearServiceEventsOfStoredPart(t *testing.T) {
	fx := newGearToolFixture(t)
	componentID := fx.insertComponent(t, "Chain", "chain")
	if _, err := fx.pool.Exec(context.Background(), `INSERT INTO gear_service_events (component_id, performed_at, description) VALUES ($1, now(), 'Cleaned')`, componentID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.pool.Exec(context.Background(), `UPDATE gear_components SET gear_id=NULL WHERE id=$1`, componentID); err != nil {
		t.Fatal(err)
	}
	got, err := executeGearServiceEvents(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{"component_id":"`+componentID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if events := got.(map[string]any)["events"].([]map[string]any); len(events) != 1 {
		t.Fatalf("stored part events = %d, want 1", len(events))
	}
	other := fx.insertUser(t)
	got, err = executeGearServiceEvents(context.Background(), &Deps{DB: fx.db}, other, json.RawMessage(`{"component_id":"`+componentID+`"}`))
	if err != nil || len(got.(map[string]any)["events"].([]map[string]any)) != 0 {
		t.Fatalf("another account sees the part's events: %v %v", got, err)
	}
}

func TestGearListTypePrefixTreatsWildcardsLiterally(t *testing.T) {
	fx := newGearToolFixture(t)
	fx.insertGear(t, "Literal Percent", "bike%literal", "bike", false)
	fx.insertGear(t, "Wildcard Target", "bikeXliteral", "bike", false)

	got, err := executeGearList(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{"type":"bike%"}`))
	if err != nil {
		t.Fatalf("executeGearList: %v", err)
	}
	rows := got.(map[string]any)["gear"].([]map[string]any)
	var names []string
	for _, row := range rows {
		names = append(names, row["name"].(string))
	}
	if strings.Contains(strings.Join(names, ","), "Wildcard Target") {
		t.Fatalf("LIKE wildcard was not escaped, got names %v", names)
	}
	if !strings.Contains(strings.Join(names, ","), "Literal Percent") {
		t.Fatalf("literal percent gear missing, got names %v", names)
	}
}

func TestGearSummaryUsesFusionAwareAggregation(t *testing.T) {
	fx := newGearToolFixture(t)
	activityID := fx.insertActivity(t, 10000, 1800, 900, 600, 2000, 250, 120)
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO activity_gear_assignments
			(user_id, activity_id, gear_id, role_key, source, distance_m_override, moving_time_s_override)
		VALUES ($1, $2, $3, 'primary', 'test', 7000, 1200)`,
		fx.userID, activityID, fx.gearID,
	)
	if err != nil {
		t.Fatalf("insert aga: %v", err)
	}

	got, err := executeGearSummary(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("executeGearSummary: %v", err)
	}
	result := got.(map[string]any)
	if result["total_distance_km"] != 7.0 {
		t.Fatalf("total_distance_km = %#v, want 7.0", result["total_distance_km"])
	}
	if result["total_time_s"] != int64(1800) {
		t.Fatalf("total_time_s = %#v, want 1800", result["total_time_s"])
	}
	if result["total_moving_time_s"] != int64(1200) {
		t.Fatalf("total_moving_time_s = %#v, want 1200", result["total_moving_time_s"])
	}
	if math.Round(result["total_elevation_gain_m"].(float64)) != 650 {
		t.Fatalf("total_elevation_gain_m = %#v, want 650", result["total_elevation_gain_m"])
	}
}

func TestQueryGearMaintenanceReturnsComponentsAndAlerts(t *testing.T) {
	fx := newGearToolFixture(t)
	componentID := fx.insertComponent(t, "GX Kette", "chain")
	if _, err := fx.pool.Exec(context.Background(), `
		UPDATE gear_components
		   SET total_distance_m = 950, total_activities = 2
		 WHERE id = $1`, componentID); err != nil {
		t.Fatalf("update component usage: %v", err)
	}
	if _, err := fx.pool.Exec(context.Background(), `
		INSERT INTO gear_service_intervals
			(id, component_id, name, metric_key, interval_type, interval_value, last_service_metric_value)
		VALUES ($1, $2, 'Kettenwechsel', 'distance_m', 'distance_m', 1000, 0)`,
		uuid.NewString(), componentID); err != nil {
		t.Fatalf("insert service interval: %v", err)
	}

	got, err := executeQueryGearMaintenance(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{"gear_query":"Fixture","component_type":"chain"}`))
	if err != nil {
		t.Fatalf("executeQueryGearMaintenance: %v", err)
	}
	result := got.(map[string]any)
	components := result["components"].([]map[string]any)
	if len(components) != 1 {
		t.Fatalf("components len = %d, want 1: %#v", len(components), components)
	}
	if components[0]["interval_count"] != 1 || components[0]["interval_value"] != 1000.0 ||
		components[0]["due_status"] != "due_soon" || components[0]["interval_id"] != components[0]["intervals"].([]map[string]any)[0]["interval_id"] {
		t.Fatalf("single-interval fields = %v", components[0])
	}
	if components[0]["component_name"] != "GX Kette" {
		t.Fatalf("component_name = %#v", components[0]["component_name"])
	}
	alerts := result["alerts"].([]map[string]any)
	if len(alerts) != 1 {
		t.Fatalf("alerts len = %d, want 1: %#v", len(alerts), alerts)
	}
	if alerts[0]["is_overdue"] != false {
		t.Fatalf("is_overdue = %#v, want false due-soon alert", alerts[0]["is_overdue"])
	}
}

func TestGearStatsCrossUserIsolationReturnsEmpty(t *testing.T) {
	fx := newGearToolFixture(t)
	foreignUserID := fx.insertUser(t)
	foreignGearID := fx.insertGearForUser(t, foreignUserID, "Foreign Bike", "bike", "bike", false)

	got, err := executeGetGearStats(context.Background(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{"gear_id":"`+foreignGearID+`"}`))
	if err != nil {
		t.Fatalf("executeGetGearStats: %v", err)
	}
	rows := got.(map[string]any)["gear"].([]map[string]any)
	if len(rows) != 0 {
		t.Fatalf("foreign gear leaked: %#v", rows)
	}
}

type gearToolFixture struct {
	db     *database.DB
	pool   *pgxpool.Pool
	userID string
	gearID string
}

func newGearToolFixture(t *testing.T) gearToolFixture {
	t.Helper()
	pool := testdb.Open(t)
	fx := gearToolFixture{db: &database.DB{Pool: pool}, pool: pool}
	fx.userID = fx.insertUser(t)
	fx.gearID = fx.insertGear(t, "Fixture Bike", "bike", "bike", false)
	return fx
}

func (fx gearToolFixture) insertUser(t *testing.T) string {
	t.Helper()
	userID := uuid.NewString()
	_, err := fx.pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "gear-tool-"+userID[:8], "gear-tool-"+userID[:8]+"@example.com",
	)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = fx.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func (fx gearToolFixture) insertGear(t *testing.T, name, typeKey, scope string, retired bool) string {
	t.Helper()
	return fx.insertGearForUser(t, fx.userID, name, typeKey, scope, retired)
}

func (fx gearToolFixture) insertGearForUser(t *testing.T, userID, name, typeKey, scope string, retired bool) string {
	t.Helper()
	gearID := uuid.NewString()
	status := "active"
	if retired {
		status = "retired"
	}
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO gear (id, user_id, name, type, scope, is_retired, status, total_distance_m, total_activities, total_time_s)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 12345, 3, 456)`,
		gearID, userID, name, typeKey, scope, retired, status,
	)
	if err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	return gearID
}

func (fx gearToolFixture) insertComponent(t *testing.T, name, typeKey string) string {
	t.Helper()
	componentID := uuid.NewString()
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO gear_components (id, gear_id, name, type, status, is_retired)
		VALUES ($1, $2, $3, $4, 'active', false)`,
		componentID, fx.gearID, name, typeKey,
	)
	if err != nil {
		t.Fatalf("insert component: %v", err)
	}
	return componentID
}

func (fx gearToolFixture) insertActivity(t *testing.T, distanceM float64, elapsedS int, ascentM, descentM, liftDistanceM, liftAscentM, liftDescentM float64) string {
	t.Helper()
	activityID := uuid.NewString()
	startedAt := time.Now().UTC().Truncate(time.Second)
	_, err := fx.pool.Exec(context.Background(), `
		INSERT INTO activities
			(id, user_id, sport_type, started_at, ended_at, file_hash,
			 distance_m, elapsed_time_s, moving_time_s, elevation_gain_m, elevation_loss_m,
			 lift_distance_m, lift_ascent_m, lift_descent_m,
			 exclude_lift_subtraction, is_group_secondary)
		VALUES ($1, $2, 'cycling', $3, $4, $5, $6, $7, $7, $8, $9, $10, $11, $12, false, false)`,
		activityID, fx.userID, startedAt, startedAt.Add(time.Duration(elapsedS)*time.Second),
		"gear-tool-"+activityID[:8], distanceM, elapsedS, ascentM, descentM, liftDistanceM, liftAscentM, liftDescentM,
	)
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

func (fx gearToolFixture) maintenanceQuery(t *testing.T, args string) map[string]any {
	t.Helper()
	got, err := executeQueryGearMaintenance(t.Context(), &Deps{DB: fx.db}, fx.userID, json.RawMessage(args))
	if err != nil {
		t.Fatalf("query_gear_maintenance(%s): %v", args, err)
	}
	return got.(map[string]any)
}

func (fx gearToolFixture) maintenanceExec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := fx.pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestGearMaintenanceCountsBeforePaging(t *testing.T) {
	fx := newGearToolFixture(t)
	component := fx.insertComponent(t, "Drive", "chain")
	fx.maintenanceExec(t, `
		UPDATE gear_components SET total_distance_m = 920000, total_moving_time_s = 28800
		WHERE id = $1`, component)
	fx.maintenanceExec(t, `
		INSERT INTO gear_components (gear_id, name, type, total_distance_m)
		SELECT $1, CASE WHEN n = 1 THEN 'Drive' ELSE 'Other ' || n END, 'wheel', 1000000
		FROM generate_series(1,72) AS n`, fx.gearID)
	fx.maintenanceExec(t, `
		INSERT INTO gear_service_intervals (component_id, name, metric_key, interval_type, interval_value)
		VALUES ($1, 'Check', 'moving_time_s', 'moving_time_s', 21600),
		       ($1, 'Replace', 'distance_m', 'distance_m', 800000)`, component)
	dashboard, err := fx.db.GetMaintenanceAlerts(t.Context(), fx.userID, "")
	if err != nil || len(dashboard) != 2 {
		t.Fatalf("dashboard alerts = %v, err = %v", dashboard, err)
	}
	for _, limit := range []int{1, 20, 50} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			result := fx.maintenanceQuery(t, fmt.Sprintf(`{"limit":%d}`, limit))
			alerts := result["alerts"].([]map[string]any)
			if len(alerts) != 2 {
				t.Fatalf("got %d alerts, want both overdue intervals", len(alerts))
			}
			for i, alert := range dashboard {
				row := alerts[i]
				if row["interval_id"] != alert.IntervalID || row["component_id"] != component ||
					row["current_value"] != alert.CurrentValue || row["threshold_value"] != alert.ThresholdValue ||
					row["metric_key"] != alert.IntervalType || row["is_overdue"] != true {
					t.Fatalf("tool = %v, dashboard = %v", row, alert)
				}
			}
			if result["count"] != limit || result["next_offset"] != limit {
				t.Fatalf("count = %v next = %v", result["count"], result["next_offset"])
			}
			summary := result["summary"].(map[string]any)
			if summary["components_total"] != 73 || summary["intervals_total"] != 2 || summary["overdue"] != 2 {
				t.Fatalf("summary = %v", summary)
			}
			first := result["components"].([]map[string]any)[0]
			if first["component_id"] != component || first["interval_count"] != 2 || first["interval_id"] != nil {
				t.Fatalf("first = %v", first)
			}
		})
	}
	t.Run("single component", func(t *testing.T) {
		result := fx.maintenanceQuery(t, `{"component_type":"chain"}`)
		if alerts := result["alerts"].([]map[string]any); len(alerts) != 2 {
			t.Fatalf("got %d alerts for one matching component, want both overdue intervals", len(alerts))
		}
	})
}

func TestGearMaintenanceIntervalPagesAndService(t *testing.T) {
	fx := newGearToolFixture(t)
	component := fx.insertComponent(t, "Drive", "chain")
	fx.maintenanceExec(t, "UPDATE gear_components SET total_distance_m=100 WHERE id=$1", component)
	fx.maintenanceExec(t, `
		INSERT INTO gear_service_intervals (component_id, name, metric_key, interval_type, interval_value)
		SELECT $1, 'Check', 'distance_m', 'distance_m', 100 FROM generate_series(1,23)`, component)
	dashboard, err := fx.db.GetMaintenanceAlerts(t.Context(), fx.userID, "")
	if err != nil || len(dashboard) != 20 {
		t.Fatalf("dashboard alerts = %d, err = %v", len(dashboard), err)
	}
	for _, tc := range []struct {
		args          string
		visible, next int
	}{
		{`{}`, 2, 2},
		{fmt.Sprintf(`{"component_id":%q}`, component), 20, 20},
		{fmt.Sprintf(`{"component_id":%q,"interval_offset":20}`, component), 3, 0},
		{fmt.Sprintf(`{"component_id":%q,"interval_offset":23}`, component), 0, 0},
	} {
		result := fx.maintenanceQuery(t, tc.args)
		summary := result["summary"].(map[string]any)
		if summary["overdue"] != 23 || summary["intervals_total"] != 23 {
			t.Fatalf("summary = %v", summary)
		}
		c := result["components"].([]map[string]any)[0]
		intervals := c["intervals"].([]map[string]any)
		if len(intervals) != tc.visible || c["interval_count"] != 23 || len(result["alerts"].([]map[string]any)) != tc.visible {
			t.Fatalf("page %s = %v", tc.args, c)
		}
		next, ok := c["next_interval_offset"].(int)
		if next != tc.next || ok != (tc.next > 0) {
			t.Fatalf("next offset = %v, want %d", c["next_interval_offset"], tc.next)
		}
		prev := ""
		if tc.next == 0 {
			prev = dashboard[19].IntervalID
		}
		for i, row := range intervals {
			id := row["interval_id"].(string)
			if id <= prev || (tc.next != 0 && id != dashboard[i].IntervalID) {
				t.Fatalf("page %s, interval %d = %s after %s", tc.args, i, id, prev)
			}
			prev = id
		}
	}

	// Servicing one interval leaves the other 22 untouched, including the ones
	// that fell outside the first page. Unrelated events must not multiply rows.
	fx.maintenanceExec(t, `INSERT INTO gear_service_events (component_id,performed_at)
		SELECT $1, now() - interval '1 day' FROM generate_series(1,3)`, component)
	_, err = fx.db.CreateServiceEvent(t.Context(), component, &database.ServiceEventCreate{
		IntervalID: &dashboard[0].IntervalID, PerformedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	result := fx.maintenanceQuery(t, fmt.Sprintf(`{"component_id":%q,"interval_offset":22}`, component))
	summary := result["summary"].(map[string]any)
	c := result["components"].([]map[string]any)[0]
	last := c["intervals"].([]map[string]any)[0]
	if summary["overdue"] != 22 || summary["ok"] != 1 || c["interval_count"] != 23 ||
		numberValue(c["service_count"]) != 4 || last["interval_id"] != dashboard[0].IntervalID ||
		last["last_service_at"] == nil || last["current_value"] != 0.0 || last["due_status"] != "ok" {
		t.Fatalf("after service = %v", result)
	}
}

func TestGearMaintenanceFilteredScope(t *testing.T) {
	fx := newGearToolFixture(t)
	a := fx.insertComponent(t, "A", "chain")
	b := fx.insertComponent(t, "B", "chain")
	nullRetired := fx.insertComponent(t, "C", "chain")
	fx.maintenanceExec(t, "UPDATE gear_components SET status='retired', is_retired=true WHERE id=$1", b)
	fx.maintenanceExec(t, "UPDATE gear_components SET is_retired=NULL WHERE id=$1", nullRetired)
	fx.maintenanceExec(t, "UPDATE gear_components SET type_key='drive' WHERE id=$1", a)
	storedGear := fx.insertGear(t, `Fixture %_\`, "bike", "bike", false)
	fx.maintenanceExec(t, "UPDATE gear SET status='stored' WHERE id=$1", storedGear)
	retiredGear := fx.insertGear(t, "Fixture XX", "bike", "bike", true)
	fx.maintenanceExec(t, `
		INSERT INTO gear_components (gear_id, name, type, status, is_retired)
		VALUES ($1,'D','chain','stored',false), ($2,'E','chain','active',false), ($2,'F','chain','retired',true)`, storedGear, retiredGear)
	for _, tc := range []struct {
		args               string
		gear, total, count int
	}{
		{`{}`, 2, 2, 2},
		{`{"gear_query":"fixture"}`, 2, 2, 2},
		{`{"gear_query":"%_\\"}`, 1, 1, 1},
		{`{"component_type":"drive"}`, 2, 1, 1},
		{`{"component_type":"chain","status":"stored"}`, 2, 1, 1},
		{`{"status":"retired"}`, 2, 1, 1},
		{`{"status":"retired","include_retired":true}`, 3, 2, 2},
		{`{"include_retired":true}`, 3, 6, 6},
		{`{"offset":2}`, 2, 2, 0},
		{fmt.Sprintf(`{"gear_id":%q,"gear_query":"XX"}`, fx.gearID), 0, 0, 0},
		{fmt.Sprintf(`{"gear_id":%q,"component_id":%q}`, storedGear, a), 1, 0, 0},
		{fmt.Sprintf(`{"component_id":%q,"status":"stored"}`, a), 2, 0, 0},
	} {
		result := fx.maintenanceQuery(t, tc.args)
		var filters map[string]any
		if err := json.Unmarshal([]byte(tc.args), &filters); err != nil {
			t.Fatal(err)
		}
		delete(filters, "offset")
		if !maps.Equal(result["filters"].(map[string]any), filters) {
			t.Fatalf("scope lost for %s: %v", tc.args, result["filters"])
		}
		summary := result["summary"].(map[string]any)
		if summary["gear_matches"] != tc.gear || summary["components_total"] != tc.total || summary["intervals_total"] != 0 ||
			result["count"] != tc.count || result["next_offset"] != nil {
			t.Errorf("%s: unexpected result %v", tc.args, result)
		}
		for _, c := range result["components"].([]map[string]any) {
			if intervals := c["intervals"].([]map[string]any); intervals == nil || len(intervals) != 0 {
				t.Errorf("intervals = %v, want []", intervals)
			}
		}
		if _, err := time.Parse(time.RFC3339Nano, result["as_of"].(string)); err != nil || !strings.HasSuffix(result["as_of"].(string), "Z") {
			t.Errorf("invalid UTC as_of = %v", result["as_of"])
		}
	}
}

func TestGearMaintenanceRejectsInvalidPages(t *testing.T) {
	id := uuid.NewString()
	for _, args := range []string{
		`{"offset":-1}`, `{"interval_offset":0}`, `{"interval_offset":1}`, `{"component_id":"bad"}`,
		`{"component_id":""}`, `{"gear_id":" "}`, fmt.Sprintf(`{"component_id":%q,"offset":1}`, id),
		fmt.Sprintf(`{"component_id":%q,"interval_offset":-1}`, id),
	} {
		_, err := executeQueryGearMaintenance(t.Context(), nil, uuid.NewString(), json.RawMessage(args))
		if err == nil || strings.Contains(err.Error(), "requires DB") {
			t.Errorf("%s reached database: %v", args, err)
		}
	}
}

func TestGearMaintenanceReadOnlyIsolation(t *testing.T) {
	ctx := t.Context()
	fx := newGearToolFixture(t)
	other := newGearToolFixture(t)
	a := fx.insertComponent(t, "A", "chain")
	b := other.insertComponent(t, "B", "chain")
	fx.maintenanceExec(t, `UPDATE gear_components SET total_distance_m=100 WHERE id IN ($1,$2)`, a, b)
	fx.maintenanceExec(t, `INSERT INTO gear_service_intervals (component_id,name,metric_key,interval_type,interval_value)
	    VALUES ($1,'Test','distance_m','distance_m',100), ($2,'Test','distance_m','distance_m',100)`, a, b)
	// Exercise the explicit owner predicate independently of RLS.
	if r := fx.maintenanceQuery(t, fmt.Sprintf(`{"component_id":%q}`, b)); r["count"] != 0 {
		t.Fatalf("foreign component in owner pool: %v", r)
	}
	if err := fx.db.OpenReadonly(ctx, testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fx.db.ReadonlyPool.Close)
	for _, pair := range []struct {
		user, own, foreign, foreignGear string
	}{
		{fx.userID, a, b, other.gearID}, {other.userID, b, a, fx.gearID},
	} {
		alerts, err := fx.db.GetMaintenanceAlerts(ctx, pair.user, "")
		if err != nil || len(alerts) != 1 || alerts[0].ComponentID != pair.own {
			t.Fatalf("dashboard: %v, err=%v", alerts, err)
		}
		bikeAlerts, err := fx.db.GetMaintenanceAlerts(ctx, pair.user, "bike")
		if err != nil || len(bikeAlerts) != 1 || bikeAlerts[0].ComponentID != pair.own {
			t.Fatalf("scoped bike alerts under readonly pool: %v, err=%v", bikeAlerts, err)
		}
		shoeAlerts, err := fx.db.GetMaintenanceAlerts(ctx, pair.user, "shoes")
		if err != nil || len(shoeAlerts) != 0 {
			t.Fatalf("scoped shoes alerts under readonly pool: %v, err=%v", shoeAlerts, err)
		}
		for _, deps := range []*Deps{{DB: fx.db}, {Readonly: fx.db.ReadonlyPool}} {
			for _, tc := range []struct {
				args             string
				gear, components int
			}{
				{`{}`, 1, 1},
				{fmt.Sprintf(`{"component_id":%q}`, pair.foreign), 1, 0},
				{fmt.Sprintf(`{"component_id":%q}`, uuid.NewString()), 1, 0},
				{fmt.Sprintf(`{"gear_id":%q}`, pair.foreignGear), 0, 0},
				{fmt.Sprintf(`{"gear_id":%q}`, uuid.NewString()), 0, 0},
			} {
				got, err := executeQueryGearMaintenance(ctx, deps, pair.user, json.RawMessage(tc.args))
				if err != nil {
					t.Fatal(err)
				}
				r := got.(map[string]any)
				s := r["summary"].(map[string]any)
				if s["gear_matches"] != tc.gear || s["components_total"] != tc.components || s["overdue"] != tc.components ||
					r["count"] != tc.components || (tc.components == 1 && r["components"].([]map[string]any)[0]["component_id"] != pair.own) {
					t.Fatalf("%s: wrong owner or totals: %v", tc.args, r)
				}
			}
		}
	}
	if _, err := executeQueryGearMaintenance(ctx, &Deps{DB: fx.db}, " ", json.RawMessage(`{}`)); err == nil {
		t.Fatal("empty user was accepted")
	}
	fx.db.ReadonlyPool.Close()
	if _, err := executeQueryGearMaintenance(ctx, &Deps{DB: fx.db}, fx.userID, json.RawMessage(`{}`)); err == nil {
		t.Fatal("fell back to owner despite configured readonly pool")
	}
	if _, err := fx.db.GetMaintenanceAlerts(ctx, fx.userID, ""); err == nil {
		t.Fatal("dashboard fell back to owner despite configured readonly pool")
	}
}

func TestGearMaintenanceOrderingAndFreshPages(t *testing.T) {
	fx := newGearToolFixture(t)
	a := fx.insertComponent(t, "Same", "chain")
	b := fx.insertComponent(t, "Same", "chain")
	day := fx.insertComponent(t, "Same", "chain")
	none := fx.insertComponent(t, "Same", "chain")
	fx.maintenanceExec(t, `UPDATE gear_components SET total_distance_m=100,total_time_s=9007199254740993 WHERE gear_id=$1`, fx.gearID)
	fx.maintenanceExec(t, `
		INSERT INTO gear_service_intervals (component_id,name,metric_key,interval_type,interval_value)
		VALUES ($1,'Test','distance_m','distance_m',100), ($2,'Test','distance_m','distance_m',100),
		       ($3,'Test','elapsed_days','elapsed_days',1)`, a, b, day)

	for offset, want := range []string{min(a, b), max(a, b), day, none} {
		result := fx.maintenanceQuery(t, fmt.Sprintf(`{"limit":1,"offset":%d}`, offset))
		first := result["components"].([]map[string]any)[0]
		if first["component_id"] != want || result["summary"].(map[string]any)["unknown"] != 1 {
			t.Fatalf("offset %d: %v", offset, result)
		}
		raw, err := json.Marshal(first)
		if err != nil || !strings.Contains(string(raw), `"total_time_s":9007199254740993`) {
			t.Fatalf("lost duration precision: %s, %v", raw, err)
		}
	}
	// A new snapshot can move a component across the page boundary.
	fx.maintenanceExec(t, `UPDATE gear_components SET installed_at=now()-interval '48 hours' WHERE id=$1`, day)
	result := fx.maintenanceQuery(t, `{"limit":1,"offset":1}`)
	if result["components"].([]map[string]any)[0]["component_id"] != min(a, b) || result["summary"].(map[string]any)["overdue"] != 3 {
		t.Fatalf("stale page after installation date change: %v", result)
	}
	fx.maintenanceExec(t, `UPDATE gear SET status='retired' WHERE id=$1`, fx.gearID)
	result = fx.maintenanceQuery(t, `{"limit":1,"offset":1}`)
	if result["count"] != 0 || result["summary"].(map[string]any)["components_total"] != 0 || result["next_offset"] != nil {
		t.Fatalf("stale page after retirement: %v", result)
	}
}

func TestDocumentCostsPerCurrency(t *testing.T) {
	got := documentCosts([]map[string]any{
		{"document_amount": 10.1, "document_currency": "EUR"},
		{"document_amount": 0.2, "document_currency": "eur"},
		{"document_amount": 5.0},
		{"document_currency": "EUR", "extracted_data": map[string]any{"total_amount": 7.0, "currency": "CHF"}},
		{"document_currency": "USD"},
	})
	if want := map[string]float64{"EUR": 10.3, "CHF": 7, unknownCurrency: 5}; !maps.Equal(got, want) {
		t.Fatalf("documentCosts = %v, want %v", got, want)
	}
}

package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// readCases holds a call of every read tool. A $name$ stands for an object
// of the account, has for a text of the answer that only the account's own
// data gives. The tools without one read public data.
var readCases = map[string]struct{ args, has string }{
	"workshop_parts":                 {`{"part_id":"$part$"}`, "Own Chain"},
	"workshop_mounts":                {`{"gear_id":"$gear$"}`, "$gear$"},
	"workshop_costs":                 {`{"gear_id":"$gear$"}`, "$gear$"},
	"workshop_places":                {`{"gear_id":"$gear$","type_key":"bike.chain"}`, "$gear$"},
	"query_activities":               {`{"date_from":"2025-06-01","date_to":"2025-08-01"}`, `Own Tour`},
	"aggregate_stats":                {`{"metric":"count","days":30}`, `"value":2`},
	"aggregate_time_series":          {`{"metric":"count","bucket":"year","days":30}`, `"value":2`},
	"query_records":                  {`{"record_type":"longest_distance","date_from":"2025-06-01","date_to":"2025-08-01"}`, `Own Tour`},
	"compare_periods":                {`{"period1_start":"2025-01-01","period1_end":"2025-01-31","period2_start":"2025-07-01","period2_end":"2025-07-31"}`, `1`},
	"get_activity_detail":            {`{"activity_id":"$tour$"}`, `Own Tour`},
	"get_activity_tags":              {`{"activity_id":"$tour$"}`, `Own Tag`},
	"query_activity_terrain_summary": {`{"activity_id":"$tour$"}`, `$tour$`},
	"query_activity_geo_context":     {`{"date_from":"2025-01-01","date_to":"2025-12-31"}`, `Own Summit`},
	"query_geo_features":             {`{"feature_type":"summit","date_from":"2025-01-01","date_to":"2025-12-31"}`, `Own Summit`},
	"query_weather_at_point_time":    {`{"activity_id":"$tour$"}`, `12.3`},
	"preview_activity_selection":     {`{"activity_ids":["$tour$"]}`, `Own Tour`},
	"search_documents":               {`{"query":"warranty","gear_id":"$gear$"}`, `own.pdf`},
	"get_gear_documents":             {`{"gear_id":"$gear$"}`, `own.pdf`},
	"resolve_entity":                 {`{"entity_type":"tag","query":"Tag"}`, `Own Tag`},
	"find_gear":                      {`{"query":"Old Bike"}`, `Own Old Bike`},
	"get_background_job_status":      {`{"job_id":"$job$"}`, `$job$`},
	"get_gear_stats":                 {`{"gear_id":"$gear$"}`, `$gear$`},
	"get_gear_for_activity":          {`{"activity_id":"$ride$"}`, `Own Old Bike`},
	"gear_list":                      {`{}`, `Own Old Bike`},
	"gear_component_detail":          {`{"gear_id":"$gear$"}`, `Own Cassette`},
	"gear_service_events":            {`{"component_id":"$part$"}`, `Waxed`},
	"gear_summary":                   {`{}`, `"total_distance_km":1.5`},
	"query_gear_maintenance":         {`{"gear_id":"$gear$"}`, `Own Chain`},
	"get_health_status":              {`{"aspect":"weight","days":365}`, `70`},
	"get_training_load":              {`{"days":30}`, ``},
	"get_analytics":                  {`{"analysis":"readiness"}`, ``},
	"list_automation_rules":          {`{}`, `Own Rule`},
	"list_tags":                      {`{}`, `Own Tag`},
	"search_photos_by_content":       {`{"query":"lake"}`, `$photo$`},
	"search_routes":                  {`{"activity_id":"$tour$","days":36500}`, `Own Tour`},
	"query_segments":                 {`{"query":"Climb","include_efforts":false}`, `Own Climb`},
	"dry_run_rule":                   {`{"rule_id":"$rule$"}`, `"total_activities":3`},
	"describe_sql":                   {`{}`, `"tags"`},
	"prepare_file_upload":            {`{}`, `"synthetic_upload":true`},
	"get_import_status":              {`{"source":"test","kind":"recording"}`, `"entries":[]`},
	"get_change_status":              {`{}`, `"changes":[]`},
	"run_sql":                        {`{"sql":"SELECT name FROM tags"}`, `Own Tag`},
	"list_routing_profiles":          {`{}`, `Own Gravel`},
	"resolve_user_location":          {`{"query":"Tag"}`, `Own Tag`},
	"geocode_place":                  {`{"query":"Own Tag","sources":"user_locations"}`, `Own Tag`},
	"get_routing_coverage":           {`{"points":[{"lat":47.2,"lng":11.4}],"profile_key":"$profile$"}`, `ok`},
	"get_agent_service_status":       {`{"services":["routing","coverage"],"points":[{"lat":47.2,"lng":11.4}],"profile_key":"$profile$"}`, `ok`},
	"suggest_route_goal":             {`{"start":{"lat":47.2,"lng":11.4},"profile_key":"$profile$","target_distance_m":9000}`, `ok`},
	"get_agent_capability_manifest":  {`{}`, ``},
	"plan_route":                     {`{"waypoints":[[11.4,47.2],[11.45,47.25]],"profile":"hiking-mountain"}`, ``},
	"plan_route_between":             {`{"from":{"lat":47.2,"lng":11.4},"to":{"lat":47.25,"lng":11.45},"profile_key":"hiking-mountain"}`, ``},
	"get_isochrone":                  {`{"lat":47.2,"lng":11.4}`, ``},
	"query_coverage":                 {`{"lat":47.2,"lon":11.4,"layers":"forest"}`, ``},
	"analyze_route_points":           {`{"points":[{"lat":47.2,"lng":11.4},{"lat":47.25,"lng":11.45}]}`, ``},
	"search_pois_nearby":             {`{"lat":47.2,"lng":11.4}`, ``},
	"search_pois_on_route":           {`{"route_geometry":"{\"type\":\"LineString\",\"coordinates\":[[11.2,47.1],[11.21,47.11]]}"}`, ``},
	"search_trails_by_difficulty":    {`{"lat":47.2,"lng":11.4}`, ``},
	"resolve_route_place":            {`{"query":"Synthetic Place"}`, ``},
	"resolve_route_feature":          {`{"query":"Synthetic Peak"}`, ``},
}

// Every read tool answers with the data of the calling account, on
// connections that take its rights from the database. With the objects of a
// second account, whose data look the same, it shows none of them.
func TestReadToolsKeepAccountsApart(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		route := json.RawMessage(`[{"type":"Feature","geometry":{"type":"LineString","coordinates":[[11.4,47.2,600],[11.45,47.25,620]]},"properties":{}}]`)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "FeatureCollection", "features": route, "embedding": photoSearchVector(), "dim": 1152})
	}))
	t.Cleanup(service.Close)
	objects := map[string]map[string]string{}
	var own gearToolFixture
	for _, name := range []string{"Other", "Own"} {
		fx := filledAccount(t, name)
		insertSearchDocument(t, fx, strings.ToLower(name)+".pdf", "Synthetic warranty note", "")
		tour, photo := insertActivityToolActivity(t, fx.pool, fx.userID, name+" Tour"), uuid.NewString()
		fx.maintenanceExec(t, `UPDATE activities SET started_at='2025-07-01T10:00:00Z' WHERE id=$1`, tour)
		insertWeatherToolReading(t, fx.pool, tour, time.Date(2025, 7, 1, 10, 0, 0, 0, time.UTC))
		fx.maintenanceExec(t, `INSERT INTO activity_geo_tags(activity_id,category,name,ele_m) VALUES ($1,'summit',$2,1234)`, tour, name+" Summit")
		fx.maintenanceExec(t, `INSERT INTO activity_photos(id,user_id,activity_id,original_filename,content_type,file_size_bytes,clip_embedding)
            VALUES ($1,$2,$3,'photo.jpg','image/jpeg',123,$4::vector)`, photo, fx.userID, tour, photoSearchVectorLiteral())
		fx.maintenanceExec(t, `INSERT INTO segments(created_by,name,sport_group,segment_type,visibility,distance_m) VALUES ($1,$2,'cycling','trail','private',1200)`, fx.userID, name+" Climb")
		fx.maintenanceExec(t, `WITH tag AS (UPDATE tags SET lat=47.2,lng=11.4,category='standort' WHERE user_id=$1 AND name=$3 RETURNING id)
            INSERT INTO activity_tags(activity_id,tag_id) SELECT $2,id FROM tag`, fx.userID, tour, name+" Tag")
		ids := map[string]string{"tour": tour, "photo": photo, "gear": fx.gearID}
		for key, sql := range map[string]string{
			"ride":    `SELECT activity_id FROM activity_gear_assignments WHERE user_id=$1 LIMIT 1`,
			"part":    `SELECT id FROM gear_components WHERE user_id=$1 AND name LIKE '% Chain'`,
			"rule":    `SELECT id FROM automation_rules WHERE user_id=$1`,
			"job":     `INSERT INTO background_jobs(user_id,job_type,status) VALUES ($1,'synthetic','completed') RETURNING id`,
			"profile": `SELECT id FROM routing_profiles WHERE user_id=$1 AND name LIKE '% Base'`,
		} {
			var id string
			if err := fx.pool.QueryRow(t.Context(), sql, fx.userID).Scan(&id); err != nil {
				t.Fatalf("%s: %v", key, err)
			}
			ids[key] = id
		}
		objects[name], own = ids, fx
	}

	b := newBoundTools(t, own)
	settings := agent.DefaultAccessSettings()
	settings.ReadScopes = append(settings.ReadScopes, agent.ScopeDocumentsText)
	deps := b.gateway.Deps
	settings.WriteScopes = []agent.ReadScope{agent.ScopeActivities}
	deps.PrepareUpload = func(ctx context.Context, user string) (any, error) {
		return map[string]bool{"synthetic_upload": user == own.userID && agent.AccessFrom(ctx).ExternalID() == syntheticAccess}, nil
	}
	deps.Access = accessWith(settings)
	deps.SQLAgent = agent.NewSQLAgent(b.db)
	deps.ML = ml.NewClient(service.URL)
	deps.BRouterURL, deps.BRouterProfilesDir = service.URL, directProfilesDir(t, "hiking-mountain", "gravel")
	deps.routeFiles = (&routeFileLog{}).files()
	deps.GeoSearchPolicy = geosearch.ExternalPolicyDisabled
	deps.RouteGoalSuggester = func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
		return RouteGoalSuggestionResponse{Variants: []map[string]any{{"distance_m": 9000}}, CoverageAvailable: true}, nil
	}
	deps.CoverageAtPoint = func(context.Context, []string, float64, float64) (map[string]int, bool) {
		return map[string]int{"forest": 1}, true
	}
	deps.Isochrone = func(context.Context, routing.IsochroneRequest) (*routing.Isochrone, error) {
		return &routing.Isochrone{Bands: []routing.IsochroneBand{{Ring: orb.Ring{{11.4, 47.2}, {11.5, 47.2}, {11.5, 47.3}, {11.4, 47.2}}}}}, nil
	}

	fill := func(text string, ids map[string]string) string {
		for key, id := range ids {
			text = strings.ReplaceAll(text, "$"+key+"$", id)
		}
		return text
	}
	read := func(tool, args string) (agent.ToolRuntimeResult, error) {
		ctx := dbaccount.Authenticated(t.Context(), own.userID, false, false)
		access := agent.Assistant()
		if def, _ := b.gateway.Registry.Get(tool); def.Audience == AudienceExternal {
			access = agent.ExternalAccess(syntheticAccess)
		}
		out, err := b.gateway.Read(ctx, ReadRequest{Access: access, UserID: own.userID, SessionID: uuid.NewString(),
			ToolName: tool, ToolCallID: uuid.NewString(), Args: json.RawMessage(args)})
		return out.Result, err
	}
	reg := b.gateway.Registry
	for _, name := range reg.Names() {
		if slices.Contains(allWriteToolNames(reg), name) {
			continue
		}
		call, ok := readCases[name]
		if !ok {
			t.Errorf("%s: add a call for every read tool", name)
			continue
		}
		args := fill(call.args, objects["Own"])
		got, err := read(name, args)
		if err != nil || got.Outcome != agent.OutcomeSucceeded || !strings.Contains(got.Summary, fill(call.has, objects["Own"])) || strings.Contains(got.Summary, "Other ") {
			t.Errorf("%s %s: %v, %s: %.600s", name, args, err, got.Outcome, got.Summary)
		}
		if other := fill(call.args, objects["Other"]); other != args {
			got, _ := read(name, other)
			if agent.IsWorkshopRead(name) && got.Summary != `{"status":"not_found"}` {
				t.Errorf("%s did not treat a foreign ID as unknown: %.600s", name, got.Summary)
			}
			if strings.Contains(got.Summary, "Other ") || strings.Contains(got.Summary, "other.pdf") {
				t.Errorf("%s shows another account: %.600s", name, got.Summary)
			}
		}
	}
}

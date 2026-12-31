package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type activityFixture struct {
	gearToolFixture
	deps *Deps
	reg  *Registry
}

func newActivityFixture(t *testing.T) activityFixture {
	fx := newGearToolFixture(t)
	reg := NewRegistry()
	RegisterAll(reg)
	return activityFixture{fx, &Deps{DB: fx.db, Readonly: testdb.OpenReadonly(t)}, reg}
}

func (f activityFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f activityFixture) read(t *testing.T, name, args string) map[string]any {
	t.Helper()
	tool, ok := f.reg.Get(name)
	if !ok {
		t.Fatalf("missing %s", name)
	}
	got, err := tool.ExecuteRead(t.Context(), f.deps, f.userID, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s %s: %v", name, args, err)
	}
	return got.(map[string]any)
}

func checkCriteria(t *testing.T, result, want map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(result["criteria"], want) {
		t.Errorf("criteria = %v, want %v", result["criteria"], want)
	}
}

func TestActivityDistanceBoundsFitMetres(t *testing.T) {
	// Equal bounds remain valid even near the upper end of the metre range.
	c := activitySelectionCriteria{MinDistanceKM: new(1e305), MaxDistanceKM: new(1e305)}
	got, err := normalizeActivityFilters(c)
	if err != nil || got.MinDistanceKM == nil || got.MaxDistanceKM == nil || *got.MinDistanceKM != 1e305 || *got.MaxDistanceKM != 1e305 {
		t.Fatalf("representable distance bounds changed: %v, %v", got, err)
	}
}

func TestActivityHistoryScope(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,sub_type) VALUES
 ($1,'2020-03-01','swimming','open_water'),($1,'2020-03-02','running',NULL)`, f.userID)
	got := f.read(t, "aggregate_stats", `{"all_history":true,"sport_query":" Freiwasserschwimmen "}`)
	checkCriteria(t, got, map[string]any{"all_history": true, "sport_query": "Freiwasserschwimmen", "sport_type": "swimming", "sub_type": "open_water"})
	if len(got) != 5 || got["data"].([]map[string]any)[0]["value"] != int64(1) {
		t.Errorf("history: %v", got)
	}
}

func TestActivityLookbacks(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,distance_m) VALUES ($1,now()-interval '90 days','running',1000)`, f.userID)
	for name, days := range map[string]int{"aggregate_stats": 30, "query_activities": 30, "query_records": 365, "aggregate_time_series": 365} {
		for i, args := range []string{"{}", `{"date_from":"  ","date_to":" "}`, fmt.Sprintf(`{"days":%d}`, days)} {
			got := f.read(t, name, args)
			want := map[string]any{"days": days}
			if i != 2 {
				want["default_days_applied"] = true
			}
			checkCriteria(t, got, want)
			switch name {
			case "aggregate_stats":
				if got["data"].([]map[string]any)[0]["value"] != int64(0) {
					t.Error(got)
				}
			case "query_activities":
				if len(got["activities"].([]map[string]any)) != 0 {
					t.Error(got)
				}
			case "query_records":
				if got["count"] != 1 {
					t.Error(got)
				}
			case "aggregate_time_series":
				if len(got["data"].([]map[string]any)) != 1 {
					t.Error(got)
				}
			}
		}
	}
}

func TestActivitySubtypeScope(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,sub_type,visited_country_codes,is_indoor,distance_m) VALUES
 ($1,now(),'running',NULL,'{DE}',false,1000),($1,now(),'running','','{FR}',false,1000),($1,now(),'running','trail','{FR}',false,1000),($1,now(),'cycling',NULL,'{FR}',true,1000)`, f.userID)
	for _, extra := range []string{"", `,"sub_type":""`, `,"sub_type":"  "`} {
		got := f.read(t, "query_activities", `{"days":30,"is_indoor":false,"country_codes":["de","DE","fr"]`+extra+"}")
		want := map[string]any{"days": 30, "is_indoor": false, "country_codes": []string{"DE", "FR"}}
		size := 3
		if extra != "" {
			want["sub_type"] = ""
			size = 2
		}
		checkCriteria(t, got, want)
		for _, name := range []string{"aggregate_stats", "aggregate_time_series", "query_records", "compare_periods"} {
			args := `{"is_indoor":false,"country_codes":["de","FR"]` + extra
			if name == "compare_periods" {
				args += `,"period1_start":"2020-01-01","period1_end":"2099-12-31","period2_start":"2020-01-01","period2_end":"2099-12-31"`
			}
			result := f.read(t, name, args+"}")
			switch name {
			case "compare_periods":
				if result["period1"].(map[string]any)["count"] != int64(size) {
					t.Error(result)
				}
			case "query_records":
				if result["count"] != size {
					t.Error(result)
				}
			default:
				rows := result["data"].([]map[string]any)
				if len(rows) != 1 || rows[0]["value"] != int64(size) {
					t.Error(result)
				}
			}
		}
		if len(got["activities"].([]map[string]any)) != size {
			t.Error(got)
		}
	}
}

func TestActivityHistoryBounds(t *testing.T) {
	f := newActivityFixture(t)
	now := time.Now().UTC()
	day := now.AddDate(0, 0, -90).Format(time.DateOnly)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,distance_m) SELECT $1,$2::text::timestamptz+d,'running',1000 FROM unnest(ARRAY[interval '-1 second',interval '0',interval '23:59:59',interval '24 hours']) d`, f.userID, day+"T00:00:00Z")
	for _, tc := range []struct {
		fields   string
		count    int
		criteria map[string]any
	}{
		{`"date_from":" ` + day + ` "`, 3, map[string]any{"date_from": day}},
		{`"date_to":"` + day + `"`, 3, map[string]any{"date_to": day}},
		{`"date_from":"` + day + `","date_to":"` + day + `","days":100`, 2, map[string]any{"date_from": day, "date_to": day, "days": 100}},
		{`"date_to":"` + day + `","days":30`, 0, map[string]any{"date_to": day, "days": 30}},
	} {
		args := `{"all_history":true,` + tc.fields + "}"
		stats := f.read(t, "aggregate_stats", args)
		records := f.read(t, "query_records", args)
		checkCriteria(t, stats, tc.criteria)
		checkCriteria(t, records, tc.criteria)
		if stats["data"].([]map[string]any)[0]["value"] != int64(tc.count) || records["count"] != tc.count {
			t.Errorf("%s: %v %v", args, stats, records)
		}
	}
}

func TestActivitySelectionPreviewBounds(t *testing.T) {
	f := newActivityFixture(t)
	insertActivityToolTag(t, f.pool, f.userID, "Sample")
	a := insertActivityToolActivity(t, f.pool, f.userID, "First")
	b := insertActivityToolActivity(t, f.pool, f.userID, "Second")
	insertActivityToolActivity(t, f.pool, f.userID, "Third")
	f.exec(t, `UPDATE activities SET started_at='2020-01-05' WHERE user_id=$1`, f.userID)
	ids := []string{a, b}
	for _, bounds := range []string{"", `,"date_to":"2020-01-05"`} {
		selection := fmt.Sprintf(`{"activity_ids":["%s","%s"],"all_history":true%s}`, a, b, bounds)
		want := map[string]any{"activity_ids": ids}
		if bounds == "" {
			want["all_history"] = true
		} else {
			want["date_to"] = "2020-01-05"
		}
		got, err := executePreviewActivitySelection(t.Context(), &PreviewExecutionDeps{Readonly: f.deps.Readonly}, f.userID, json.RawMessage(selection))
		if err != nil {
			t.Fatal(err)
		}
		preview := got.(map[string]any)
		checkCriteria(t, preview, want)
		samples := preview["sample_activities"].([]map[string]any)
		if preview["count"] != 2 || len(samples) != 2 || !slices.Contains(ids, samples[0]["id"].(string)) || !slices.Contains(ids, samples[1]["id"].(string)) || samples[0]["id"] == samples[1]["id"] {
			t.Fatal(preview)
		}
		for toolName, raw := range map[string]string{
			"bulk_tag_activities":     `{"tag_name":"Sample","mode":"add","selection":` + selection + "}",
			"batch_set_activity_gear": `{"role_key":"primary","gear_id":"` + f.gearID + `","selection":` + selection + "}",
		} {
			tool, ok := f.reg.Get(toolName)
			if !ok {
				t.Fatalf("missing %s", toolName)
			}
			prepared, err := tool.PrepareWrite(t.Context(), f.deps, f.userID, json.RawMessage(raw))
			if err != nil {
				t.Fatal(err)
			}
			checkCriteria(t, prepared.Preview.(map[string]any), want)
			var p struct {
				Tag  []string `json:"prepared_activity_ids"`
				Gear []string `json:"activity_ids"`
			}
			if err := json.Unmarshal(prepared.Args, &p); err != nil {
				t.Fatal(err)
			}
			if got := append(p.Tag, p.Gear...); !slices.Equal(got, []string{samples[0]["id"].(string), samples[1]["id"].(string)}) {
				t.Errorf("%s ids = %v", toolName, got)
			}
		}
	}
}

func TestActivityComparisonScope(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,is_indoor,visited_country_codes) VALUES
 ($1,'2025-01-01 23:59:59Z','cycling',false,'{DE}'),($1,'2025-01-02 00:00Z','cycling',false,'{FR}'),
 ($1,'2025-01-02 00:00Z','cycling',true,'{FR}'),($1,'2025-01-02 00:00Z','cycling',false,'{AT}')`, f.userID)
	got := f.read(t, "compare_periods", `{"period1_start":" 2025-01-01 ","period1_end":"2025-01-01 ","period2_start":" 2025-01-01","period2_end":" 2025-01-02 ","sport_query":" cycling ","is_indoor":false,"country_codes":["de","FR"]}`)
	checkCriteria(t, got, map[string]any{"sport_query": "cycling", "sport_type": "cycling", "is_indoor": false, "country_codes": []string{"DE", "FR"}})
	for i, end := range []string{"2025-01-01", "2025-01-02"} {
		p := got[fmt.Sprintf("period%d", i+1)].(map[string]any)
		if p["count"] != int64(i+1) || p["range"] != "2025-01-01 - "+end {
			t.Error(p)
		}
	}
}

func TestActivityBulkTagConfirmation(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			f := newActivityFixture(t)
			tag := insertActivityToolTag(t, f.pool, f.userID, "Sample")
			a := insertActivityToolActivity(t, f.pool, f.userID, "First")
			b := insertActivityToolActivity(t, f.pool, f.userID, "Later")
			c := insertActivityToolActivity(t, f.pool, f.userID, "Unnamed")
			f.exec(t, `UPDATE activities SET started_at=CASE WHEN id=$2 THEN '2020-01-06'::timestamptz ELSE '2020-01-05'::timestamptz END, sport_type=CASE WHEN id=$3 THEN 'cycling' ELSE 'running' END WHERE user_id=$1`, f.userID, b, c)
			deps := actionDeps(t, f.db, f.userID)
			deps.Readonly = f.deps.Readonly
			deps.Access = grantedAccess("bulk_tag_activities")
			envelope := NewExecutionEnvelope(f.reg, deps)
			selection := `{"sport_type":"running","all_history":true,"date_to":"2020-01-05"}`
			req := ConfirmableActionRequest{UserID: f.userID, SessionID: uuid.NewString(), ToolCallID: "tag", ToolName: "bulk_tag_activities", Args: json.RawMessage(`{"tag_name":"Sample","mode":"add","selection":` + selection + "}")}
			ctx := t.Context()
			got, err := executePreviewActivitySelection(ctx, &PreviewExecutionDeps{Readonly: deps.Readonly}, f.userID, json.RawMessage(selection))
			if err != nil {
				t.Fatal(err)
			}
			preview := got.(map[string]any)
			samples := preview["sample_activities"].([]map[string]any)
			if preview["count"] != 1 || len(samples) != 1 || samples[0]["id"] != a {
				t.Fatal(preview)
			}
			want := map[string]any{"sport_type": "running", "date_to": "2020-01-05"}
			checkCriteria(t, preview, want)
			tool, _ := f.reg.Get(req.ToolName)
			if legacy {
				tool.PrepareWrite = func(context.Context, *Deps, string, json.RawMessage) (*PreparedWrite, error) {
					return &PreparedWrite{Args: json.RawMessage(fmt.Sprintf(`{"tag_name":"Sample","mode":"add","selection":%s,"prepared":true,"prepared_tag_id":"%s","prepared_activity_ids":["%s"],"prepared_count":1,"prepared_criteria":%s}`, selection, tag, a, selection))}, nil
				}
			}
			first, err := envelope.PrepareAction(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			tool.PrepareWrite = prepareBulkTagActivities
			second, err := envelope.PrepareAction(ctx, req)
			if err != nil || first.ActionID != second.ActionID {
				t.Fatalf("repeat: %v %v", second, err)
			}
			if second.Status != ActionStatusPending || second.Response != nil {
				t.Fatalf("the repeat got its own receiver: %+v", second)
			}
			// The open request keeps its recordings, whatever a new selection finds.
			f.exec(t, `UPDATE activities SET started_at=CASE WHEN id=$2 THEN '2020-01-05'::timestamptz ELSE '2020-01-06'::timestamptz END WHERE user_id=$1`, f.userID, b)
			if third, err := envelope.PrepareAction(ctx, req); err != nil || third.ActionID != first.ActionID || third.Status != ActionStatusPending {
				t.Fatalf("changed selection: %v %v", third, err)
			}
			confirmEnvelopeTool(t, envelope, req.SessionID, req.ToolCallID)
			if _, err := envelope.ExecuteConfirmedAction(ctx, first.ActionID, f.userID); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{a, b, c} {
				assertActivityTagLinked(t, f.pool, id, tag, id == a)
			}
		})
	}
}

func TestActivityCommuteConflict(t *testing.T) {
	criteria := activityFilterArgs{IsCommute: new(false)}.criteria()
	patch := sport.ModifierPatch{IsCommute: new(true)}
	if err := applySportQueryModifierPatch(&criteria, patch); err != agent.ToolInputError("sport_query conflicts with is_commute") {
		t.Fatal(err)
	}
	selection := activitySelectionCriteria{IsCommute: new(false)}
	if err := applySportQueryModifierPatch(&selection, patch); err != nil || *selection.IsCommute {
		t.Fatalf("selection: %v %v", selection, err)
	}
}

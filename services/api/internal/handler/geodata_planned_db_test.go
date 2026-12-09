package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// newPlannedTestEnv is a geodata test env with tasks.timezone
// Europe/Berlin stored (the process cache still says UTC: planning reads the
// stored value), a fixed clock (2030-06-10 12:00 UTC) and no planned
// changes, with one settled area liechtenstein (osm_data, coverage).
func newPlannedTestEnv(t *testing.T) *geoTestEnv {
	t.Helper()
	e := newGeoTestEnv(t)
	e.settings.values[tasks.SettingTimezone] = "UTC"
	e.exec(`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, 'Europe/Berlin', false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, tasks.SettingTimezone)
	now := time.Date(2030, 6, 10, 12, 0, 0, 0, time.UTC)
	e.h.Now = func() time.Time { return now }
	e.exec(`DELETE FROM task_schedules WHERE task_key = $1`, geodata.ChangeAreaKey)
	e.create("liechtenstein", "osm_data", "coverage")
	e.settle("liechtenstein")
	return e
}

func (e *geoTestEnv) storedArea(id string) geodata.Area {
	e.t.Helper()
	a, err := geodata.GetArea(context.Background(), e.tx, id)
	if err != nil {
		e.t.Fatalf("area %s: %v", id, err)
	}
	return a
}

func (e *geoTestEnv) plan(id, query, body string) GeodataPlannedChange {
	e.t.Helper()
	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/areas/"+id+"/planned-changes"+query, body)
	e.expect(rr, http.StatusCreated, "")
	return decodeAs[GeodataPlannedChange](e.t, rr)
}

// plannedRow is the stored schedule of a planned change.
type plannedRow struct {
	taskKey, scope, kind, timezone string
	label                          *string
	builtin                        *string
	runAt, nextRunAt               time.Time
	enabled                        bool
	params                         geodata.ChangeAreaParams
}

func (e *geoTestEnv) plannedRow(id string) plannedRow {
	e.t.Helper()
	var r plannedRow
	var raw []byte
	if err := e.tx.QueryRow(context.Background(), `
		SELECT task_key, scope, kind, timezone, label, builtin_key, run_at, next_run_at, enabled, params
		  FROM task_schedules WHERE id = $1::uuid`, id).Scan(&r.taskKey, &r.scope, &r.kind, &r.timezone,
		&r.label, &r.builtin, &r.runAt, &r.nextRunAt, &r.enabled, &raw); err != nil {
		e.t.Fatalf("read schedule %s: %v", id, err)
	}
	p, err := geodata.ParseChangeAreaParams(raw)
	if err != nil {
		e.t.Fatalf("stored params %s refused by the task: %v", raw, err)
	}
	r.params = p
	return r
}

func TestGeodataAPI_PlanAreaChange(t *testing.T) {
	e := newPlannedTestEnv(t)
	berlinMidnight := time.Date(2030, 7, 14, 22, 0, 0, 0, time.UTC) // 2030-07-15 00:00 CEST
	created := e.storedArea("liechtenstein").CreatedAt

	c := e.plan("liechtenstein", "", `{"date":"2030-07-15","add_features":["elevation"],"auto_update":true}`)
	if !c.RunAt.Equal(berlinMidnight) || c.Date != "2030-07-15" || c.Timezone != "Europe/Berlin" ||
		!slices.Equal(c.AddFeatures, []string{"elevation"}) ||
		len(c.RemoveFeatures) != 0 || c.RemoveFeatures == nil || c.AutoUpdate == nil || !*c.AutoUpdate || c.Delete {
		t.Fatalf("planned change = %+v", c)
	}
	row := e.plannedRow(c.ID)
	if row.taskKey != geodata.ChangeAreaKey || row.scope != tasks.ScopeSystem || row.kind != tasks.KindOnce ||
		row.timezone != "Europe/Berlin" || row.builtin != nil || !row.enabled ||
		!row.runAt.Equal(berlinMidnight) || !row.nextRunAt.Equal(berlinMidnight) {
		t.Errorf("schedule = %+v", row)
	}
	if row.label == nil || *row.label != "Liechtenstein" {
		t.Errorf("schedule label = %v", row.label)
	}
	p := row.params
	if p.AreaID != "liechtenstein" || !p.AreaCreatedAt.Equal(created) || p.Label != "Liechtenstein" ||
		!slices.Equal(p.AddFeatures, []geodata.Feature{geodata.FeatureElevation}) || p.Confirmed || p.Delete {
		t.Errorf("params = %+v", p)
	}
	// Planning edits nothing and requests no run.
	if a := e.storedArea("liechtenstein"); a.HasFeature(geodata.FeatureElevation) || a.Pending() ||
		a.ManualRequestedAt != nil {
		t.Errorf("area changed by planning: %+v", a)
	}
	if e.runs != 1 { // the create's request only
		t.Errorf("runs = %d", e.runs)
	}

	// Same day again: 409; another day: fine.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/planned-changes",
		`{"date":"2030-07-15","auto_update":false}`), http.StatusConflict, geodata.CodePlannedChangeExists)
	d := e.plan("liechtenstein", "?confirm=true", `{"date":"2030-06-11","delete":true}`)
	if !d.Delete || len(d.AddFeatures) != 0 || d.AutoUpdate != nil {
		t.Errorf("planned removal = %+v", d)
	}
	if p := e.plannedRow(d.ID).params; !p.Delete || !p.Confirmed {
		t.Errorf("removal params = %+v", p)
	}

	// The view lists both, earliest first; the list of every area as well.
	v := e.area("liechtenstein")
	if len(v.PlannedChanges) != 2 || v.PlannedChanges[0].ID != d.ID || v.PlannedChanges[1].ID != c.ID {
		t.Fatalf("planned_changes = %+v", v.PlannedChanges)
	}
	if l := v.PlannedChanges[1]; !l.RunAt.Equal(c.RunAt) || !slices.Equal(l.AddFeatures, c.AddFeatures) ||
		l.AutoUpdate == nil || !*l.AutoUpdate || l.Delete {
		t.Errorf("listed change %+v, created %+v", l, c)
	}
	list := decodeAs[[]GeodataAreaView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/areas", ""))
	if len(list) != 1 || len(list[0].PlannedChanges) != 2 {
		t.Errorf("list = %+v", list)
	}
	var raw []map[string]any
	if err := json.Unmarshal(e.do(http.MethodGet, "/api/v1/admin/geodata/areas", "").Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	first := raw[0]["planned_changes"].([]any)[0].(map[string]any)
	for _, k := range []string{"id", "run_at", "date", "timezone", "add_features", "remove_features", "auto_update", "delete"} {
		if _, ok := first[k]; !ok {
			t.Errorf("planned change JSON lacks %q: %v", k, first)
		}
	}

	// Another area without planned changes answers an empty list.
	e.create("slovenia", "osm_data")
	if v := e.area("slovenia"); v.PlannedChanges == nil || len(v.PlannedChanges) != 0 {
		t.Errorf("planned_changes of slovenia = %+v", v.PlannedChanges)
	}

	// Discard: 204, then 404; the view drops it.
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/planned-changes/"+d.ID, ""), http.StatusNoContent, "")
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/planned-changes/"+d.ID, ""), http.StatusNotFound,
		geodata.CodePlannedChangeNotFound)
	if v := e.area("liechtenstein"); len(v.PlannedChanges) != 1 || v.PlannedChanges[0].ID != c.ID {
		t.Errorf("planned_changes after discard = %+v", v.PlannedChanges)
	}
}

func TestGeodataAPI_PlanAreaChangeRefusals(t *testing.T) {
	e := newPlannedTestEnv(t)
	const path = "/api/v1/admin/geodata/areas/liechtenstein/planned-changes"
	e.notOffered[geodata.FeatureRoutingBRouter.Capability()] = true
	for _, tc := range []struct {
		name, query, body string
		status            int
		code              string
	}{
		{"malformed date", "", `{"date":"15.07.2030","auto_update":false}`, http.StatusBadRequest, geodataErrInvalidRequest},
		{"no date", "", `{"auto_update":false}`, http.StatusBadRequest, geodataErrInvalidRequest},
		{"unknown field", "", `{"date":"2030-07-15","set_features":["osm_data"]}`, http.StatusBadRequest, geodataErrInvalidRequest},
		{"today has begun", "", `{"date":"2030-06-10","auto_update":false}`, http.StatusUnprocessableEntity, geodata.CodeRunAtInPast},
		{"past day", "", `{"date":"2030-06-01","auto_update":false}`, http.StatusUnprocessableEntity, geodata.CodeRunAtInPast},
		{"nothing", "", `{"date":"2030-07-15"}`, http.StatusUnprocessableEntity, geodata.CodeNothingPlanned},
		{"empty lists", "", `{"date":"2030-07-15","add_features":[],"remove_features":[]}`, http.StatusUnprocessableEntity, geodata.CodeNothingPlanned},
		{"removal without confirm", "", `{"date":"2030-07-15","delete":true}`, http.StatusUnprocessableEntity, geodataErrConfirmRequired},
		{"map data removal without confirm", "", `{"date":"2030-07-15","remove_features":["osm_data","coverage"]}`, http.StatusUnprocessableEntity, geodataErrConfirmRequired},
		{"removal with a change", "?confirm=true", `{"date":"2030-07-15","delete":true,"auto_update":false}`, http.StatusUnprocessableEntity, geodataErrInvalidArea},
		{"unknown feature", "", `{"date":"2030-07-15","add_features":["teleport"]}`, http.StatusUnprocessableEntity, geodata.CodeUnknownFeature},
		{"added and removed", "", `{"date":"2030-07-15","add_features":["elevation"],"remove_features":["elevation"]}`, http.StatusUnprocessableEntity, geodata.CodeDuplicateFeature},
		{"not offered", "", `{"date":"2030-07-15","add_features":["routing_brouter"]}`, http.StatusUnprocessableEntity, geodata.CodeFeatureNotOffered},
		{"requirement", "?confirm=true", `{"date":"2030-07-15","remove_features":["osm_data"]}`, http.StatusUnprocessableEntity, geodata.CodeRequirementMissing},
		{"no feature left", "?confirm=true", `{"date":"2030-07-15","remove_features":["osm_data","coverage"]}`, http.StatusUnprocessableEntity, geodata.CodeNoFeature},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.expect(e.do(http.MethodPost, path+tc.query, tc.body), tc.status, tc.code)
		})
	}
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/andorra/planned-changes",
		`{"date":"2030-07-15","auto_update":false}`), http.StatusNotFound, geodataErrNotFound)
	if v := e.area("liechtenstein"); len(v.PlannedChanges) != 0 {
		t.Fatalf("refused requests planned changes: %+v", v.PlannedChanges)
	}

	// A feature the area keeps although no longer offered is fine; the
	// feature is checked only when gained.
	e.notOffered[geodata.FeatureCoverage.Capability()] = true
	e.plan("liechtenstein", "", `{"date":"2030-07-15","add_features":["elevation"]}`)

	// Before adoption planning is refused like every change of areas.
	e.h.Adopted = func(context.Context) (bool, error) { return false, nil }
	e.expect(e.do(http.MethodPost, path, `{"date":"2030-07-20","auto_update":false}`), http.StatusConflict,
		geodataErrAdoptionPending)
}

func TestGeodataAPI_PlannedChangesAndAreaLifecycle(t *testing.T) {
	e := newPlannedTestEnv(t)
	ctx := context.Background()
	c := e.plan("liechtenstein", "", `{"date":"2030-07-15","add_features":["elevation"]}`)

	// An area being deleted takes no new plans; its plans stay listed (they
	// skip when they run) and can be discarded.
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/areas/liechtenstein?confirm=true", ""),
		http.StatusAccepted, "")
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/planned-changes",
		`{"date":"2030-07-20","auto_update":false}`), http.StatusConflict, geodataErrAreaDeleting)
	if v := e.area("liechtenstein"); len(v.PlannedChanges) != 1 || v.PlannedChanges[0].ID != c.ID {
		t.Errorf("planned_changes of the deleting area = %+v", v.PlannedChanges)
	}

	// The area is removed and added again under the same id: the old plan
	// is not the new area's (it skips as area_gone), and the day is free.
	e.exec(`DELETE FROM geo_areas WHERE id = 'liechtenstein'`)
	e.create("liechtenstein", "osm_data")
	e.exec(`UPDATE geo_areas SET created_at = created_at + interval '1 second' WHERE id = 'liechtenstein'`)
	if v := e.area("liechtenstein"); len(v.PlannedChanges) != 0 {
		t.Errorf("new area lists the old plan: %+v", v.PlannedChanges)
	}
	n := e.plan("liechtenstein", "", `{"date":"2030-07-15","add_features":["elevation"]}`)
	if v := e.area("liechtenstein"); len(v.PlannedChanges) != 1 || v.PlannedChanges[0].ID != n.ID {
		t.Errorf("planned_changes of the new area = %+v", v.PlannedChanges)
	}

	// A plan that ran (disabled once schedule) is no longer listed, and it
	// stays in the history: discarding it answers 404.
	e.exec(`UPDATE task_schedules SET enabled = false, next_run_at = NULL WHERE id = $1::uuid`, n.ID)
	if v := e.area("liechtenstein"); len(v.PlannedChanges) != 0 {
		t.Errorf("finished plan listed: %+v", v.PlannedChanges)
	}
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/planned-changes/"+n.ID, ""), http.StatusNotFound,
		geodata.CodePlannedChangeNotFound)
	var kept int
	if err := e.tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE id = $1::uuid`, n.ID).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("finished plan deleted: %d, %v", kept, err)
	}

	// Discard refuses ids of other schedules and ids that are no schedule.
	var reconcile string
	if err := e.tx.QueryRow(ctx, `SELECT id::text FROM task_schedules WHERE task_key = $1 LIMIT 1`,
		geodata.ReconcileKey).Scan(&reconcile); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		e.exec(`INSERT INTO task_schedules (task_key, scope, kind, interval_seconds) VALUES ($1, 'system', 'interval', 3600)`,
			geodata.ReconcileKey)
		if err := e.tx.QueryRow(ctx, `SELECT id::text FROM task_schedules WHERE task_key = $1 LIMIT 1`,
			geodata.ReconcileKey).Scan(&reconcile); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{reconcile, uuid.NewString(), "not-a-uuid"} {
		e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/planned-changes/"+id, ""), http.StatusNotFound,
			geodata.CodePlannedChangeNotFound)
	}
	var left int
	if err := e.tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE id = $1::uuid`, reconcile).Scan(&left); err != nil || left != 1 {
		t.Errorf("schedule of another task deleted: %d, %v", left, err)
	}
	// The plan of the former area can still be discarded by its id.
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/planned-changes/"+c.ID, ""), http.StatusNoContent, "")
}

// While a run applies a planned change, discarding it answers 409
// planned_change_running and keeps it; once the run ended, 204.
func TestGeodataAPI_DiscardRunningPlannedChange(t *testing.T) {
	e := newPlannedTestEnv(t)
	ctx := context.Background()
	c := e.plan("liechtenstein", "", `{"date":"2030-07-15","add_features":["elevation"]}`)
	e.exec(`SELECT set_config('skadia.worker_id', 'test-discard-worker', true)`)
	var runID string
	if err := e.tx.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, schedule_id, triggered_by, attempt, cancellable)
		VALUES ('system', $1, 'running', $1, $2::uuid, 'schedule', 1, true) RETURNING id::text`,
		geodata.ChangeAreaKey, c.ID).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/planned-changes/"+c.ID, ""), http.StatusConflict,
		geodata.CodePlannedChangeRunning)
	if v := e.area("liechtenstein"); len(v.PlannedChanges) != 1 {
		t.Fatalf("running change gone: %+v", v.PlannedChanges)
	}
	e.exec(`UPDATE background_jobs SET status = 'failed', finished_at = now() WHERE id = $1::uuid`, runID)
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/planned-changes/"+c.ID, ""), http.StatusNoContent, "")
}

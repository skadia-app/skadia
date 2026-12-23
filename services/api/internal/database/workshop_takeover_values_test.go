package database

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Values that earlier versions stored although nothing can count or show them
// must not keep an account from being converted: they are read as unknown,
// and everything else of the account is kept.
func TestWorkshopTakeoverReadsImpossibleValuesAsUnknown(t *testing.T) {
	db := mapLayerTestDB(t)
	// legacyPart mounts a part and records one service of it.
	legacyPart := func(t *testing.T, f takeoverFixture) (part, interval, event string) {
		t.Helper()
		for _, row := range []struct {
			dst  *string
			sql  string
			args []any
		}{
			{&part, `INSERT INTO gear_components(user_id,gear_id,name,type,status,installed_at,total_distance_m)
 VALUES($1,$2,'Chain','bike.chain','active',now()-interval '60 days',12000) RETURNING id`, []any{f.owner, f.gear}},
			{&interval, `INSERT INTO gear_service_intervals(component_id,name,interval_type,metric_key,interval_value)
 VALUES($1,'Wax','distance','distance_m',300000) RETURNING id`, []any{&part}},
			{&event, `INSERT INTO gear_service_events(component_id,interval_id,performed_at,cost,metric_snapshot)
 VALUES($1,$2,now()-interval '30 days',12.5,'{"distance_m": 5000}') RETURNING id`, []any{&part, &interval}},
		} {
			if err := db.Pool.QueryRow(t.Context(), row.sql, row.args...).Scan(row.dst); err != nil {
				t.Fatal(err)
			}
		}
		return part, interval, event
	}
	type spoiler func(t *testing.T, f takeoverFixture, part, interval, event string)
	// The ride of the fixture, unless a case spoils one of these readings.
	// Without a device timer, operating hours are the moving time.
	readings := map[workshop.Metric]float64{workshop.DistanceM: 12000, workshop.MovingTimeS: 60, workshop.ElapsedTimeS: 60,
		workshop.ElevationGainM: 25, workshop.ElevationLossM: 20, workshop.Uses: 1}
	unknown := map[string]workshop.Metric{"distance of a ride": workshop.DistanceM, "distance beyond any sum": workshop.DistanceM,
		"negative elevation of a ride": workshop.ElevationGainM, "lift share of a ride": workshop.DistanceM}
	undated := map[string]bool{"infinite service date": true, "service date after year 9999": true}
	for name, spoil := range map[string]spoiler{
		"control": func(*testing.T, takeoverFixture, string, string, string) {},
		"distance beyond any sum": func(t *testing.T, f takeoverFixture, _, _, _ string) {
			f.exec(t, `UPDATE activities SET distance_m=1e308 WHERE id=$1`, f.activity)
		},
		"lift share of a ride": func(t *testing.T, f takeoverFixture, _, _, _ string) {
			f.exec(t, `UPDATE activities SET lift_distance_m='NaN' WHERE id=$1`, f.activity)
		},
		"dates beyond every timestamp": func(t *testing.T, f takeoverFixture, _, _, _ string) {
			f.exec(t, `UPDATE gear SET purchased_at='2024055-01-01', purchase_date='infinity', purchase_price=900 WHERE id=$1`, f.gear)
			f.exec(t, `INSERT INTO gear(user_id,name,type,scope,is_retired,status,retired_at) VALUES($1,'Old','bike','bike',true,'retired','2024055-01-01')`, f.owner)
			f.exec(t, `INSERT INTO gear_documents(user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,document_date,document_amount)
 VALUES($1,$2,'receipt','receipt.pdf','application/pdf',1,'2024055-01-01',5)`, f.owner, f.gear)
		},
		"rotation": func(t *testing.T, f takeoverFixture, part, _, _ string) {
			f.exec(t, `WITH g AS (INSERT INTO chain_rotation_groups(user_id,gear_id,name) VALUES($1,$2,'Chains') RETURNING id)
 INSERT INTO chain_rotation_members(group_id,component_id,position,is_active,total_distance_m,last_swapped_at) SELECT id,$3,1,true,'NaN','infinity' FROM g`, f.owner, f.gear, part)
		},
		"distance of a ride": func(t *testing.T, f takeoverFixture, _, _, _ string) {
			f.exec(t, `UPDATE activities SET distance_m='NaN' WHERE id=$1`, f.activity)
		},
		"negative elevation of a ride": func(t *testing.T, f takeoverFixture, _, _, _ string) {
			f.exec(t, `UPDATE activities SET elevation_gain_m=-5 WHERE id=$1`, f.activity)
		},
		"totals": func(t *testing.T, f takeoverFixture, part, _, _ string) {
			f.exec(t, `UPDATE gear SET total_distance_m='NaN', total_elevation_gain_m='Infinity' WHERE id=$1`, f.gear)
			f.exec(t, `UPDATE gear_components SET total_distance_m='NaN' WHERE id=$1`, part)
			f.exec(t, `INSERT INTO component_assignments(component_id,gear_id,installed_at,distance_m) VALUES($1,$2,now()-interval '60 days','NaN')`, part, f.gear)
		},
		"service readings": func(t *testing.T, f takeoverFixture, _, interval, event string) {
			f.exec(t, `UPDATE gear_service_intervals SET last_service_metric_value='NaN', last_service_distance_m='NaN' WHERE id=$1`, interval)
			f.exec(t, `UPDATE gear_service_events SET metric_snapshot='{"distance_m": "NaN", "activity_count": 3}' WHERE id=$1`, event)
		},
		"infinite service date": func(t *testing.T, f takeoverFixture, _, interval, event string) {
			f.exec(t, `UPDATE gear_service_events SET performed_at='infinity' WHERE id=$1`, event)
			f.exec(t, `UPDATE gear_service_intervals SET last_service_at='infinity', next_due_at='-infinity' WHERE id=$1`, interval)
		},
		"service date after year 9999": func(t *testing.T, f takeoverFixture, _, _, event string) {
			f.exec(t, `UPDATE gear_service_events SET performed_at='20240-05-01' WHERE id=$1`, event)
		},
		"service and mounting in a later year": func(t *testing.T, f takeoverFixture, part, _, event string) {
			f.exec(t, `UPDATE gear_service_events SET performed_at=now()+interval '180 years' WHERE id=$1`, event)
			f.exec(t, `UPDATE gear_components SET installed_at=now()+interval '180 years' WHERE id=$1`, part)
		},
		"mounting dates": func(t *testing.T, f takeoverFixture, part, _, _ string) {
			f.exec(t, `UPDATE gear_components SET installed_at='-infinity', removed_at='infinity' WHERE id=$1`, part)
			f.exec(t, `INSERT INTO component_assignments(component_id,gear_id,installed_at,removed_at) VALUES($1,$2,'-infinity','infinity')`, part, f.gear)
		},
		"swap date": func(t *testing.T, f takeoverFixture, part, _, _ string) {
			f.exec(t, `INSERT INTO gear_component_swap_events(user_id,gear_id,slot_key,new_component_id,swap_date) VALUES($1,$2,'chain',$3,'infinity')`, f.owner, f.gear, part)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTakeoverFixture(t, db)
			part, interval, event := legacyPart(t, f)
			spoil(t, f, part, interval, event)
			if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
				t.Fatalf("result %+v", result)
			}
			for _, query := range []WorkshopQuery{
				{Section: "items"}, {Section: "operations"}, {Section: "legacyConflicts"}, {Section: "notices"}, {Section: "events"},
				{Section: "evidence", Gear: f.gear}, {Section: "evidence", Part: part},
			} {
				query.Limit = 50
				view, err := db.WorkshopView(t.Context(), f.owner, query)
				if err != nil {
					t.Fatalf("%s: %v", query.Section, err)
				}
				if _, err := json.Marshal(view); err != nil {
					t.Fatalf("%s: %v", query.Section, err)
				}
			}
			events := f.events(t, part)
			if len(events) != 1 || events[0].Cost == nil || *events[0].Cost != 12.5 {
				t.Fatalf("services after the conversion: %+v", events)
			}
			if undated[name] && events[0].PerformedAt != events[0].CreatedAt {
				t.Errorf("service at %s, entered at %s", events[0].PerformedAt, events[0].CreatedAt)
			}
			if _, err := db.ListServiceIntervals(t.Context(), f.owner, part); err != nil {
				t.Fatal(err)
			}
			// Only the spoiled reading is unknown; the ride still counts.
			usage, err := gearUsage(t.Context(), db.Pool, f.owner, f.gear)
			if err != nil {
				t.Fatal(err)
			}
			for metric, want := range readings {
				got := usage.Totals[metric]
				if metric == unknown[name] {
					if got.Value != 0 || got.Complete {
						t.Errorf("%s: %+v, want it unknown", metric, got)
					}
				} else if got.Value != want || !got.Complete {
					t.Errorf("%s: %+v, want %v", metric, got, want)
				}
			}
		})
	}
}

// A service recorded while a total is no number has no reading for it, and
// the last known reading of its interval stays.
func TestServiceEventWithoutKnownTotal(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	var part, interval string
	if err := db.Pool.QueryRow(t.Context(), `INSERT INTO gear_components(user_id,gear_id,name,type,status,total_distance_m,total_elevation_gain_m)
 VALUES($1,$2,'Chain','bike.chain','active','NaN',25) RETURNING id`, f.owner, f.gear).Scan(&part); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(t.Context(), `INSERT INTO gear_service_intervals(component_id,name,interval_type,metric_key,interval_value,last_service_metric_value,last_service_distance_m)
 VALUES($1,'Wax','distance','distance_m',300000,4000,4000) RETURNING id`, part).Scan(&interval); err != nil {
		t.Fatal(err)
	}
	event, err := db.CreateServiceEvent(t.Context(), part, &ServiceEventCreate{IntervalID: &interval, PerformedAt: "2026-05-01"})
	if err != nil {
		t.Fatal(err)
	}
	if _, stated := event.MetricSnapshot["distance_m"]; stated || event.MetricSnapshot["elevation_gain_m"] != 25 {
		t.Errorf("snapshot %v", event.MetricSnapshot)
	}
	var value, distance float64
	if err := db.Pool.QueryRow(t.Context(), `SELECT last_service_metric_value,last_service_distance_m FROM gear_service_intervals WHERE id=$1`, interval).Scan(&value, &distance); err != nil || value != 4000 || distance != 4000 {
		t.Errorf("last service at %v and %v, want 4000: %v", value, distance, err)
	}
}

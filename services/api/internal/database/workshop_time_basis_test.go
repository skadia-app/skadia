package database

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestWorkshopHoursAreMovingTime(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	chain := insertComponentForUsageTest(t, db, f.gear, "Chain")
	f.exec(t, `UPDATE gear SET purchase_price=10,currency='EUR' WHERE id=$1`, f.gear)
	// The stored hours were summed when they still included pauses.
	f.exec(t, `UPDATE gear SET total_activities=1,total_distance_m=12000,total_moving_time_s=60,total_time_s=90,
 total_elevation_gain_m=25,total_elevation_loss_m=20 WHERE id=$1`, f.gear)
	f.exec(t, `UPDATE gear_components SET installed_at=now()-interval '10 days' WHERE id=$1`, chain)
	f.exec(t, `INSERT INTO gear_service_intervals(component_id,name,interval_type,metric_key,interval_value,is_recurring,last_service_at)
 VALUES($1,'Wax','elapsed_time_s','elapsed_time_s',100,true,now()-interval '5 days')`, chain)

	perHour := func(when string) {
		t.Helper()
		costs, err := db.WorkshopGearCostSummary(ctx, f.owner, f.gear)
		if err != nil || costs.CostPerHour == nil || *costs.CostPerHour != 600 {
			t.Fatalf("%s: costs = %+v, %v", when, costs, err)
		}
	}
	perHour("before takeover")
	metric := "elapsed_time_s"
	if err := db.UpdateChainRotation(ctx, uuid.NewString(), uuid.NewString(), nil, nil, nil, &metric, new(3600.)); !errors.Is(err, ErrRotationMetric) {
		t.Fatalf("elapsed swap interval: %v", err)
	}

	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	perHour("after takeover")
	intervals, err := db.ListServiceIntervals(ctx, f.owner, chain)
	if err != nil || len(intervals) != 1 || intervals[0].MetricKey != "moving_time_s" || intervals[0].IntervalValue != 100 {
		t.Fatalf("intervals = %+v, %v", intervals, err)
	}
	view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Part: chain})
	if err != nil {
		t.Fatal(err)
	}
	change := func(kind, data string) error {
		_, err := db.PreviewWorkshop(ctx, f.owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{
			{Kind: kind, At: time.Now().UTC(), Target: WorkshopRef{Kind: "gear", ID: f.gear}, Data: json.RawMessage(data)}}})
		return err
	}
	task := func(metric string) string {
		return `{"service":{"task":{"name":"Inspect","start":"2026-01-01T10:00:00Z","zone":"UTC","conditions":[{"metric":"` + metric + `","limit":3600}]}}}`
	}
	if err := change("service", task("moving_time_s")); err != nil {
		t.Fatalf("moving limit: %v", err)
	}
	if err := change("service", task("elapsed_time_s")); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("elapsed limit: %v", err)
	}
	if err := change("opening", `{"balances":{"elapsed_time_s":100}}`); err != nil {
		t.Fatalf("elapsed reading: %v", err)
	}
}

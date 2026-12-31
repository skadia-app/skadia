package database

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestLoadWorkshopLegacy(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, foreign := uuid.NewString(), uuid.NewString()
	gear, foreignGear := uuid.NewString(), uuid.NewString()
	part, foreignPart := uuid.NewString(), uuid.NewString()
	for _, ids := range [][3]string{{user, gear, part}, {foreign, foreignGear, foreignPart}} {
		run(`INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, ids[0], "test-"+ids[0][:8], ids[0]+"@example.net")
		run(`INSERT INTO gear(id,user_id,name,type,scope,purchase_price,currency,purchase_date) VALUES ($1,$2,'A','bike','bike',1.23,'USD','2020-01-01')`, ids[1], ids[0])
		run(`INSERT INTO gear_components(id,gear_id,name,type,slot_key,total_distance_m,total_time_s,purchase_price)
 VALUES ($1,$2,'A','chain','drive',240000,NULL,0.07)`, ids[2], ids[1])
		run(`INSERT INTO gear_service_events(component_id,cost,performed_at) VALUES($1,0.55,'2021-01-01 23:30:00+00')`, ids[2])
		run(`INSERT INTO gear_documents(user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,file_hash,document_amount,document_currency)
 VALUES($1,$2,'invoice','Invoice','application/pdf',10,'test',0.10,'USD')`, ids[0], ids[1])
	}
	run(`INSERT INTO gear_components(gear_id,name,type,review_status) VALUES ($1,'Test','chain','pending_review')`, gear)
	run(`INSERT INTO component_assignments(component_id,gear_id,installed_at,removed_at,distance_m) VALUES($1,$2,'2020-01-01','2020-02-01',23)`, part, gear)
	run(`INSERT INTO gear_component_swap_events(user_id,gear_id,slot_key,new_component_id,swap_date) VALUES ($1,$2,'drive',$3,'2020-03-01')`, user, gear, part)
	group := uuid.NewString()
	run(`INSERT INTO chain_rotation_groups(id,user_id,gear_id,name,swap_interval_metric_key,swap_interval_value) VALUES($1,$2,$3,'Test','elapsed_time_s',7200)`, group, user, gear)
	run(`INSERT INTO chain_rotation_members(group_id,component_id,position,is_active,total_distance_m) VALUES($1,$2,1,false,25)`, group, part)
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	load := func() workshop.LegacyReport {
		t.Helper()
		r, err := loadWorkshopLegacy(ctx, tx, user, "Europe/Berlin", at, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := load()
	for _, cost := range r.Evidence.Costs {
		if cost.ServiceID != "" && cost.Date != "2021-01-02" {
			t.Fatalf("service in chosen zone: %s", cost.Date)
		}
	}
	// The two amounts without a currency take the only one of the account.
	for i, v := range []workshop.LegacyTotals{r.Before, r.After} {
		unknown, usd := 2, int64(133)
		if i == 1 {
			unknown, usd = 0, 195
		}
		if v.Parts != 2 || v.Gear != 1 || v.Rotations != 1 || v.Members != 1 || v.Assignments != 1 || v.Swaps != 1 || v.Costs != 4 || v.UnknownCurrency != unknown || v.Amounts["USD"] != usd || v.PartUsage[workshop.DistanceM] != 240000 {
			t.Fatalf("unreconciled %+v", v)
		}
	}
	if r.Evidence.Rotations[0].Metric != workshop.ElapsedTimeS || *r.Evidence.Members[0].Values[workshop.DistanceM] != 25 || *r.Evidence.Locations[0].Values[workshop.DistanceM] != 23 || len(r.Openings) != 1 || r.Openings[0].Value != 240000 {
		t.Fatalf("incorrect origins %+v", r)
	}
	conflicts := map[string]bool{}
	for _, c := range r.Conflicts {
		conflicts[c.Code] = true
	}
	if !conflicts["rotation_conflict"] || !conflicts["unconfirmed_item"] || !conflicts["missing_counterpart"] {
		t.Fatalf("unreported conflict %+v", r.Conflicts)
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	repeat, err := json.Marshal(load())
	if err != nil || !bytes.Equal(encoded, repeat) || bytes.Contains(encoded, []byte(foreignGear)) || bytes.Contains(encoded, []byte(foreignPart)) {
		t.Fatal("unstable or cross-account snapshot")
	}

	if _, err := loadWorkshopLegacy(ctx, tx, user, "Europe/Berlin", at, []workshop.Assignment{{ActivityID: "ride", GearID: gear, StartedAt: at}}, nil); err == nil {
		t.Fatal("accepted mismatched activity assignment count")
	}
	totals := r.Before
	totals.PartUsage[workshop.DistanceM]++
	if err := verifyLegacySnapshot(ctx, tx, user, totals); err == nil {
		t.Fatal("accepted mismatched part usage")
	}
	totals.PartUsage[workshop.DistanceM]--
	totals.Amounts["USD"]++
	if err := verifyLegacySnapshot(ctx, tx, user, totals); err == nil {
		t.Fatal("accepted mismatched amount")
	}
}

// Only a leg of the same sport as one with gear makes its race ambiguous. The
// swim of a triathlon needs no bike.
func TestLegacyOpenLegs(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Race Bike")
	race := func(sports ...string) string {
		t.Helper()
		whole := insertActivityForUsageTest(t, db, userID, gearID, 60000, 9000, 9600, 400, 400)
		for i, sport := range sports {
			leg := insertActivityForUsageTest(t, db, userID, gearID, 20000, 3000, 3200, 100, 100)
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id=$2, sport_type=$3 WHERE id=$1`, leg, whole, sport); err != nil {
				t.Fatal(err)
			}
			if i > 0 {
				if _, err := db.Pool.Exec(ctx, `DELETE FROM activity_gear_assignments WHERE activity_id=$1`, leg); err != nil {
					t.Fatal(err)
				}
			}
		}
		return whole
	}
	race("cycling", "swimming", "running")
	stages := race("cycling", "cycling")
	var open []string
	if err := legacyStrings(ctx, db.Pool, userID, legacyOpenLegsSQL, &open); err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0] != stages {
		t.Errorf("open multisport activities %v, want only %s", open, stages)
	}
}

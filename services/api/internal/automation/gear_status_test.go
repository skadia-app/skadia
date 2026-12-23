package automation

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A preview promises gear only where the rule would assign it, and names why
// it does not. It reads with the restricted role of previews.
func TestRulePreviewAgreesWithExecutionOnGearStatus(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool, ReadonlyPool: testdb.OpenReadonly(t)}
	ctx := t.Context()
	for name, tc := range map[string]struct {
		switched bool
		status   string
		offset   time.Duration
		reason   string
	}{
		"in use":                  {true, "active", time.Minute, ""},
		"stored":                  {true, "stored", time.Minute, "gear_stored"},
		"retired":                 {true, "retired", time.Minute, "gear_retired"},
		"before the first record": {true, "active", -time.Hour, "gear_unresolved"},
		"legacy, stored":          {false, "stored", time.Minute, ""},
		"another role":            {true, "assigned", time.Minute, "gear_assigned"},
		"legacy, another role":    {false, "assigned", time.Minute, "gear_assigned"},
		"legacy, retired":         {false, "retired", 48 * time.Hour, "gear_retired"},
	} {
		t.Run(name, func(t *testing.T) {
			owner := uuid.NewString()
			if _, err := pool.Exec(ctx, `INSERT INTO users(id,username,email,email_verified,registration_source,is_active)
 VALUES($1,$2,$3,true,'test',true)`, owner, "gearstatus_"+owner[:8], "gearstatus_"+owner[:8]+"@example.com"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, owner) })
			g, err := db.CreateGear(ctx, owner, &model.GearCreate{Name: "Tour", Type: "bike"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.switched {
				if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover: %+v %v", res, err)
				}
			}
			assigned := tc.status == "assigned"
			if tc.status != "active" && !assigned {
				if err := db.UpdateGearStatus(ctx, g.ID, owner, tc.status); err != nil {
					t.Fatal(err)
				}
			}
			var activity string
			if err := pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at,distance_m) VALUES($1,'cycling',$2,5000) RETURNING id`,
				owner, time.Now().Add(tc.offset)).Scan(&activity); err != nil {
				t.Fatal(err)
			}
			if assigned {
				if _, err := pool.Exec(ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'additional','user')`, owner, activity, g.ID); err != nil {
					t.Fatal(err)
				}
			}
			rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Tour", TriggerEvent: "on_manual_apply", ConditionsLogic: "and",
				Conditions: json.RawMessage(`[{"field":"distance_m","op":"gt","value":1000}]`),
				Actions:    json.RawMessage(`[{"action":"set_gear","params":{"gear_id":"` + g.ID + `"}}]`)})
			if err != nil {
				t.Fatal(err)
			}
			sim, err := SimulateSavedRules(ctx, db, owner, rule.ID, false, 0, 5)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(sim)
			var preview struct {
				Matches []struct {
					Rules []struct {
						Suppressed bool
						Reason     string
					}
				}
			}
			if err := json.Unmarshal(raw, &preview); err != nil || len(preview.Matches) != 1 || len(preview.Matches[0].Rules) != 1 {
				t.Fatalf("preview: %s %v", raw, err)
			}
			hit := preview.Matches[0].Rules[0]
			changed, err := ApplyRulesToActivityWithOptions(ctx, db, activity, owner, []model.AutomationRule{*rule}, Manual, ApplyOptions{})
			if err != nil || changed != (tc.reason == "") || hit.Suppressed == changed || hit.Reason != tc.reason {
				t.Fatalf("preview %+v, want reason %q; execution changed=%v %v", hit, tc.reason, changed, err)
			}
		})
	}
}

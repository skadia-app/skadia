package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestWorkshopConversionRejectsNewRuleReferences(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	owner, origin, bike := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source)
 VALUES ($1,$2,$3,true,'test')`, owner, "test-"+owner[:8], owner+"@example.net"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope,review_status) VALUES
 ($1,$2,'Chain','bike.chain','bike','converted'), ($3,$2,'Bike','bike','bike','confirmed')`, origin, owner, bike); err != nil {
		t.Fatal(err)
	}
	action := func(id string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`[{"action":"set_gear","params":{"gear_id":%q}}]`, id))
	}
	create := &model.AutomationRuleCreate{Name: "Inactive", IsActive: new(false),
		Conditions: json.RawMessage(`[{"field":"distance_m","op":"gt","value":10}]`), Actions: action(origin)}
	if _, err := db.CreateRuleTx(ctx, tx, owner, create); !errors.Is(err, ErrInvalidRuleReference) {
		t.Fatalf("inactive create: %v", err)
	}
	create.Actions = action(bike)
	rule, err := db.CreateRuleTx(ctx, tx, owner, create)
	if err != nil {
		t.Fatal(err)
	}
	branches := json.RawMessage(fmt.Sprintf(`[{"type":"if","condition_groups":[{"logic":"and","conditions":%s}],"actions":%s}]`, create.Conditions, action(origin)))
	if _, err := db.UpdateRuleTx(ctx, tx, rule.ID, owner, &model.AutomationRuleUpdate{Branches: branches}); !errors.Is(err, ErrInvalidRuleReference) {
		t.Fatalf("inactive branch update: %v", err)
	}
	check := model.AutomationRule{Name: "Exclude", TriggerEvent: "on_enrichment_complete", ConditionsLogic: "and",
		Conditions: json.RawMessage(fmt.Sprintf(`[{"field":"gear_id","op":"neq","value":%q}]`, origin)), Actions: json.RawMessage(`[{"action":"notify","params":{"template":"Ride"}}]`)}
	if err := ValidateRuleTargets(ctx, tx, owner, check); !errors.Is(err, ErrRuleReference) {
		t.Fatalf("negative condition accepted: %v", err)
	}
}

func TestWorkshopConversionRuleSaveDoesNotWaitForUsageRefresh(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	owner, bike := uuid.NewString(), uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source)
 VALUES ($1,$2,$3,true,'test')`, owner, "test-"+owner[:8], owner+"@example.net"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, owner); err != nil {
			t.Error(err)
		}
	}()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope) VALUES ($1,$2,'Bike','bike','bike')`, bike, owner); err != nil {
		t.Fatal(err)
	}
	refresh, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer refresh.Rollback(ctx)
	if _, err := refresh.Exec(ctx, `SELECT id FROM gear WHERE id=$1 FOR UPDATE`, bike); err != nil {
		t.Fatal(err)
	}
	save, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer save.Rollback(ctx)
	if _, err := save.Exec(ctx, `SET LOCAL lock_timeout='1s'`); err != nil {
		t.Fatal(err)
	}
	input := &model.AutomationRuleCreate{Name: "Inactive", IsActive: new(false),
		Conditions: json.RawMessage(`[{"field":"distance_m","op":"gt","value":10}]`),
		Actions:    json.RawMessage(fmt.Sprintf(`[{"action":"set_gear","params":{"gear_id":%q}}]`, bike))}
	if _, err := db.CreateRuleTx(ctx, save, owner, input); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("concurrent rule save: %v", err)
	}
}

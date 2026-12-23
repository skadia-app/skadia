package database

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// takenOverMergeTest returns an account whose equipment is kept in the
// workshop history since the given time.
func takenOverMergeTest(t *testing.T, at time.Time) workshopMergeTest {
	t.Helper()
	db, owner := gearTestDB(t)
	x := workshopMergeTest{t, db, owner}
	x.commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	return x
}

func (x workshopMergeTest) importGear(key, gearType string, settled bool) (string, GarminGearState) {
	x.t.Helper()
	id, state, err := x.db.ImportGarminGear(x.t.Context(), x.owner, []string{key, key + "-old"}, &model.GearCreate{Name: "Tour " + key, Type: gearType}, false, settled)
	if err != nil {
		x.t.Fatal(err)
	}
	return id, state
}

func (x workshopMergeTest) typeOf(gearID string) (gearType string, settled bool) {
	x.t.Helper()
	if err := x.db.Pool.QueryRow(x.t.Context(), `SELECT type,garmin_type_settled FROM gear WHERE id=$1`, gearID).Scan(&gearType, &settled); err != nil {
		x.t.Fatal(err)
	}
	return gearType, settled
}

func TestWorkshopGarminGearImportAndCorrection(t *testing.T) {
	x := takenOverMergeTest(t, time.Now().UTC().Add(-time.Hour))
	ctx := t.Context()
	correct := func(id string) bool {
		t.Helper()
		corrected, err := x.db.CorrectGarminGearOnReimport(ctx, x.owner, id, []string{"bike"}, "bike.road", "bike", true, true)
		if err != nil {
			t.Fatal(err)
		}
		return corrected
	}
	id, state := x.importGear("a", "bike", false)
	if state != GarminGearNew {
		t.Fatalf("first import: state %d", state)
	}
	if again, state := x.importGear("a", "bike", false); again != id || state != GarminGearKnown {
		t.Fatalf("second import: %s (%d), want %s", again, state, id)
	}
	if !correct(id) {
		t.Fatal("coarse type was not corrected")
	}
	if got, settled := x.typeOf(id); got != "bike.road" || !settled {
		t.Fatalf("corrected type %s, settled %v", got, settled)
	}
	if correct(id) {
		t.Fatal("type was corrected twice")
	}

	// The user's own classification is final, also when it is taken back.
	chosen, _ := x.importGear("b", "bike", false)
	for _, gearType := range []string{"bike.mtb", "bike"} {
		change, err := workshopIdentityChange("edit", WorkshopRef{Kind: "gear", ID: chosen}, time.Now().UTC(), 0,
			workshop.IdentityInput{Name: "Tour b", TypeKey: gearType, Scope: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		x.commit(change)
	}
	if correct(chosen) {
		t.Fatal("import replaced the user's type")
	}
}

// An unspecific entry corrects the type and leaves it open for a later one.
// The other details stay, also those that change while the import waits.
func TestWorkshopGarminGearCorrectionKeepsDetails(t *testing.T) {
	x := takenOverMergeTest(t, time.Now().UTC().Add(-time.Hour))
	ctx := t.Context()
	id, _, err := x.db.ImportGarminGear(ctx, x.owner, []string{"a"}, &model.GearCreate{Name: "Tour", Type: "other", Modifiers: map[string]any{"is_indoor": true}}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := workshopIdentityChange("edit", WorkshopRef{Kind: "gear", ID: id}, time.Now().UTC(), 0,
		workshop.IdentityInput{Name: "Renamed", TypeKey: "other", Scope: "other", Modifiers: map[string]any{"is_indoor": true}})
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		corrected bool
		err       error
	}
	done := make(chan outcome, 1)
	started := false
	if _, err := x.db.commitWorkshopCompatWith(ctx, x.owner, []WorkshopChange{edit}, workshopCommit{prepare: func(ctx context.Context, tx pgx.Tx) error {
		if !started {
			started = true
			go func() {
				corrected, err := x.db.CorrectGarminGearOnReimport(ctx, x.owner, id, []string{"other"}, "bike", "bike", true, false)
				done <- outcome{corrected, err}
			}()
		}
		for waiting := false; !waiting && len(done) == 0; time.Sleep(10 * time.Millisecond) {
			if err := x.db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock')`).Scan(&waiting); err != nil {
				return err
			}
		}
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || !got.corrected {
		t.Fatalf("correction: %+v", got)
	}
	g, err := x.db.GetGear(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if g.Name != "Renamed" || g.Type != "bike" || g.Scope != "bike" || g.Modifiers["is_electric"] != true || g.Modifiers["is_indoor"] != true {
		t.Fatalf("corrected gear: %s %s/%s %v", g.Name, g.Type, g.Scope, g.Modifiers)
	}
	if _, settled := x.typeOf(id); settled {
		t.Fatal("an unspecific entry settled the type")
	}
}

// Merged gear leads to the gear that stays, together with what the user took
// off an activity. Gear that became something else has no gear to offer.
func TestWorkshopGarminGearAfterMergeAndConversion(t *testing.T) {
	x := takenOverMergeTest(t, time.Now().UTC().Add(-time.Hour))
	ctx := t.Context()
	source, _ := x.importGear("source", "bike", true)
	primary, _ := x.importGear("primary", "bike", true)
	activity := uuid.NewString()
	x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m) VALUES($1,$2,'cycling',now(),12000)`, activity, x.owner)
	added, err := x.db.AddActivityGearAssignment(ctx, x.owner, activity, source, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := x.db.RemoveActivityGearAssignment(ctx, x.owner, activity, added.ID); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]string{"primaryId": primary})
	x.commit(WorkshopChange{Kind: "merge", At: time.Now().UTC(), Target: WorkshopRef{Kind: "gear", ID: source}, Data: data})
	if id, state := x.importGear("source", "bike", true); id != primary || state != GarminGearMerged {
		t.Fatalf("merged gear: %s (%d), want %s", id, state, primary)
	}
	if got, err := x.db.BackfillActivityGear(ctx, x.owner, activity, []string{primary}); err != nil || got.Linked {
		t.Fatalf("import added removed gear again: %+v, %v", got, err)
	}
	if got, err := x.db.OfferRecordedGear(ctx, x.owner, activity, RecordedGear{Items: []string{primary}}); err != nil || got.Proposed {
		t.Fatalf("import proposed removed gear again: %+v, %v", got, err)
	}

	converted, _ := x.importGear("converted", "bike", true)
	if err := x.db.WithUserTx(ctx, x.owner, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('skadia.workshop_projection_owner',$1,true)`, x.owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE gear SET review_status='converted',status='retired',is_retired=true WHERE id=$1`, converted)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if id, state := x.importGear("converted", "bike", true); id != "" || state != GarminGearConverted {
		t.Fatalf("converted gear: %s (%d)", id, state)
	}
	ids, err := x.db.GearIDsByGarminID(ctx, x.owner, []string{"source", "converted", "missing"})
	if err != nil || len(ids) != 1 || ids["source"] != primary {
		t.Fatalf("gear by identifier: %v, %v", ids, err)
	}
}

func TestWorkshopOperatingTimePrefersDeviceTimer(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	x := takenOverMergeTest(t, at)
	gear, _ := x.importGear("a", "bike", true)
	x.commit(WorkshopChange{Kind: "status", At: at, Target: WorkshopRef{Kind: "gear", ID: gear}, Data: json.RawMessage(`{"state":"active"}`)})
	for _, r := range []struct{ timer, moving *int }{{new(1500), new(1200)}, {nil, new(1100)}} {
		activity := uuid.NewString()
		x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,elapsed_time_s,timer_time_s,moving_time_s)
 VALUES($1,$2,'cycling',$3,4000,$4,$5)`, activity, x.owner, at.Add(time.Hour), r.timer, r.moving)
		if _, err := x.db.AddActivityGearAssignment(t.Context(), x.owner, activity, gear, "primary"); err != nil {
			t.Fatal(err)
		}
	}
	v, err := x.db.WorkshopView(t.Context(), x.owner, WorkshopQuery{Gear: gear})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Gear.Lifetime[workshop.ElapsedTimeS].Value; got != 2600 {
		t.Errorf("operating time %v, want 2600", got)
	}
	if got := v.Gear.Lifetime[workshop.MovingTimeS].Value; got != 2300 {
		t.Errorf("moving time %v, want 2300", got)
	}
}

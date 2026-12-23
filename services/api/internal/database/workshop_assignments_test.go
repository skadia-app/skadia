package database

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestWorkshopAssignmentsAtActivityStart(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	owner, gear := uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec("INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')", owner, "assignment_"+owner[:8], owner+"@example.com")
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", owner); err != nil {
			t.Error(err)
		}
	})
	exec(`INSERT INTO gear(id,user_id,name,type,scope,applicable_sport_predicates) VALUES($1,$2,'Road','bike','bike','[{"sport_type":"cycling"}]')`, gear, owner)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-24 * time.Hour)
	activity := func(offset time.Duration) string {
		t.Helper()
		id := uuid.NewString()
		exec("INSERT INTO activities(id,user_id,sport_type,title,started_at,distance_m) VALUES($1,$2,'cycling','Tour',$3,1200)", id, owner, at.Add(offset))
		return id
	}
	historical := activity(-time.Hour)
	if err := db.AssignManualActivityGear(ctx, owner, historical, gear); err != nil {
		t.Fatal(err)
	}
	commit := func(changes ...WorkshopChange) {
		t.Helper()
		var rev string
		if err := db.Pool.QueryRow(ctx, "SELECT COALESCE((SELECT revision::text FROM workshop_accounts WHERE user_id=$1),'0')", owner).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: rev, Changes: changes}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		if _, err := db.CommitWorkshop(ctx, owner, r); err != nil {
			t.Fatalf("commit: %v %+v", err, preview.Issues)
		}
	}
	state := func(offset time.Duration, order int64, status string) WorkshopChange {
		data, _ := json.Marshal(map[string]string{"state": status})
		return WorkshopChange{Kind: "status", At: at.Add(offset), Order: order, Target: WorkshopRef{Kind: "gear", ID: gear}, Data: data}
	}
	commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)}, state(time.Hour, 1, "stored"), state(2*time.Hour, 2, "active"), state(3*time.Hour, 3, "retired"))
	active, stored, returned, retired, unknown := activity(time.Hour-time.Microsecond), activity(time.Hour), activity(2*time.Hour), activity(3*time.Hour), activity(-time.Minute)
	check := func(t *testing.T, id string, assigned bool, proposal string) {
		t.Helper()
		var actual bool
		var source string
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3),
 coalesce((SELECT source FROM workshop_assignment_reviews WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3),'')`, owner, id, gear).Scan(&actual, &source); err != nil || actual != assigned || source != proposal {
			t.Fatalf("assignment %v suggestion %q, want %v/%q: %v", actual, source, assigned, proposal, err)
		}
	}
	t.Run("workshop lock", func(t *testing.T) {
		candidate := activity(30 * time.Minute)
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := SetUserPrimaryGearTx(ctx, tx, owner, gear, []string{candidate}); err != nil {
			t.Fatal(err)
		}
		var acquired bool
		if err := db.Pool.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('workshop:' || $1::text,0))`, owner).Scan(&acquired); err != nil || acquired {
			t.Fatalf("concurrent status writer acquired lock %t: %v", acquired, err)
		}
		check(t, candidate, false, "")
	})
	t.Run("manual", func(t *testing.T) {
		if _, err := SetUserPrimaryGearTx(ctx, db.Pool, owner, gear, []string{historical}); err != nil {
			t.Fatal(err)
		}
		if changed, previous, err := SetPrimaryGearForActivityRespectingUserTx(ctx, db.Pool, historical, owner, gear, "rule"); err != nil || changed || previous != gear {
			t.Fatalf("historical primary changed=%t previous=%q: %v", changed, previous, err)
		}
		check(t, historical, true, "")
		if _, err := SetUserPrimaryGearTx(ctx, db.Pool, owner, gear, []string{active, stored}); err == nil {
			t.Error("batch accepted stored item")
		}
		check(t, active, false, "")
		if _, err := db.AddActivityGearAssignment(ctx, owner, retired, gear, "worn"); err == nil {
			t.Error("additional role accepted retired gear")
		}
		// No recorded state before the takeover: the user's assignment stands.
		earlier := activity(-2 * time.Minute)
		if err := db.AssignManualActivityGear(ctx, owner, earlier, gear); err != nil {
			t.Errorf("manual assignment with unknown status: %v", err)
		}
		check(t, earlier, true, "")
		raw, _ := json.Marshal(gear)
		if _, err := db.UpdateActivity(ctx, stored, owner, &model.ActivityUpdate{Title: new("Changed"), GearID: raw}); err == nil {
			t.Error("accepted a conflicting edit")
		}
		var title string
		if err := db.Pool.QueryRow(ctx, "SELECT title FROM activities WHERE id=$1", stored).Scan(&title); err != nil || title != "Tour" {
			t.Fatalf("partial edit %q: %v", title, err)
		}
		if _, err := db.AddActivityGearAssignment(ctx, owner, active, gear, "worn"); err != nil {
			t.Fatal(err)
		}
		check(t, active, true, "")
	})
	t.Run("automated", func(t *testing.T) {
		proposed, free := activity(-time.Minute), activity(30*time.Minute)
		want := map[string]GearBlock{stored: GearStored, retired: GearRetired, proposed: GearUnresolved, free: ""}
		preview := func() {
			t.Helper()
			open, err := db.OpenGearProposals(ctx, owner)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.RulePreviewTx(ctx, owner, func(tx pgx.Tx) error {
				blocks, err := RuleGearBlocks(ctx, tx, owner, slices.Collect(maps.Keys(want)), []string{gear, uuid.NewString()}, open)
				for id, block := range want {
					if got, exists := blocks[id][gear]; !exists || got != block || len(blocks[id]) != 1 {
						t.Errorf("preview %v, want %q", blocks[id], block)
					}
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		preview()
		check(t, proposed, false, "")
		for id, block := range want {
			if got, err := db.PrepareRuleGearAssignment(ctx, id, owner, gear); err != nil || got != block {
				t.Fatalf("prepare %q, want %q: %v", got, block, err)
			}
		}
		// A proposal that is not decided blocks also gear in use.
		if _, err := db.Pool.Exec(ctx, `INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source)
 SELECT user_id,id,$2,started_at,'import' FROM activities WHERE id=$1`, free, gear); err != nil {
			t.Fatal(err)
		}
		want[free] = GearUnresolved
		preview()
		check(t, proposed, false, "rule")
		if err := db.AssignGearByRulesForActivity(ctx, owner, stored, "cycling", "", sport.ModifierValues{}); err != nil {
			t.Fatal(err)
		}
		check(t, stored, false, "")
		if changed, err := db.ApplyImportGearChange(ctx, owner, retired, gear); err != nil || changed {
			t.Fatalf("imported retired gear %t: %v", changed, err)
		}
		if err := db.FinishRuleGearImport(ctx, owner, retired, false); err != nil {
			t.Fatal(err)
		}
		check(t, retired, false, "")
		if changed, err := db.ApplyRuleChange(ctx, owner, returned, "gear_id", gear); err != nil || !changed {
			t.Fatalf("reactivation %t: %v", changed, err)
		}
		check(t, returned, true, "")
		for _, source := range []string{"rule", "default", "fusion", "split"} {
			id := activity(-2 * time.Hour)
			var err error
			switch source {
			case "rule":
				_, err = db.ApplyRuleChange(ctx, owner, id, "gear_id", gear)
			case "default":
				err = db.AssignGearByRulesForActivity(ctx, owner, id, "cycling", "", sport.ModifierValues{})
			default:
				_, err = SetPrimaryGearForActivityTx(ctx, db.Pool, id, gear, source)
			}
			if err != nil {
				t.Fatal(err)
			}
			check(t, id, false, source)
		}
	})
	t.Run("handoff", func(t *testing.T) {
		for range 2 {
			if _, err := db.BeginRuleGearImport(ctx, owner, unknown, RecordedGear{Items: []string{gear}}); err != nil {
				t.Fatal(err)
			}
			if err := db.FinishRuleGearImport(ctx, owner, unknown, true); err != nil {
				t.Fatal(err)
			}
		}
		check(t, unknown, false, "import")
		var finished bool
		if err := db.Pool.QueryRow(ctx, `SELECT cardinality(rule_pending_gear_ids)=0 AND NOT ('processing'=ANY(rule_unavailable_sources)) FROM activities WHERE id=$1`, unknown).Scan(&finished); err != nil || !finished {
			t.Fatalf("handoff %v: %v", finished, err)
		}
		commit(state(-time.Hour, 0, "active"))
		if changed, err := db.ApplyRuleChange(ctx, owner, unknown, "gear_id", gear); err != nil || changed {
			t.Fatalf("background confirmation %t: %v", changed, err)
		}
		check(t, unknown, false, "import")
		if _, err := SetUserPrimaryGearTx(ctx, db.Pool, owner, gear, []string{unknown}); err != nil {
			t.Fatal(err)
		}
		check(t, unknown, true, "")
	})
}

// After the takeover the status before the takeover instant is unknown, as
// nothing dates it. A manual assignment of an earlier ride is the user's own
// evidence and is accepted; only a recorded stored or retired period
// rejects it (see TestWorkshopAssignmentsAtActivityStart).
func TestWorkshopManualAssignmentBeforeTakeover(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	owner, gear := uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec("INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')", owner, "assignment_"+owner[:8], owner+"@example.com")
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", owner); err != nil {
			t.Error(err)
		}
	})
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec(`INSERT INTO gear(id,user_id,name,type,scope,purchase_date,created_at) VALUES($1,$2,'Road','bike','bike',$3::date,$3)`, gear, owner, now.AddDate(0, 0, -400))
	ride := func(days int) string {
		t.Helper()
		id := uuid.NewString()
		exec("INSERT INTO activities(id,user_id,sport_type,title,started_at,distance_m) VALUES($1,$2,'cycling','Tour',$3,1200)", id, owner, now.AddDate(0, 0, -days))
		return id
	}
	for i := range 24 {
		if err := db.AssignManualActivityGear(ctx, owner, ride(390-15*i), gear); err != nil {
			t.Fatal(err)
		}
	}
	later := ride(30)
	var rev string
	if err := db.Pool.QueryRow(ctx, "SELECT COALESCE((SELECT revision::text FROM workshop_accounts WHERE user_id=$1),'0')", owner).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: rev, Changes: []WorkshopChange{
		{Kind: "takeover", At: now.Add(-time.Minute), Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, owner, later, gear, ""); err != nil {
		t.Fatalf("manual assignment before the takeover: %v", err)
	}
	var assigned bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3)`, owner, later, gear).Scan(&assigned); err != nil || !assigned {
		t.Fatalf("assigned %v: %v", assigned, err)
	}
}

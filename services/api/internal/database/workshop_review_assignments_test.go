package database

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestWorkshopConversionBlocksHistoricalAssignments(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	owner, origin, bike, activity, older := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, owner, "test-"+owner[:8], owner+"@example.net")
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", owner); err != nil {
			t.Error(err)
		}
	})
	run(`INSERT INTO gear(id,user_id,name,type,scope,applicable_sport_predicates,created_at) VALUES
 ($1,$2,'Chain','bike.chain','bike','[{"sport_type":"cycling"}]',now()-interval '1 day'),
 ($3,$2,'Bike','bike','bike','[{"sport_type":"cycling"}]',now())`, origin, owner, bike)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-24 * time.Hour)
	run(`INSERT INTO activities(id,user_id,sport_type,started_at) VALUES ($1,$2,'cycling',$3),($4,$2,'cycling',$5)`, activity, owner, at.Add(time.Hour), older, at.Add(-time.Hour))

	// A restore may contain gear before the corresponding journal is available.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE gear SET review_status='converted' WHERE id=$1`, origin); err != nil {
		t.Fatal(err)
	}
	if err := CheckWorkshopAssignmentsTx(ctx, tx, owner, origin, []string{activity}, "primary"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore accepted a converted source: %v", err)
	}
	if allowed, err := automaticAssignmentAllowed(ctx, tx, nil, owner, activity, origin, "import", false); err != nil || allowed {
		t.Fatalf("import allowed=%v: %v", allowed, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	var rev string
	if err := db.Pool.QueryRow(ctx, `SELECT coalesce((SELECT revision::text FROM workshop_accounts WHERE user_id=$1),'0')`, owner).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: rev, Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatalf("takeover: %v %+v", err, preview.Issues)
	}
	defaultGear := func(want string) {
		t.Helper()
		got, err := db.findDefaultGearForActivity(ctx, owner, activity, sport.Tuple{SportType: "cycling"}, sport.ModifierValues{})
		if err != nil || got != want {
			t.Fatalf("default gear %q want %q: %v", got, want, err)
		}
	}
	defaultGear(origin)
	// Preserve the previously active interval in the replayed status history.
	if err := db.WithUserTx(ctx, owner, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('skadia.workshop_projection_owner',$1,true)`, owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE gear SET review_status='converted',status='retired',is_retired=true,retired_at=current_date WHERE user_id=$1 AND id=$2`, owner, origin)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	defaultGear(bike)
	if _, err := SetUserPrimaryGearTx(ctx, db.Pool, owner, origin, []string{activity, older}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("manual batch: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, owner, activity, origin, "worn"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("secondary role: %v", err)
	}
	for _, id := range []string{activity, older} {
		if block, err := db.PrepareRuleGearAssignment(ctx, id, owner, origin); err != nil || block != GearMissing {
			t.Fatalf("proposal %q: %v", block, err)
		}
		for _, source := range []string{"split", "fusion", "rule"} {
			if _, err := SetPrimaryGearForActivityTx(ctx, db.Pool, id, origin, source); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.BeginRuleGearImport(ctx, owner, id, RecordedGear{Items: []string{origin}}); err != nil {
			t.Fatal(err)
		}
		var blocked bool
		err := db.Pool.QueryRow(ctx, `SELECT cardinality(rule_pending_gear_ids)=0
 AND NOT EXISTS(SELECT FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2)
 AND NOT EXISTS(SELECT FROM workshop_assignment_reviews WHERE user_id=$1 AND activity_id=$2)
 FROM activities WHERE user_id=$1 AND id=$2`, owner, id).Scan(&blocked)
		if err != nil || !blocked {
			t.Fatalf("assignment, review or pending work resurrected a conversion: %v", err)
		}
		if err := db.FinishRuleGearImport(ctx, owner, id, false); err != nil {
			t.Fatal(err)
		}
	}
}

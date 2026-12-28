package auth

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// An activated workshop survives export, account deletion and restore into
// another account: the journal, its receipt links, proposals, part numbers
// and the mount state are restored, and deletion leaves no workshop rows.
func TestWorkshopExportDeleteRestore(t *testing.T) {
	pool := openGearExportDB(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	source := createUserForGearTest(t, pool)
	gear, spare := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$3,'Tour','bike','bike'),($2,$3,'Commuter','bike','bike')`, gear, spare, source); err != nil {
		t.Fatal(err)
	}
	activity := insertActivityForGear(t, pool, source)
	insertAssignment(t, pool, source, activity, gear)
	var part, receipt, shifter string
	if err := pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Shifter','bike.trigger','stored') RETURNING id`, source).Scan(&shifter); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Chain','bike.chain','stored') RETURNING id`, source).Scan(&part); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO gear_documents(user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes)
 VALUES($1,$2,'invoice','invoice.pdf','application/pdf',123) RETURNING id`, source, gear).Scan(&receipt); err != nil {
		t.Fatal(err)
	}

	at := time.Now().UTC().Truncate(time.Microsecond).Add(-48 * time.Hour)
	commit := func(owner string, changes ...database.WorkshopChange) {
		t.Helper()
		view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{})
		if err != nil {
			t.Fatal(err)
		}
		r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: changes}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatalf("preview %s: %v", changes[0].Kind, err)
		}
		r.Digest = preview.Digest
		if _, err := db.CommitWorkshop(ctx, owner, r); err != nil {
			t.Fatalf("commit %s: %v", changes[0].Kind, err)
		}
	}
	commit(source, database.WorkshopChange{Kind: "takeover", At: at, Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)})
	moves, err := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: part, GearID: gear, Slot: "chain", Exclusive: true}, {PartID: shifter, GearID: gear, Slot: workshop.BikeLeft}}})
	if err != nil {
		t.Fatal(err)
	}
	cost, err := json.Marshal(map[string]workshop.CostChange{"cost": {Posting: &workshop.CostEntry{Kind: workshop.CostPurchase, State: workshop.CostBooked,
		PayerGearID: gear, Amount: "34.90", Currency: "EUR", ReceiptIDs: []string{receipt}}}})
	if err != nil {
		t.Fatal(err)
	}
	commit(source,
		database.WorkshopChange{Kind: "move", At: at.Add(time.Hour), Target: database.WorkshopRef{Kind: "part", ID: part}, Data: moves},
		database.WorkshopChange{Kind: "cost", At: at.Add(time.Hour), Order: 1, Target: database.WorkshopRef{Kind: "part", ID: part}, Data: cost},
	)
	if _, err := pool.Exec(ctx, `INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source) VALUES($1,$2,$3,$4,'rule')`, source, activity, spare, at); err != nil {
		t.Fatal(err)
	}

	if err := db.SetGearDistinct(ctx, source, gear, spare, true); err != nil {
		t.Fatal(err)
	}

	type counts struct{ accounts, requests, operations, reviews, distinct, receiptLinks, parts, documents int }
	count := func(owner string) counts {
		t.Helper()
		var c counts
		if err := pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM workshop_accounts WHERE user_id=$1 AND taken_over_at IS NOT NULL),
 (SELECT count(*) FROM workshop_requests WHERE user_id=$1),
 (SELECT count(*) FROM workshop_operations WHERE user_id=$1),
 (SELECT count(*) FROM workshop_assignment_reviews WHERE user_id=$1),
 (SELECT count(*) FROM gear_distinct_pairs p JOIN gear a ON a.id=p.gear_a JOIN gear b ON b.id=p.gear_b
   WHERE p.user_id=$1 AND a.user_id=$1 AND b.user_id=$1),
 (SELECT count(*) FROM workshop_operations o JOIN gear_documents d ON d.user_id=o.user_id
   AND o.payload #> '{cost,posting,receiptIds}' ? d.id::text WHERE o.user_id=$1),
 (SELECT count(*) FROM gear_components WHERE user_id=$1),
 (SELECT count(*) FROM gear_documents WHERE user_id=$1)`, owner).Scan(
			&c.accounts, &c.requests, &c.operations, &c.reviews, &c.distinct, &c.receiptLinks, &c.parts, &c.documents); err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := count(source)
	if before != (counts{accounts: 1, requests: 2, operations: 3, reviews: 1, distinct: 1, receiptLinks: 1, parts: 2, documents: 1}) {
		t.Fatalf("seeded %+v", before)
	}
	var number int64
	if err := pool.QueryRow(ctx, `SELECT part_number FROM gear_components WHERE id=$1`, part).Scan(&number); err != nil {
		t.Fatal(err)
	}

	path := runExportForUser(t, pool, source)
	t.Cleanup(func() { os.Remove(path) })

	if _, err := pool.Exec(ctx, `UPDATE users SET deleted_at=NOW() WHERE id=$1`, source); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteUserData(ctx, source, nil); err != nil {
		t.Fatalf("DeleteUserData: %v", err)
	}
	var invalidations int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workshop_invalidations WHERE user_id=$1`, source).Scan(&invalidations); err != nil || invalidations != 0 {
		t.Fatalf("invalidations %d: %v", invalidations, err)
	}
	if after := count(source); after != (counts{}) {
		t.Fatalf("deletion left %+v", after)
	}
	var anyAccount bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_accounts WHERE user_id=$1)`, source).Scan(&anyAccount); err != nil || anyAccount {
		t.Fatalf("account row survived: %v", err)
	}

	target := createUserForGearTest(t, pool)
	src, err := dataimport.NewZipSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	result, err := (&dataimport.Engine{DB: pool, ShadowFS: newRoundtripShadowFS()}).RunImport(ctx, dataimport.ImportInput{Source: src, TargetUserID: target})
	if err != nil || result.EntitiesFailed != 0 {
		t.Fatalf("restore: %v %+v", err, result.Errors)
	}
	// Replaying the restored journal activates the destination again.
	if restored := count(target); restored != before {
		t.Fatalf("restored %+v, want %+v", restored, before)
	}
	var zone string
	if err := pool.QueryRow(ctx, `SELECT zone FROM workshop_accounts WHERE user_id=$1`, target).Scan(&zone); err != nil || zone != "Europe/Berlin" {
		t.Fatalf("restored zone %q: %v", zone, err)
	}
	var mounted int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM gear_components c JOIN gear g ON g.id=c.gear_id AND g.user_id=c.user_id
 WHERE c.user_id=$1 AND c.part_number=$2 AND g.name='Tour'`, target, number).Scan(&mounted); err != nil || mounted != 1 {
		t.Fatalf("restored mount %d: %v", mounted, err)
	}
	var restoredID string
	if err := pool.QueryRow(ctx, `SELECT id FROM gear_components WHERE user_id=$1 AND name='Shifter'`, target).Scan(&restoredID); err != nil {
		t.Fatal(err)
	}
	view, err := db.WorkshopView(ctx, target, database.WorkshopQuery{Part: restoredID})
	if err != nil || view.Part == nil || view.Part.At.BikePosition != workshop.BikeLeft || !view.Part.At.Since.Equal(at.Add(time.Hour)) {
		t.Fatalf("restored position %+v: %v", view.Part, err)
	}
}

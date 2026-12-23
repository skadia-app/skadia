package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopConfirmation(t *testing.T) {
	db := mapLayerTestDB(t)
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	otherGear := insertGearForUsageTest(t, db, other, "Tour")
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	activity := insertActivityForUsageTest(t, db, owner, gear, 12000, 60, 90, 25, 20)
	var part string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Wheel','bike.wheel','stored') RETURNING id`, owner).Scan(&part); err != nil {
		t.Fatal(err)
	}
	revision := func() string {
		var rev string
		if err := db.Pool.QueryRow(ctx, `SELECT revision::text FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	req := WorkshopRequest{RequestID: uuid.NewString(), Revision: revision(), Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Legacy == nil || preview.Legacy.Before.Parts != 1 || preview.Digest == "" {
		t.Fatalf("invalid takeover: %+v", preview)
	}
	req.Digest = preview.Digest
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET distance_m=14000 WHERE id=$1`, activity); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CommitWorkshop(ctx, owner, req); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("expected stale activity: %v", err)
	}
	req.Revision, req.Digest = revision(), ""
	preview, err = db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Digest = preview.Digest
	var results [2]WorkshopResult
	var errs [2]error
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() { results[i], errs[i] = db.CommitWorkshop(ctx, owner, req) })
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || !reflect.DeepEqual(results[0], results[1]) || results[0].Revision != revision() {
		t.Fatalf("repeat %+v %v", results, errs)
	}
	req.Changes[0].At = at.Add(-time.Hour)
	if _, err := db.CommitWorkshop(ctx, owner, req); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("changed replay: %v", err)
	}
	move := func(target string) WorkshopRequest {
		data, _ := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: part, GearID: target, Slot: "front", Exclusive: true}}})
		return WorkshopRequest{RequestID: uuid.NewString(), Revision: revision(), Changes: []WorkshopChange{
			{Kind: "move", At: at.Add(-2 * time.Hour), Target: WorkshopRef{Kind: "part", ID: part}, Data: data},
		}}
	}
	if _, err := db.PreviewWorkshop(ctx, owner, move(otherGear)); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("foreign mount: %v", err)
	}
	req = move(gear)
	preview, err = db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.MountImpact.After.Effective) != 1 || preview.MountImpact.After.Effective[0].GearID != gear || len(preview.MountImpact.Before.Direct) != 0 || len(preview.MountImpact.After.Direct) != 1 {
		t.Fatalf("missing intervals: %+v", preview.MountImpact)
	}
	if len(preview.Impact) == 0 {
		t.Fatal("no impact for backdated mount")
	}
	req.Digest = preview.Digest
	second := req
	second.RequestID = uuid.NewString()
	second.Digest = ""
	otherPreview, err := db.PreviewWorkshop(ctx, owner, second)
	if err != nil {
		t.Fatal(err)
	}
	second.Digest = otherPreview.Digest
	result, err := db.CommitWorkshop(ctx, owner, req)
	if err != nil || result.Revision != revision() {
		t.Fatalf("save mount: %v %+v", err, result)
	}
	assertLocation := func(location, status string, meters float64) {
		t.Helper()
		var gotID, gotStatus string
		var distance float64
		err := db.Pool.QueryRow(ctx, `SELECT coalesce(gear_id::text,''), status, total_distance_m FROM gear_components WHERE user_id=$1 AND id=$2`, owner, part).Scan(&gotID, &gotStatus, &distance)
		if err != nil || gotID != location || gotStatus != status || distance != meters {
			t.Fatalf("projected mount %q %q %v: %v", gotID, gotStatus, distance, err)
		}
	}
	assertLocation(gear, "active", 14000)
	if _, err := db.CommitWorkshop(ctx, owner, second); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("stale second tab: %v", err)
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM workshop_operations WHERE user_id=$1`, owner).Scan(&count); err != nil || count != 2 {
		t.Fatalf("operations %d: %v", count, err)
	}

	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET distance_m=18000 WHERE id=$1`, activity); err != nil {
		t.Fatal(err)
	}
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gear); err != nil {
		t.Fatal(err)
	}
	assertLocation(gear, "active", 18000)
	req = WorkshopRequest{RequestID: uuid.NewString(), Revision: revision(), Changes: []WorkshopChange{
		{Kind: "cancel", At: at, Target: WorkshopRef{Kind: "part", ID: part}, Supersedes: result.OperationIDs[0], Data: json.RawMessage(`{}`)},
	}}
	preview, err = db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, req); err != nil {
		t.Fatal(err)
	}
	assertLocation("", "stored", 0)
	for _, q := range []WorkshopQuery{{Gear: gear}, {Part: part}, {}} {
		q.Section = "audit"
		q.Limit = 1
		first, err := db.WorkshopView(ctx, owner, q)
		if err != nil || first.Counts.Audit != 2 || len(first.Audit) != 1 || first.Audit[0].Kind != "cancel" || first.NextCursor == "" {
			t.Fatalf("missing cancellation for %+v: %v %+v", q, err, first.Audit)
		}
		q.Cursor = first.NextCursor
		second, err := db.WorkshopView(ctx, owner, q)
		if err != nil || len(second.Audit) != 1 || second.Audit[0].ID != first.Audit[0].Supersedes || second.NextCursor != "" {
			t.Fatalf("missing original for %+v: %v %+v", q, err, second.Audit)
		}
	}

}

func TestWorkshopPreviewWithoutComponents(t *testing.T) {
	db := mapLayerTestDB(t)
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	ctx := t.Context()
	req := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC(), Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Digest = preview.Digest
	// A source edit outside the preview payload must also invalidate it.
	if _, err = db.Pool.Exec(ctx, `UPDATE gear SET notes='Change' WHERE user_id=$1 AND id=$2`, owner, gear); err != nil {
		t.Fatal(err)
	}
	if _, err = db.CommitWorkshop(ctx, owner, req); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("expected stale first preview, got %v", err)
	}
}

// Different changes confirmed at the same time are checked against the same
// revision: one is recorded, the others are reported as outdated.
func TestWorkshopConcurrentConfirmations(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	f.run(t, WorkshopTakeoverOptions{})
	requests := make([]WorkshopRequest, 4)
	for i := range requests {
		view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		requests[i] = WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{
			{Kind: "status", At: time.Now().UTC(), Target: WorkshopRef{Kind: "gear", ID: f.gear}, Data: json.RawMessage(`{"state":"stored"}`)},
		}}
		preview, err := db.PreviewWorkshop(ctx, f.owner, requests[i])
		if err != nil {
			t.Fatal(err)
		}
		requests[i].Digest = preview.Digest
	}
	errs := make([]error, len(requests))
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() { _, errs[i] = db.CommitWorkshop(ctx, f.owner, requests[i]) })
	}
	wg.Wait()
	saved := 0
	for _, err := range errs {
		switch {
		case err == nil:
			saved++
		case !errors.Is(err, ErrWorkshopStale) && !errors.Is(err, ErrWorkshopBusy):
			t.Errorf("concurrent change: %v", err)
		}
	}
	if saved != 1 || f.operations(t) != 2 {
		t.Fatalf("saved %d changes, %d operations: %v", saved, f.operations(t), errs)
	}
}

// Overlapping writers always hold the equipment when an import asks for it.
// The import waits for its turn and then reads what they left.
func TestWorkshopImportWaitsForEquipmentWriters(t *testing.T) {
	ctx := t.Context()
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	f.run(t, WorkshopTakeoverOptions{})
	stop := make(chan struct{})
	var writers sync.WaitGroup
	for range 3 {
		writers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `UPDATE gear SET total_distance_m=total_distance_m+1 WHERE id=$1`, f.gear)
					if err == nil {
						_, err = tx.Exec(ctx, `SELECT pg_sleep(0.02)`)
					}
					return err
				}); err != nil {
					t.Errorf("activity processing: %v", err)
					return
				}
			}
		})
	}
	for i := range 3 {
		if _, err := db.CreateGear(WithWorkshopSource(ctx, WorkshopSourceImport), f.owner, &model.GearCreate{Name: fmt.Sprintf("Bike %d", i), Type: "bike"}); err != nil {
			t.Errorf("import equipment %d: %v", i, err)
		}
	}
	close(stop)
	writers.Wait()
	if n := f.operations(t); n != 4 {
		t.Errorf("%d operations, want the takeover and 3 imported items", n)
	}
}

// Activity processing keeps updating the totals and raising the revision
// while an import records equipment. Neither side may fail.
func TestWorkshopImportDuringActivityProcessing(t *testing.T) {
	ctx := t.Context()
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	f.run(t, WorkshopTakeoverOptions{})
	importing := WithWorkshopSource(ctx, WorkshopSourceImport)
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			case <-time.After(2 * time.Millisecond):
			}
			if _, err := db.Pool.Exec(ctx, `UPDATE gear SET total_distance_m=total_distance_m+1 WHERE id=$1`, f.gear); err != nil {
				done <- err
				return
			}
		}
	}()
	for i := range 5 {
		name := fmt.Sprintf("Chain %d", i)
		if _, err := db.ImportParts(importing, f.owner, f.gear, []ImportedEquipment{{Source: []string{"export", name}, Name: name, Type: "bike.chain", KnownType: true}}); err != nil {
			t.Errorf("import part %d: %v", i, err)
		}
		if _, err := db.CreateGear(importing, f.owner, &model.GearCreate{Name: fmt.Sprintf("Bike %d", i), Type: "bike"}); err != nil {
			t.Errorf("import equipment %d: %v", i, err)
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Errorf("activity processing: %v", err)
	}
	if n := f.operations(t); n != 11 {
		t.Errorf("%d operations, want the takeover and 10 imported items", n)
	}
}

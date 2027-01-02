package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func workshopWriterFixture(t *testing.T) (*DB, context.Context, string) {
	t.Helper()
	owner := insertTestUser(t, &DB{Pool: testdb.Open(t)})
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), owner)
	if result, err := db.RunWorkshopTakeover(ctx, owner, WorkshopTakeoverOptions{}); err != nil || result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("activate: %+v %v", result, err)
	}
	return db, ctx, owner
}

func TestWorkshopWriterTakeoverDoesNotWait(t *testing.T) {
	db := strictDB(t)
	owner := insertTestUser(t, &DB{Pool: testdb.Open(t)})
	ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), owner), 10*time.Second)
	defer cancel()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if w, err := db.WorkshopWriterTx(ctx, tx, owner); err != nil || w != nil {
		t.Fatalf("legacy writer: %v %v", w, err)
	}
	peer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Rollback(t.Context())
	if err := RequireLegacyWorkshopTx(ctx, peer, owner); err != nil {
		t.Fatal(err)
	}
	result, err := db.RunWorkshopTakeover(ctx, owner, WorkshopTakeoverOptions{})
	if err != nil || result.Skipped != WorkshopTakeoverBusy {
		t.Fatalf("contended: %+v %v", result, err)
	}
}

func TestWorkshopWriterPreviewReceipt(t *testing.T) {
	db, ctx, owner := workshopWriterFixture(t)
	changes, err := gearCreateChanges(&model.GearCreate{Name: "Road", Type: "bike.road"}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	r := WorkshopRequest{RequestID: uuid.NewString(), Changes: changes}
	if err := db.Pool.QueryRow(ctx, "SELECT revision::text FROM workshop_accounts WHERE user_id=$1", owner).Scan(&r.Revision); err != nil {
		t.Fatal(err)
	}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	first, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	again, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil || len(first.OperationIDs) != 1 || first.OperationIDs[0] != again.OperationIDs[0] {
		t.Fatalf("receipt: %+v %v", again, err)
	}
	r.Digest = "changed"
	if _, err := db.CommitWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopStale) {
		t.Fatal(err)
	}
}

func TestWorkshopWriterDerivedCallbacks(t *testing.T) {
	db, ctx, owner := workshopWriterFixture(t)
	// An import can write a proposal in prepare without adding any history.
	var prepared int
	c := workshopCommit{
		prepare: func(ctx context.Context, tx pgx.Tx) error {
			prepared++
			_, err := tx.Exec(ctx, "UPDATE workshop_accounts SET zone='Europe/Berlin' WHERE user_id=$1", owner)
			return err
		},
		derive: func(context.Context, pgx.Tx, *workshopSnapshot) ([]WorkshopChange, error) { return nil, nil },
		record: func(context.Context, pgx.Tx, WorkshopPreview, string) error { return errors.New("unexpected record") },
	}
	if _, err := db.commitWorkshopCompatWith(ctx, owner, nil, c); err != nil {
		t.Fatal(err)
	}
	var zone string
	if err := db.Pool.QueryRow(ctx, "SELECT zone FROM workshop_accounts WHERE user_id=$1", owner).Scan(&zone); err != nil || zone != "Europe/Berlin" {
		t.Fatal(zone, err)
	}
	// A failed post-write link rolls back the journal as well. A retry
	// re-runs preparation, and replay after success runs neither callback.
	prepared = 0
	c.derive = nil
	c.record = func(context.Context, pgx.Tx, WorkshopPreview, string) error {
		if prepared == 1 {
			return &pgconn.PgError{Code: "40001"}
		}
		return nil
	}
	changes, err := gearCreateChanges(&model.GearCreate{Name: "Road", Type: "bike.road"}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := db.commitWorkshopCompatWith(WithWorkshopRequest(ctx, "import"), owner, changes, c); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM gear WHERE user_id=$1", owner).Scan(&count); err != nil || count != 1 || prepared != 2 {
		t.Fatal(count, prepared, err)
	}
}

func TestWorkshopWriterChatRollback(t *testing.T) {
	db, ctx, owner := workshopWriterFixture(t)
	gear, err := db.CreateGear(ctx, owner, &model.GearCreate{Name: "Road", Type: "bike.road"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginAuditSlot(ctx, owner, uuid.NewString(), "chat", true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	name := "Tour"
	err = db.Accounts.InAgent(ctx, tx, func(call context.Context) error {
		_, err := db.ApplyGearMetadataPatchAssistant(WithWorkshopRequest(call, "chat"), tx, owner, gear.ID, GearMetadataPatch{Name: &name})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := db.GetGear(ctx, gear.ID)
	if err != nil || after.Name != gear.Name {
		t.Fatalf("rolled back: %+v %v", after, err)
	}
}

// An activity insert takes the user row before its deferred revision
// trigger. Force a late conflicting lock in the account part of the write
// after returning from the agent role. Only the workshop may have to retry.
func TestWorkshopWriterActivityImport(t *testing.T) {
	db, ctx, owner := workshopWriterFixture(t)
	seed := &DB{Pool: testdb.Open(t)}
	imp, err := seed.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer imp.Rollback(ctx)
	if _, err = imp.Exec(ctx, "INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'cycling',now())", uuid.NewString(), owner); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginAuditSlot(ctx, owner, uuid.NewString(), OperationCallPrefix+strings.Repeat("a", 64), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	err = db.Accounts.InAgent(ctx, tx, func(call context.Context) error {
		w, err := db.WorkshopWriterTx(call, tx, owner)
		if err != nil {
			return err
		}
		_, err = w.CreateGear(call, &model.GearCreate{Name: "Road", Type: "bike.road"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var projection, timeout string
	if err := tx.QueryRow(ctx, "SELECT current_setting('skadia.workshop_projection_owner',true),current_setting('lock_timeout')").Scan(&projection, &timeout); err != nil || projection != "" || timeout != "500ms" {
		t.Fatalf("after returning to account: %q %q %v", projection, timeout, err)
	}
	done := make(chan error, 1)
	go func() { done <- imp.Commit(ctx) }()
	waitForBlockedBackend(t, seed, tx.Conn().PgConn().PID())
	_, err = tx.Exec(ctx, "SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE", owner)
	_ = tx.Rollback(ctx)
	if importErr := <-done; importErr != nil {
		t.Fatalf("activity import: %v", importErr)
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
		t.Fatalf("expected a bounded lock wait, got %v", err)
	}
	if _, err := db.CreateGear(ctx, owner, &model.GearCreate{Name: "Road", Type: "bike.road"}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkshopWriterAccountLockIsBounded(t *testing.T) {
	db, ctx, owner := workshopWriterFixture(t)
	blocker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err := blocker.Exec(ctx, "SELECT FROM workshop_accounts WHERE user_id=$1 FOR NO KEY UPDATE", owner); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err = db.WithUserTx(ctx, owner, func(tx pgx.Tx) error {
		return db.Accounts.InAgent(ctx, tx, func(call context.Context) error {
			w, err := db.WorkshopWriterTx(call, tx, owner)
			if err != nil {
				return err
			}
			_, err = w.CreateGear(call, &model.GearCreate{Name: "Road", Type: "bike.road"})
			return err
		})
	})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
		t.Fatalf("expected a bounded lock wait, got %v", err)
	}
}

func TestWorkshopWriterStandaloneWaitsForAccount(t *testing.T) {
	db, ctx, owner := workshopWriterFixture(t)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	blocker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err := blocker.Exec(ctx, "SELECT FROM workshop_accounts WHERE user_id=$1 FOR NO KEY UPDATE", owner); err != nil {
		t.Fatal(err)
	}
	// Exercise a single attempt so an early timeout cannot hide behind retries.
	err = db.WithUserTx(ctx, owner, func(tx pgx.Tx) error {
		released := make(chan error, 1)
		releasing := make(chan struct{})
		time.AfterFunc(time.Second, func() {
			close(releasing)
			released <- blocker.Rollback(ctx)
		})
		err := (workshopCommit{holdRevision: true}).prepareWorkshop(ctx, tx, owner)
		select {
		case <-releasing:
		default:
			t.Error("standalone writer returned while the account was still locked")
		}
		if releaseErr := <-released; releaseErr != nil {
			return releaseErr
		}
		return err
	})
	if err != nil {
		t.Fatalf("standalone writer: %v", err)
	}
}

// Shift the database clock only for this transaction.
type aheadWorkshopClock struct{ pgx.Tx }

func (tx aheadWorkshopClock) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == "SELECT clock_timestamp()" {
		sql += " + interval '1 hour'"
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func TestWorkshopWriterUsesSubmissionClock(t *testing.T) {
	db, ctx, owner := workshopWriterFixture(t)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := db.WithUserTx(ctx, owner, func(tx pgx.Tx) error {
		clock := aheadWorkshopClock{tx}
		var submitted time.Time
		if err := clock.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&submitted); err != nil {
			return err
		}
		var preview WorkshopDecision
		review := WorkshopReview{Submitted: submitted, Preflight: true, Allow: func(d WorkshopDecision) (bool, error) { preview = d; return false, nil }}
		w, err := db.ReviewWorkshopTx(ctx, clock, owner, review)
		if err != nil {
			return err
		}
		_, err = w.CreateGear(ctx, &model.GearCreate{Name: "Road", Type: "bike.road"})
		if !errors.Is(err, ErrWorkshopPreviewOnly) || len(preview.Changes) != 1 || !preview.Changes[0].At.Equal(submitted) {
			t.Errorf("submission %v: %+v %v", submitted, preview, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

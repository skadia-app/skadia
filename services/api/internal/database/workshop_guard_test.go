package database

import (
	"bytes"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopGuardHistory(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	gear, spare := insertGearForUsageTest(t, db, owner, "Tour"), insertGearForUsageTest(t, db, owner, "Reserve")
	otherGear := insertGearForUsageTest(t, db, other, "Road")
	part := insertComponentForUsageTest(t, db, gear, "Chain")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	group, err := db.CreateChainRotation(ctx, owner, gear, &ChainRotationGroupCreate{Name: "Rotation", ComponentIDs: []string{part}})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO gear_service_events(component_id) VALUES ($1)`, part)
	exec(`INSERT INTO gear_service_intervals(component_id,name,interval_type,metric_key,interval_value) VALUES ($1,'Clean','distance_m','distance_m',100)`, part)
	exec(`INSERT INTO component_assignments(component_id,gear_id) VALUES ($1,$2)`, part, gear)
	exec(`UPDATE workshop_accounts SET taken_over_at=now() WHERE user_id=$1`, owner)
	exec(`UPDATE gear_components SET total_distance_m=10 WHERE id=$1`, part)
	exec(`UPDATE component_assignments SET distance_m=10 WHERE component_id=$1`, part)
	exec(`UPDATE chain_rotation_members SET total_distance_m=10 WHERE component_id=$1`, part)
	if err := db.UpdateGearStatus(ctx, otherGear, other, "stored"); err != nil {
		t.Fatal(err)
	}
	conflict := func(err error) {
		t.Helper()
		if !IsWorkshopPreviewRequired(err) {
			t.Fatalf("want workshop conflict, got %v", err)
		}
	}
	_, err = db.Pool.Exec(ctx, `UPDATE gear SET status='stored' WHERE id=$1`, gear)
	conflict(err)
	_, err = db.Pool.Exec(ctx, `UPDATE gear_components SET gear_id=$2 WHERE id=$1`, part, spare)
	conflict(err)
	_, err = db.Pool.Exec(ctx, `DELETE FROM chain_rotation_groups WHERE id=$1`, group.ID)
	conflict(err)
	for _, sql := range []string{
		`UPDATE gear_components SET slot_key='rear' WHERE id=$1`,
		`UPDATE gear_components SET purchase_price=3 WHERE id=$1`,
		`UPDATE gear_components SET type_key='other' WHERE id=$1`,
		`UPDATE gear_components SET notes='Clean' WHERE id=$1`,
		`UPDATE gear_components SET serial_number='S-1' WHERE id=$1`,
		`UPDATE gear SET name='Other' WHERE id=(SELECT gear_id FROM gear_components WHERE id=$1)`,
		`DELETE FROM gear_service_events WHERE component_id=$1`,
		`UPDATE gear_service_intervals SET interval_value=200 WHERE component_id=$1`,
		`INSERT INTO gear_service_events(component_id) VALUES ($1)`,
		`DELETE FROM component_assignments WHERE component_id=$1`,
		`UPDATE chain_rotation_members SET is_active=NOT is_active WHERE component_id=$1`,
		`DELETE FROM gear_components WHERE id=$1`,
		`DELETE FROM gear WHERE id=(SELECT gear_id FROM gear_components WHERE id=$1)`,
	} {
		_, err := db.Pool.Exec(ctx, sql, part)
		conflict(err)
	}
	var proposal string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope,review_status) VALUES ($1,'Proposal','bike','bike','pending_review') RETURNING id`, owner).Scan(&proposal); err != nil {
		t.Fatal(err)
	}
	_, err = db.Pool.Exec(ctx, `UPDATE gear SET review_status='confirmed' WHERE id=$1`, proposal)
	conflict(err)
	if _, err := db.DeleteGear(ctx, owner, proposal); err != nil {
		t.Fatal(err)
	}
	setup, err := db.CreateBikeSetup(ctx, gear, &model.BikeSetupCreate{Name: "Tour", CaptureComponents: true})
	if err != nil || !bytes.Contains(setup.ComponentSnapshot, []byte(part)) {
		t.Fatalf("capture setup: %+v %v", setup, err)
	}
	if err := db.WithUserTx(ctx, owner, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('skadia.workshop_projection_owner',$1,true)`, owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE gear_components SET gear_id=NULL WHERE id=$1`, part)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	active, err := db.ActivateBikeSetup(ctx, setup.ID)
	if err != nil || !bytes.Equal(active.ComponentSnapshot, setup.ComponentSnapshot) {
		t.Fatalf("activation changed saved setup: %+v %v", active, err)
	}
	_, err = db.Pool.Exec(ctx, `UPDATE gear_components SET status='retired' WHERE id=$1`, part)
	conflict(err)
	exec(`DELETE FROM users WHERE id=$1`, owner)
}

func (f takeoverFixture) suggestGearWithPart(t *testing.T) (gear, part string) {
	t.Helper()
	gear, part = uuid.NewString(), uuid.NewString()
	f.exec(t, `INSERT INTO gear(id,user_id,name,type,scope,review_status) VALUES($1,$2,'Found','bike','bike','pending_review')`, gear, f.owner)
	f.exec(t, `INSERT INTO gear_components(id,user_id,gear_id,name,type,status,review_status) VALUES($1,$2,$3,'Chain','bike.chain','stored','pending_review')`, part, f.owner, gear)
	return gear, part
}

// Rejecting suggested gear also releases the parts suggested for it.
func TestWorkshopGuardRejectsProposedGearWithParts(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	gear, part := f.suggestGearWithPart(t)
	if _, err := db.DeleteGear(t.Context(), f.owner, gear); err != nil {
		t.Fatalf("reject the gear: %v", err)
	}
	var left int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM gear WHERE id=$1`, gear).Scan(&left); err != nil || left != 0 {
		t.Fatalf("suggested gear kept: %d %v", left, err)
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE gear_components SET review_status='confirmed' WHERE id=$1`, part); !IsWorkshopPreviewRequired(err) {
		t.Fatalf("a suggestion was confirmed past the journal: %v", err)
	}
}

// A suggestion is no part of the inventory yet; its details can change.
func TestWorkshopGuardChangesProposals(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	gear, part := f.suggestGearWithPart(t)
	if g, err := db.UpdateGear(t.Context(), gear, &model.GearUpdate{Type: new("bike.mtb")}); err != nil || g.Type != "bike.mtb" {
		t.Fatalf("change a suggestion: %+v %v", g, err)
	}
	if c, err := db.UpdateComponent(t.Context(), part, new("Race chain"), new("bike.cassette"), nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil || c.Name != "Race chain" {
		t.Fatalf("change a suggested part: %+v %v", c, err)
	}
	if n := f.operations(t); n != 1 {
		t.Fatalf("suggestions made %d journal entries", n-1)
	}
}

func TestWorkshopGuardConcurrentTakeover(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Road")
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('workshop:' || $1::text,0))`, owner); err != nil {
		t.Fatal(err)
	}
	// The account has not switched: the writer only has to retry.
	if err := db.UpdateGearStatus(ctx, gear, owner, "stored"); !IsWorkshopBusy(err) || IsWorkshopPreviewRequired(err) {
		t.Fatalf("concurrent change: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateGearStatus(ctx, gear, owner, "stored"); err != nil {
		t.Fatal(err)
	}
}

func TestWorkshopPreviewOnReadOnlyAccount(t *testing.T) {
	setup := mapLayerTestDB(t)
	owner := insertTestUser(t, setup)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), owner)
	reader := dbaccount.AsReadOnly(ctx)
	plan := func(pgx.Tx, *workshopSnapshot) error { return nil }
	if _, err := setup.Pool.Exec(t.Context(), "DELETE FROM workshop_accounts WHERE user_id=$1", owner); err != nil {
		t.Fatal(err)
	}
	if err := db.withWorkshopPreview(reader, owner, plan); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing account: %v", err)
	}
	if err := db.withWorkshopPreview(ctx, owner, plan); err != nil {
		t.Fatal(err)
	}
	if err := db.withWorkshopPreview(reader, owner, plan); err != nil {
		t.Fatalf("existing account: %v", err)
	}
}

// A transaction of the assistant publishes a time zone and leaves the
// revision to the database. A history with another takeover time is not
// the assistant's to publish.
func TestAgentAdvancesWorkshopAccount(t *testing.T) {
	setup, owner := activitiesParentTestDB(t)
	ctx := t.Context()
	at := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	if _, err := setup.Pool.Exec(ctx, `INSERT INTO workshop_accounts (user_id, taken_over_at, zone) VALUES ($1, $2, 'UTC')
        ON CONFLICT (user_id) DO UPDATE SET taken_over_at=EXCLUDED.taken_over_at, zone=EXCLUDED.zone`, owner, at); err != nil {
		t.Fatal(err)
	}
	stored := func() (revision, zone string) {
		t.Helper()
		if err := setup.Pool.QueryRow(ctx, `SELECT revision::text, zone FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&revision, &zone); err != nil {
			t.Fatal(err)
		}
		return revision, zone
	}
	start, _ := stored()
	advance := func(mode dbaccount.Mode, agent bool, p workshop.Projection) (revision string, err error) {
		t.Helper()
		pool, _ := strict.OpenProbe(t, mode, nil)
		scope := dbaccount.As(ctx, owner)
		if agent {
			scope = dbaccount.AsAgent(scope)
		}
		err = pgx.BeginFunc(scope, pool, func(tx pgx.Tx) (err error) {
			revision, err = advanceWorkshopAccount(scope, tx, owner, p)
			return err
		})
		return revision, err
	}
	next := func(revision string) string {
		n, err := strconv.ParseInt(revision, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(n+1, 10)
	}
	taken := &workshop.Takeover{At: at}
	got, err := advance(dbaccount.Strict, true, workshop.Projection{Legacy: taken, Zone: "Europe/Zurich"})
	if revision, zone := stored(); err != nil || got != next(start) || revision != got || zone != "Europe/Zurich" {
		t.Fatalf("assistant: returned %q, stored %q in %q after %q: %v", got, revision, zone, start, err)
	}
	// The same zone again still marks a new history.
	if again, err := advance(dbaccount.Strict, true, workshop.Projection{Legacy: taken}); err != nil || again != next(got) {
		t.Fatalf("assistant, no zone: %q after %q: %v", again, got, err)
	}
	start, _ = stored()
	for name, p := range map[string]workshop.Projection{
		"no takeover":    {Zone: "UTC"},
		"other takeover": {Legacy: &workshop.Takeover{At: at.Add(time.Hour)}, Zone: "UTC"},
	} {
		if _, err := advance(dbaccount.Strict, true, p); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("assistant, %s: %v", name, err)
		}
	}
	if revision, zone := stored(); revision != start || zone != "Europe/Zurich" {
		t.Fatalf("a refused history changed the account: %q in %q", revision, zone)
	}
	// Every other writer keeps the statement that sets all three fields.
	for _, mode := range []dbaccount.Mode{dbaccount.Off, dbaccount.Strict} {
		got, err := advance(mode, mode == dbaccount.Off, workshop.Projection{Legacy: taken, Zone: "UTC"})
		if revision, _ := stored(); err != nil || got != next(start) || revision != got {
			t.Fatalf("mode %d: returned %q, stored %q after %q: %v", mode, got, revision, start, err)
		}
		start = got
	}
}

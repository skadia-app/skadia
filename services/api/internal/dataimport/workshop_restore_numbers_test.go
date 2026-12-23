package dataimport

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func restoredPartNumbers(t *testing.T, pool *pgxpool.Pool, owner string) map[string]int64 {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT name, part_number FROM gear_components WHERE user_id=$1`, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	numbers := map[string]int64{}
	for rows.Next() {
		var name string
		var number int64
		if err := rows.Scan(&name, &number); err != nil {
			t.Fatal(err)
		}
		numbers[name] = number
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return numbers
}

func workshopAllocator(t *testing.T, pool *pgxpool.Pool, owner string) (int64, string) {
	t.Helper()
	var last int64
	var zone string
	if err := pool.QueryRow(t.Context(), `SELECT last_part_number, zone FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&last, &zone); err != nil {
		t.Fatal(err)
	}
	return last, zone
}

// Restoring into an account that already numbers its parts must neither
// collide with those numbers nor reuse the number of a deleted part.
func TestWorkshopRestoreNumberCollision(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	owner, source := createTestUser(t, pool), uuid.NewString()
	for _, name := range []string{"Local one", "Local two", "Local gone"} {
		if _, err := pool.Exec(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,$2,'chain','stored')`, owner, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM gear_components WHERE user_id=$1 AND name='Local gone'`, owner); err != nil {
		t.Fatal(err)
	}
	gear := uuid.NewString()
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{{"id": gear, "name": "Tour", "type": "bike", "user_id": source}},
		extraFiles: map[string][]byte{
			"data/workshop_accounts.json": mustMarshalJSON(t, []map[string]any{
				{"user_id": source, "last_part_number": 3, "zone": "Europe/Paris", "revision": 2},
			}),
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.NewString(), "user_id": source, "gear_id": gear, "type": "chain", "name": "Archive one", "part_number": 1},
				{"id": uuid.NewString(), "user_id": source, "gear_id": nil, "type": "chain", "name": "Archive two", "part_number": 2, "status": "stored"},
				{"id": uuid.NewString(), "user_id": source, "gear_id": gear, "type": "cassette", "name": "Archive three", "part_number": 3},
			}),
		},
	})
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
		if err != nil || result.EntitiesFailed != 0 {
			t.Fatalf("restore %d: %v %v", attempt, err, result.Errors)
		}
		if attempt == 1 && !slices.ContainsFunc(result.Warnings, func(w string) bool { return strings.Contains(w, "local component number") }) {
			t.Errorf("no renumbering warning: %v", result.Warnings)
		}
		numbers := restoredPartNumbers(t, pool, owner)
		if len(numbers) != 5 || numbers["Local one"] != 1 || numbers["Local two"] != 2 {
			t.Fatalf("restore %d changed local numbers: %v", attempt, numbers)
		}
		seen := map[int64]bool{1: true, 2: true}
		for _, name := range []string{"Archive one", "Archive two", "Archive three"} {
			if n := numbers[name]; n <= 3 || seen[n] {
				t.Fatalf("restore %d reused number %d for %s: %v", attempt, n, name, numbers)
			}
			seen[numbers[name]] = true
		}
		if last, zone := workshopAllocator(t, pool, owner); last != 6 || zone != "UTC" {
			t.Fatalf("restore %d allocator %d zone %s", attempt, last, zone)
		}
	}
}

// A restore interrupted after the equipment phase must converge with an
// uninterrupted restore on retry: the archive numbers are kept, because the
// destination had no numbered parts of its own.
func TestWorkshopRestoreInterruptedPhaseRestart(t *testing.T) {
	pool := testDB(t)
	owner, source, gear := createTestUser(t, pool), uuid.NewString(), uuid.NewString()
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{{"id": gear, "name": "Tour", "type": "bike", "user_id": source}},
		extraFiles: map[string][]byte{
			"data/workshop_accounts.json": mustMarshalJSON(t, []map[string]any{
				{"user_id": source, "last_part_number": 9, "zone": "Europe/Paris", "revision": 5},
			}),
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.NewString(), "user_id": source, "gear_id": gear, "type": "chain", "name": "Chain", "part_number": 3},
				{"id": uuid.NewString(), "user_id": source, "gear_id": nil, "type": "chain", "name": "Spare", "part_number": 7, "status": "stored"},
			}),
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner, OnProgress: func(e ProgressEvent) {
		// The components of this phase are written but not committed.
		if e.Phase == 4 && e.Table == "chain_rotation_groups" {
			cancel()
		}
	}})
	if err == nil {
		t.Fatal("interrupted restore succeeded")
	}
	var gears, parts int
	if err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM gear WHERE user_id=$1),(SELECT count(*) FROM gear_components WHERE user_id=$1)`, owner).Scan(&gears, &parts); err != nil || gears != 1 || parts != 0 {
		t.Fatalf("interrupted state: %d gear, %d parts: %v", gears, parts, err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
		if err != nil || result.EntitiesFailed != 0 {
			t.Fatalf("restart %d: %v %v", attempt, err, result.Errors)
		}
		if numbers := restoredPartNumbers(t, pool, owner); len(numbers) != 2 || numbers["Chain"] != 3 || numbers["Spare"] != 7 {
			t.Fatalf("restart %d renumbered parts: %v", attempt, numbers)
		}
		if last, zone := workshopAllocator(t, pool, owner); last != 9 || zone != "Europe/Paris" {
			t.Fatalf("restart %d allocator %d zone %s", attempt, last, zone)
		}
	}
}

// An archive from before the workshop has no workshop tables and no part
// owners or numbers. Its parts are numbered on restore, the account can be
// taken over afterwards and repeating the restore changes nothing.
func TestWorkshopRestoreArchiveWithoutWorkshop(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	owner, source := createTestUser(t, pool), uuid.NewString()
	gear, chain, cassette := uuid.NewString(), uuid.NewString(), uuid.NewString()
	installed := time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC)
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: 444,
		gear: []map[string]any{{"id": gear, "name": "Tour", "type": "bike", "scope": "bike", "user_id": source}},
		extraFiles: map[string][]byte{
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": chain, "gear_id": gear, "type": "chain", "name": "Chain", "status": "active", "installed_at": installed},
				{"id": cassette, "gear_id": gear, "type": "cassette", "name": "Cassette", "status": "active", "installed_at": installed},
			}),
			"data/component_assignments.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.NewString(), "component_id": chain, "gear_id": gear, "installed_at": installed},
				{"id": uuid.NewString(), "component_id": cassette, "gear_id": gear, "installed_at": installed},
			}),
			"data/gear_service_events.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.NewString(), "component_id": chain, "cost": 12.5},
			}),
		},
	})
	restore := func() {
		t.Helper()
		result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
		if err != nil || result.EntitiesFailed != 0 {
			t.Fatalf("restore: %v %v", err, result.Errors)
		}
	}
	assertInventory := func(operations int) {
		t.Helper()
		var parts, numbered, assignments, services, ops int
		err := pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT part_number) FILTER (WHERE part_number IN (1,2)),
 (SELECT count(*) FROM component_assignments a JOIN gear_components c ON c.id=a.component_id WHERE c.user_id=$1),
 (SELECT count(*) FROM gear_service_events s JOIN gear_components c ON c.id=s.component_id WHERE c.user_id=$1),
 (SELECT count(*) FROM workshop_operations WHERE user_id=$1)
 FROM gear_components WHERE user_id=$1 AND gear_id IS NOT NULL`, owner).Scan(&parts, &numbered, &assignments, &services, &ops)
		if err != nil || parts != 2 || numbered != 2 || assignments != 2 || services != 1 || ops != operations {
			t.Fatalf("inventory %d parts, %d numbered, %d assignments, %d services, %d operations: %v", parts, numbered, assignments, services, ops, err)
		}
		if last, _ := workshopAllocator(t, pool, owner); last != 2 {
			t.Fatalf("allocator %d", last)
		}
	}
	restore()
	assertInventory(0)

	db := &database.DB{Pool: pool}
	view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{})
	if err != nil || view.Activated {
		t.Fatalf("view before takeover %+v: %v", view, err)
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC().Truncate(time.Microsecond), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil || preview.Legacy == nil || preview.Legacy.Before.Parts != 2 {
		t.Fatalf("takeover preview %+v: %v", preview, err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}
	restore()
	assertInventory(1)
}

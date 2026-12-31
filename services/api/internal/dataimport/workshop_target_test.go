package dataimport

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// commitWorkshopChanges commits one workshop request for owner.
func commitWorkshopChanges(t *testing.T, pool *pgxpool.Pool, owner string, changes ...database.WorkshopChange) database.WorkshopResult {
	t.Helper()
	db := &database.DB{Pool: pool}
	view, err := db.WorkshopView(t.Context(), owner, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: changes}
	preview, err := db.PreviewWorkshop(t.Context(), owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(t.Context(), owner, r)
	if err != nil {
		t.Fatalf("%v %+v", err, preview.Issues)
	}
	return result
}

func takeoverChange(at time.Time) database.WorkshopChange {
	return database.WorkshopChange{Kind: "takeover", At: at.UTC().Truncate(time.Microsecond), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)}
}

// legacyWorkshopArchive is an archive from before the workshop history:
// one bike with a chain and a cassette.
func legacyWorkshopArchive(t *testing.T) string {
	t.Helper()
	source, gear := uuid.NewString(), uuid.NewString()
	installed := time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC)
	return buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: 444,
		gear: []map[string]any{{"id": gear, "name": "Tour", "type": "bike", "scope": "bike", "user_id": source}},
		extraFiles: map[string][]byte{
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.NewString(), "gear_id": gear, "type": "chain", "name": "Chain", "status": "active", "installed_at": installed},
				{"id": uuid.NewString(), "gear_id": gear, "type": "cassette", "name": "Cassette", "status": "active", "installed_at": installed},
			}),
		},
	})
}

type workshopTargetState struct {
	takenOver               bool
	operations, checks      int
	gear, parts, lastNumber int
	revision                int64
}

func readWorkshopTarget(t *testing.T, pool *pgxpool.Pool, owner string) workshopTargetState {
	t.Helper()
	var s workshopTargetState
	err := pool.QueryRow(t.Context(), `SELECT
 EXISTS(SELECT FROM workshop_accounts WHERE user_id=$1 AND taken_over_at IS NOT NULL),
 (SELECT count(*) FROM workshop_operations WHERE user_id=$1),
 (SELECT count(*) FROM workshop_takeover_checks WHERE user_id=$1),
 (SELECT count(*) FROM gear WHERE user_id=$1),
 (SELECT count(*) FROM gear_components WHERE user_id=$1),
 coalesce((SELECT last_part_number FROM workshop_accounts WHERE user_id=$1),0),
 coalesce((SELECT revision FROM workshop_accounts WHERE user_id=$1),-1)`, owner).Scan(
		&s.takenOver, &s.operations, &s.checks, &s.gear, &s.parts, &s.lastNumber, &s.revision)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// An account switches to the workshop history before it holds any data.
// A restore into it must behave as on a fresh account: the equipment of an
// older archive is restored and the account switches again afterwards.
func TestWorkshopRestoreResetsEmptyTakeover(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	owner := createTestUser(t, pool)
	if result, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || result.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("automatic switch of an empty account %+v: %v", result, err)
	}
	before := readWorkshopTarget(t, pool, owner)
	if !before.takenOver || before.operations != 1 || before.checks != 1 {
		t.Fatalf("before restore %+v", before)
	}
	result, err := newBoundEngine(t).RunImport(dbaccount.As(ctx, owner), ImportInput{Source: openZipSource(t, legacyWorkshopArchive(t)), TargetUserID: owner})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("restore: %v", result.Errors)
	}
	// The account row stays with a newer revision, so no earlier revision
	// becomes current again.
	if s := readWorkshopTarget(t, pool, owner); s.takenOver || s.operations != 0 || s.checks != 1 || s.gear != 1 || s.parts != 2 || s.lastNumber != 2 || s.revision <= before.revision {
		t.Fatalf("before %+v after restore %+v", before, s)
	}
	if result, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || result.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("switch after restore %+v: %v", result, err)
	}
	var parts int
	if err := pool.QueryRow(ctx, `SELECT jsonb_array_length(payload#>'{legacy,evidence,items}') FROM workshop_operations WHERE user_id=$1 AND kind='takeover'`, owner).Scan(&parts); err != nil || parts != 3 {
		t.Fatalf("takeover evidence %d items: %v", parts, err)
	}
}

// journalWorkshopArchive is an archive with a workshop journal: one bike
// with a chain, moved and set active in one request.
func journalWorkshopArchive(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	return journalWorkshopArchiveWithZone(t, pool, "Europe/Paris")
}

// journalWorkshopArchiveWithZone is journalWorkshopArchive with the given
// workshop time zone; an invalid zone fails that row of the restore.
func journalWorkshopArchiveWithZone(t *testing.T, pool *pgxpool.Pool, zone string) string {
	t.Helper()
	source := uuid.NewString()
	gear, part, request, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Now().UTC().Truncate(time.Microsecond)
	return buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{{"id": gear, "name": "Tour", "type": "bike", "user_id": source}},
		extraFiles: map[string][]byte{
			"data/workshop_accounts.json": mustMarshalJSON(t, []map[string]any{
				{"user_id": source, "last_part_number": 25, "zone": zone, "revision": 3},
			}),
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": part, "user_id": source, "gear_id": gear, "type": "chain", "name": "Chain", "part_number": 25},
			}),
			"data/workshop_requests.json": mustMarshalJSON(t, []map[string]any{
				{"id": request, "user_id": source, "recorded_at": at, "operation_count": 2},
			}),
			"data/workshop_operations.json": mustMarshalJSON(t, []map[string]any{
				{"id": first, "user_id": source, "sequence": 1, "request_id": request, "kind": "move", "target_kind": "part", "target_id": part, "version": 1, "source": "manual", "effective_at": at, "payload": map[string]any{"moves": []map[string]any{{"gearId": gear, "partId": part, "slot": "chain"}}}},
				{"id": second, "user_id": source, "sequence": 2, "request_id": request, "kind": "status", "target_kind": "gear", "target_id": gear, "version": 1, "source": "manual", "effective_at": at, "before_id": first, "payload": map[string]any{"state": "active"}},
			}),
		},
	})
}

// An archive with a workshop journal restores into an empty switch like
// into a fresh account instead of conflicting with the switch.
func TestWorkshopRestoreJournalIntoEmptyTakeover(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	owner := createTestUser(t, pool)
	commitWorkshopChanges(t, pool, owner, takeoverChange(time.Now()))
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, journalWorkshopArchive(t, pool)), TargetUserID: owner})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("restore: %v", result.Errors)
	}
	if s := readWorkshopTarget(t, pool, owner); s.takenOver || s.operations != 2 || s.gear != 1 || s.parts != 1 || s.lastNumber != 25 {
		t.Fatalf("after restore %+v", s)
	}
	if last, zone := workshopAllocator(t, pool, owner); last != 25 || zone != "Europe/Paris" {
		t.Fatalf("allocator %d zone %s", last, zone)
	}
}

// Numbers of parts deleted before an empty switch stay used: the reset
// keeps the account's allocator and advances its revision.
func TestWorkshopRestoreResetKeepsPartNumbers(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	owner := createTestUser(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Gone','chain','stored')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM gear_components WHERE user_id=$1`, owner); err != nil {
		t.Fatal(err)
	}
	commitWorkshopChanges(t, pool, owner, takeoverChange(time.Now()))
	before := readWorkshopTarget(t, pool, owner)
	result, err := newBoundEngine(t).RunImport(dbaccount.As(ctx, owner), ImportInput{Source: openZipSource(t, legacyWorkshopArchive(t)), TargetUserID: owner})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("restore: %v", result.Errors)
	}
	after := readWorkshopTarget(t, pool, owner)
	if after.takenOver || after.operations != 0 || after.parts != 2 || after.lastNumber != 3 || after.revision <= before.revision {
		t.Fatalf("before %+v after %+v", before, after)
	}
	if numbers := restoredPartNumbers(t, pool, owner); numbers["Chain"] == 1 || numbers["Cassette"] == 1 {
		t.Fatalf("reused a deleted part number: %v", numbers)
	}
}

// restoreNotices returns the reasons of the open restore notices of owner.
func restoreNotices(t *testing.T, pool *pgxpool.Pool, owner string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT reason FROM workshop_restore_notices WHERE user_id=$1 AND dismissed_at IS NULL ORDER BY reason`, owner)
	if err != nil {
		t.Fatal(err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return reasons
}

// An account that holds workshop history beyond an empty switch keeps it:
// an archive without that history cannot add equipment to it. The restore
// completes without the archive's workshop records and the workshop review
// says why; restoring the same archive again reopens the same notice.
func TestWorkshopRestoreKeepsHistoryForLegacyArchive(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	for name, setup := range map[string]func(owner string){
		"switched with gear": func(owner string) {
			if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Local','bike','bike')`, owner); err != nil {
				t.Fatal(err)
			}
			commitWorkshopChanges(t, pool, owner, takeoverChange(time.Now()))
		},
		"part created after an empty switch": func(owner string) {
			at := time.Now().Add(-time.Hour)
			commitWorkshopChanges(t, pool, owner, takeoverChange(at))
			commitWorkshopChanges(t, pool, owner, database.WorkshopChange{Kind: "create", At: at.UTC().Add(time.Minute), Target: database.WorkshopRef{Kind: "part", LocalRef: "a"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Spare"}}`)})
		},
	} {
		t.Run(name, func(t *testing.T) {
			owner := createTestUser(t, pool)
			setup(owner)
			before := readWorkshopTarget(t, pool, owner)
			archive := legacyWorkshopArchive(t)
			for range 2 {
				result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
				if err != nil {
					t.Fatalf("restore: %v", err)
				}
				if result.EntitiesFailed != 0 || result.WorkshopNotice != database.WorkshopRestoreLegacyIntoHistory || result.EntitiesSkipped < 3 {
					t.Fatalf("restore %+v", result)
				}
				if after := readWorkshopTarget(t, pool, owner); after != before {
					t.Fatalf("before %+v after %+v", before, after)
				}
				if reasons := restoreNotices(t, pool, owner); !slices.Equal(reasons, []string{database.WorkshopRestoreLegacyIntoHistory}) {
					t.Fatalf("notices %v", reasons)
				}
			}
		})
	}
}

// A workshop journal enters an account only as its first history or as the
// same history again. A different history stays out: the restore completes
// without the archive's workshop records and the account keeps its own.
func TestWorkshopRestoreKeepsHistoryForDifferentJournal(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	restore := func(archive, owner string) *ImportResult {
		result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
		if err != nil {
			t.Fatalf("restore: %v", err)
		}
		return result
	}
	archive, same := journalWorkshopArchive(t, pool), createTestUser(t, pool)
	for range 2 {
		if result := restore(archive, same); result.WorkshopNotice != "" {
			t.Fatalf("restore of the same archive: %+v", result)
		}
		if s := readWorkshopTarget(t, pool, same); s.operations != 2 || s.gear != 1 || s.parts != 1 {
			t.Fatalf("after restore %+v", s)
		}
	}
	for name, setup := range map[string]func(owner string){
		"switched with gear": func(owner string) {
			if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Local','bike','bike')`, owner); err != nil {
				t.Fatal(err)
			}
			commitWorkshopChanges(t, pool, owner, takeoverChange(time.Now()))
		},
		"part created after an empty switch": func(owner string) {
			at := time.Now().Add(-time.Hour)
			commitWorkshopChanges(t, pool, owner, takeoverChange(at))
			commitWorkshopChanges(t, pool, owner, database.WorkshopChange{Kind: "create", At: at.UTC().Add(time.Minute), Target: database.WorkshopRef{Kind: "part", LocalRef: "a"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Spare"}}`)})
		},
		"another journal": func(owner string) {
			restore(journalWorkshopArchive(t, pool), owner)
		},
	} {
		t.Run(name, func(t *testing.T) {
			owner := createTestUser(t, pool)
			setup(owner)
			before := readWorkshopTarget(t, pool, owner)
			if result := restore(archive, owner); result.WorkshopNotice != database.WorkshopRestoreHistoryDiffers || result.EntitiesFailed != 0 {
				t.Fatalf("restore %+v", result)
			}
			if after := readWorkshopTarget(t, pool, owner); after != before {
				t.Fatalf("before %+v after %+v", before, after)
			}
			if reasons := restoreNotices(t, pool, owner); !slices.Equal(reasons, []string{database.WorkshopRestoreHistoryDiffers}) {
				t.Fatalf("notices %v", reasons)
			}
		})
	}
}

// An account that has not switched yet but holds its own equipment does
// not take an archive's workshop history: the history cannot include the
// account's own equipment. The account keeps its records, switches as
// usual afterwards, and the workshop review says why the archive's
// equipment is missing.
func TestWorkshopRestoreJournalIntoLegacyAccount(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	owner := createTestUser(t, pool)
	var gear string
	if err := pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Local','bike','bike') RETURNING id`, owner).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type,status,installed_at) VALUES($1,'Local chain','chain','active',now()-interval '30 days')`, gear); err != nil {
		t.Fatal(err)
	}
	before := readWorkshopTarget(t, pool, owner)
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, journalWorkshopArchive(t, pool)), TargetUserID: owner})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if result.WorkshopNotice != database.WorkshopRestoreOwnEquipment || result.EntitiesFailed != 0 {
		t.Fatalf("restore %+v", result)
	}
	if after := readWorkshopTarget(t, pool, owner); after.takenOver || after.operations != 0 || after.gear != before.gear || after.parts != before.parts {
		t.Fatalf("before %+v after %+v", before, after)
	}
	if out, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || out.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("switch after restore %+v: %v", out, err)
	}
	view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.RestoreNotices) != 1 || view.RestoreNotices[0].Reason != database.WorkshopRestoreOwnEquipment {
		t.Fatalf("notices %+v", view.RestoreNotices)
	}
	for _, item := range view.Items {
		if item.Today.State == "unknown" || item.Today.Source == "" {
			t.Fatalf("own record left without history: %+v", item)
		}
	}
}

// A journal that cannot be completed because a row of the archive failed
// leaves no partial history. The restored equipment stays and switches
// like an archive from before the workshop history; the review says why.
func TestWorkshopRestoreIncompleteJournalKeepsEquipment(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	owner := createTestUser(t, pool)
	archive := journalWorkshopArchiveWithZone(t, pool, "Local")
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if result.EntitiesFailed != 1 || result.WorkshopNotice != database.WorkshopRestoreIncomplete {
		t.Fatalf("restore %+v", result)
	}
	if s := readWorkshopTarget(t, pool, owner); s.takenOver || s.operations != 0 || s.gear != 1 || s.parts != 1 {
		t.Fatalf("after restore %+v", s)
	}
	if out, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || out.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("switch after restore %+v: %v", out, err)
	}
	if reasons := restoreNotices(t, pool, owner); !slices.Equal(reasons, []string{database.WorkshopRestoreIncomplete}) {
		t.Fatalf("notices %v", reasons)
	}
}

// A suggestion found in a document does not make the automatic switch of
// an otherwise empty account permanent: the restore resets it, applies the
// archive's journal and keeps the suggestion.
func TestWorkshopRestoreResetsTakeoverWithSuggestion(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	owner := createTestUser(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope,review_status) VALUES($1,'Found','bike','bike','pending_review')`, owner); err != nil {
		t.Fatal(err)
	}
	if out, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || out.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("automatic switch %+v: %v", out, err)
	}
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, journalWorkshopArchive(t, pool)), TargetUserID: owner})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if result.WorkshopNotice != "" || result.EntitiesFailed != 0 {
		t.Fatalf("restore %+v", result)
	}
	if s := readWorkshopTarget(t, pool, owner); s.operations != 2 || s.gear != 2 || s.parts != 1 {
		t.Fatalf("after restore %+v", s)
	}
}

// Equipment restored next to equipment of the same name and type stays
// separate; the restore points to the duplicate suggestions.
func TestWorkshopRestoreWarnsAboutSameNamedEquipment(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	owner := createTestUser(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'tour ','bike','bike')`, owner); err != nil {
		t.Fatal(err)
	}
	result, err := newBoundEngine(t).RunImport(dbaccount.As(ctx, owner), ImportInput{Source: openZipSource(t, legacyWorkshopArchive(t)), TargetUserID: owner})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if s := readWorkshopTarget(t, pool, owner); s.gear != 2 {
		t.Fatalf("after restore %+v", s)
	}
	if !slices.ContainsFunc(result.Warnings, func(w string) bool { return strings.HasPrefix(w, "1 restored equipment item(s) share name and type") }) {
		t.Fatalf("warnings %v", result.Warnings)
	}
}

// exportedWorkshopArchive builds an archive from the workshop records of a
// source account in the test database.
func exportedWorkshopArchive(t *testing.T, pool *pgxpool.Pool, source string) string {
	t.Helper()
	files := map[string][]byte{}
	for table, where := range map[string]string{
		"gear": "user_id=$1", "gear_components": "user_id=$1", "workshop_accounts": "user_id=$1",
		"workshop_requests": "user_id=$1", "workshop_operations": "user_id=$1",
	} {
		var rows []byte
		if err := pool.QueryRow(t.Context(), `SELECT coalesce(json_agg(t),'[]') FROM `+table+` t WHERE `+where, source).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		files["data/"+table+".json"] = rows
	}
	return buildExportZip(t, zipBuildOpts{sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool), extraFiles: files})
}

// A restore that numbers parts locally shows those numbers in the restored
// takeover evidence, not the numbers of the source account.
func TestWorkshopRestoreTakeoverEvidenceNumbers(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	source := createTestUser(t, pool)
	var gear string
	if err := pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Tour','bike','bike') RETURNING id`, source).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type,status,installed_at) VALUES($1,'Chain','chain','active',now()-interval '10 days')`, gear); err != nil {
		t.Fatal(err)
	}
	if out, err := db.RunWorkshopTakeover(ctx, source, database.WorkshopTakeoverOptions{}); err != nil || out.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("source switch %+v: %v", out, err)
	}
	archive := exportedWorkshopArchive(t, pool, source)

	owner := createTestUser(t, pool)
	for range 3 {
		if _, err := pool.Exec(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Gone','chain','stored')`, owner); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM gear_components WHERE user_id=$1`, owner); err != nil {
		t.Fatal(err)
	}
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
	if err != nil || result.EntitiesFailed != 0 || result.WorkshopNotice != "" {
		t.Fatalf("restore %+v: %v", result, err)
	}
	var local, evidence int64
	if err := pool.QueryRow(ctx, `SELECT c.part_number, (i->>'number')::bigint
 FROM workshop_operations o, jsonb_array_elements(o.payload#>'{legacy,evidence,items}') i
 JOIN gear_components c ON c.id::text = i#>>'{target,id}'
 WHERE o.user_id=$1 AND o.kind='takeover' AND i#>>'{target,kind}'='part'`, owner).Scan(&local, &evidence); err != nil {
		t.Fatal(err)
	}
	if local != 4 || evidence != local {
		t.Fatalf("local number %d, evidence number %d", local, evidence)
	}
}

// Gear the account imported afresh is the archive's gear if the Garmin ID is
// the same, although the row IDs differ. An archive from before the switch then
// restores which activities used it and where the user removed it, before and
// after the switch. Equipment the account does not hold still stays out of its
// history, but no longer keeps the links of the gear it does hold away.
func TestWorkshopRestoreMatchesGarminGear(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	for name, tc := range map[string]struct {
		switched, extra bool
		notices         []string
	}{
		"before the switch":               {},
		"after the switch":                {switched: true},
		"after the switch, further items": {switched: true, extra: true, notices: []string{database.WorkshopRestoreLegacyIntoHistory}},
	} {
		t.Run(name, func(t *testing.T) {
			owner := createTestUser(t, pool)
			if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope,garmin_gear_id) VALUES($1,'Bike','bike.road','bike','item-1'),($1,'Shoes','shoes','shoes','item-2')`, owner); err != nil {
				t.Fatal(err)
			}
			if tc.switched {
				commitWorkshopChanges(t, pool, owner, takeoverChange(time.Now()))
			}
			source, bike, shoes, ride := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			start := time.Date(2026, 5, 2, 9, 0, 0, 0, time.UTC)
			gear := []map[string]any{
				{"id": bike, "user_id": source, "name": "Bike", "type": "bike", "scope": "bike", "status": "active", "garmin_gear_id": "item-1"},
				{"id": shoes, "user_id": source, "name": "Shoes", "type": "shoes", "scope": "shoes", "status": "active", "garmin_gear_id": "item-2"},
			}
			if tc.extra {
				gear = append(gear, map[string]any{"id": uuid.NewString(), "user_id": source, "name": "Spare", "type": "bike", "scope": "bike", "status": "active", "garmin_gear_id": "item-3"})
			}
			archive := buildExportZip(t, zipBuildOpts{
				sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool), gear: gear,
				columns: map[string][]string{
					"gear":                      {"id", "user_id", "name", "type", "scope", "status", "garmin_gear_id"},
					"activities":                {"id", "user_id", "title", "sport_type", "started_at", "ended_at", "distance_m", "visibility", "is_manual_entry"},
					"activity_gear_assignments": {"id", "user_id", "activity_id", "gear_id", "role_key", "source"},
					"activity_gear_removals":    {"activity_id", "gear_id", "removed_at"},
				},
				extraFiles: map[string][]byte{
					"data/activities.json": mustMarshalJSON(t, []map[string]any{{"id": ride, "user_id": source, "title": "Ride", "sport_type": "cycling",
						"started_at": start.Format(time.RFC3339), "ended_at": start.Add(time.Hour).Format(time.RFC3339), "distance_m": 21000, "visibility": "private", "is_manual_entry": false}}),
					"data/activity_gear_assignments.json": mustMarshalJSON(t, []map[string]any{{"id": uuid.NewString(), "user_id": source,
						"activity_id": ride, "gear_id": bike, "role_key": "primary", "source": "import"}}),
					"data/activity_gear_removals.json": mustMarshalJSON(t, []map[string]any{{"activity_id": ride, "gear_id": shoes, "removed_at": start.Format(time.RFC3339)}}),
				},
			})
			result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
			if err != nil || result.EntitiesFailed != 0 {
				t.Fatalf("restore %+v, %v", result, err)
			}
			if reasons := restoreNotices(t, pool, owner); !slices.Equal(reasons, tc.notices) {
				t.Errorf("notices %v, want %v", reasons, tc.notices)
			}
			var linked, removed string
			var count int
			var distance float64
			if err := pool.QueryRow(ctx, `SELECT
coalesce((SELECT string_agg(g.name||':'||s.role_key,',') FROM activity_gear_assignments s JOIN gear g ON g.id=s.gear_id WHERE s.user_id=$1),''),
coalesce((SELECT string_agg(g.name,',') FROM activity_gear_removals r JOIN gear g ON g.id=r.gear_id WHERE g.user_id=$1),''),
(SELECT count(*) FROM gear WHERE user_id=$1),
(SELECT total_distance_m FROM gear WHERE user_id=$1 AND garmin_gear_id='item-1')`, owner).Scan(&linked, &removed, &count, &distance); err != nil {
				t.Fatal(err)
			}
			if linked != "Bike:primary" || removed != "Shoes" || count != 2 || tc.switched && distance != 21000 {
				t.Errorf("linked %q, removed %q, %d items, %v m", linked, removed, count, distance)
			}
		})
	}
}

// An account that has not switched takes the history of an archive if its own
// gear is the archive's Garmin gear under other row IDs.
func TestWorkshopRestoreJournalMatchesGarminGear(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	const add = `INSERT INTO gear(user_id,name,type,scope,garmin_gear_id) VALUES($1,'Bike','bike.road','bike','item-1') RETURNING id::text`
	source, owner := createTestUser(t, pool), createTestUser(t, pool)
	var from, held string
	if err := pool.QueryRow(ctx, add, source).Scan(&from); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type,status,installed_at) VALUES($1,'Chain','bike.chain','active',now()-interval '30 days')`, from); err != nil {
		t.Fatal(err)
	}
	commitWorkshopChanges(t, pool, source, takeoverChange(time.Now()))
	archive := exportedWorkshopArchive(t, pool, source)
	if err := pool.QueryRow(ctx, add, owner).Scan(&held); err != nil {
		t.Fatal(err)
	}
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
	if err != nil || result.EntitiesFailed != 0 || result.WorkshopNotice != "" {
		t.Fatalf("restore %+v, %v", result, err)
	}
	if s := readWorkshopTarget(t, pool, owner); !s.takenOver || s.gear != 1 || s.parts != 1 || s.operations == 0 {
		t.Errorf("after restore %+v", s)
	}
	var on string
	if err := pool.QueryRow(ctx, `SELECT coalesce(gear_id::text,'') FROM gear_components WHERE user_id=$1`, owner).Scan(&on); err != nil || on != held {
		t.Errorf("chain on %q, want %q, %v", on, held, err)
	}
}

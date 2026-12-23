package dataimport

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestWorkshopRestoreJournal(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	owner, source := createTestUser(t, pool), uuid.NewString()
	gear, part, missing := uuid.NewString(), uuid.NewString(), uuid.NewString()
	request, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Now().UTC().Truncate(time.Microsecond)
	restore := func(parent string, amount int) error {
		archive := buildExportZip(t, zipBuildOpts{
			sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
			gear: []map[string]any{{"id": gear, "name": "Tour", "type": "bike", "user_id": source}},
			extraFiles: map[string][]byte{
				"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
					{"id": part, "user_id": source, "gear_id": gear, "type": "chain", "name": "Chain", "part_number": 25},
				}),
				"data/workshop_requests.json": mustMarshalJSON(t, []map[string]any{
					{"id": request, "user_id": source, "recorded_at": at, "operation_count": amount},
				}),
				"data/workshop_operations.json": mustMarshalJSON(t, []map[string]any{
					{"id": second, "user_id": source, "sequence": 2, "request_id": request, "kind": "status", "target_kind": "gear", "target_id": gear, "version": 1, "source": "manual", "effective_at": at, "extra_ns": 55, "before_id": first, "payload": map[string]any{"state": "active", "anchor": map[string]string{"activityId": missing, "boundary": "start"}}},
					{"id": first, "user_id": source, "sequence": 1, "request_id": request, "kind": "move", "target_kind": "part", "target_id": part, "version": 1, "source": "manual", "effective_at": at, "extra_ns": 55, "payload": map[string]any{"moves": []map[string]any{{"gearId": parent, "partId": part, "slot": "chain"}}, "reason": gear}},
				}),
			},
		})
		_, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
		return err
	}
	// A journal that does not fit stays out as a whole; the records restore.
	operations := func() (n int) {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM workshop_operations WHERE user_id=$1`, owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := restore(uuid.NewString(), 2); err == nil || operations() != 0 {
		t.Fatalf("unresolved mount accepted: %v", err)
	}
	if err := restore(gear, 3); err == nil || operations() != 0 {
		t.Fatalf("truncated journal accepted: %v", err)
	}
	// The records of those attempts came from this archive, so its
	// complete journal restores over them.
	if err := restore(gear, 2); err != nil {
		t.Fatal(err)
	}
	var count int
	err := pool.QueryRow(ctx, `SELECT count(*) FROM workshop_operations a JOIN workshop_operations b ON b.user_id=a.user_id AND b.before_id=a.id
 JOIN gear_components c ON c.user_id=a.user_id AND c.id=a.target_id JOIN gear g ON g.user_id=c.user_id AND g.id=c.gear_id
 WHERE a.user_id=$1 AND a.extra_ns=55 AND b.target_id=g.id AND a.payload->>'reason'=$2 AND b.payload#>>'{anchor,activityId}'<>$3
 AND a.payload#>>'{moves,0,gearId}'=g.id::text AND a.payload#>>'{moves,0,partId}'=c.id::text`, owner, gear, missing).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("restored operations %d: %v", count, err)
	}
}

func TestWorkshopRestoreRequiresConversionEvidence(t *testing.T) {
	pool := testDB(t)
	owner, source := createTestUser(t, pool), uuid.NewString()
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{{"id": uuid.NewString(), "name": "Spare", "type": "bike.chain", "scope": "bike", "review_status": "converted", "user_id": source}},
	})
	if _, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, archive), TargetUserID: owner}); err == nil {
		t.Fatal("accepted converted gear without history")
	}
	var count int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM gear WHERE user_id=$1", owner).Scan(&count); err != nil || count != 0 {
		t.Fatalf("left incomplete gear %d %v", count, err)
	}
}

func TestWorkshopRestoreGearMerge(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	owner, source := createTestUser(t, pool), createTestUser(t, pool)
	primary, duplicate := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope) VALUES
 ($1,$2,'Road','bike','bike'),($3,$2,'Road','bike','bike')`, primary, source, duplicate); err != nil {
		t.Fatal(err)
	}
	revision := "0"
	for _, change := range []database.WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC().Add(-time.Hour), Target: database.WorkshopRef{Kind: "account"}, Data: []byte(`{"zone":"UTC"}`)},
		{Kind: "merge", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "gear", ID: duplicate}, Data: mustMarshalJSON(t, map[string]string{"primaryId": primary})},
	} {
		req := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []database.WorkshopChange{change}}
		p, err := db.PreviewWorkshop(ctx, source, req)
		if err != nil {
			t.Fatal(err)
		}
		req.Digest = p.Digest
		result, err := db.CommitWorkshop(ctx, source, req)
		if err != nil {
			t.Fatal(err)
		}
		revision = result.Revision
	}
	var records []map[string]any
	var requests, ops []byte
	if err := pool.QueryRow(ctx, `SELECT
 (SELECT jsonb_agg(g) FROM gear g WHERE g.user_id=$1),
 (SELECT jsonb_agg(to_jsonb(r)-'body_hash'-'digest'-'result') FROM workshop_requests r WHERE r.user_id=$1),
 (SELECT jsonb_agg(o) FROM workshop_operations o WHERE o.user_id=$1)`, source).Scan(&records, &requests, &ops); err != nil {
		t.Fatal(err)
	}
	var origins []map[string]any
	for _, r := range records {
		if r["id"] == duplicate {
			origins = append(origins, r)
		}
	}
	incomplete := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool), gear: origins,
		extraFiles: map[string][]byte{"data/workshop_requests.json": requests, "data/workshop_operations.json": ops},
	})
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, incomplete), TargetUserID: owner}); err == nil {
		t.Fatal("missing merge target accepted")
	}
	assertRowCount(t, pool, "gear", owner, 0)
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool), gear: records,
		extraFiles: map[string][]byte{"data/workshop_requests.json": requests, "data/workshop_operations.json": ops},
	})
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner}); err != nil {
		t.Fatal(err)
	}
	var restored, alias string
	if err := pool.QueryRow(ctx, `SELECT id FROM gear WHERE user_id=$1 AND review_status='converted'`, owner).Scan(&alias); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM gear WHERE user_id=$1 AND review_status<>'converted'`, owner).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if target, err := db.MergedGearID(ctx, owner, alias); err != nil || target != restored || target == primary || alias == duplicate {
		t.Fatalf("restored link %q to %q: %v", alias, target, err)
	}
	assertRowCount(t, pool, "gear", owner, 2)
}

func TestWorkshopRestorePartMerge(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	owner, source := createTestUser(t, pool), createTestUser(t, pool)
	at := time.Now().UTC().Add(-time.Hour)
	revision := "0"
	var refs map[string]string
	for _, changes := range [][]database.WorkshopChange{
		{
			{Kind: "takeover", At: at, Target: database.WorkshopRef{Kind: "account"}, Data: []byte(`{"zone":"UTC"}`)},
			{Kind: "create", At: at, Order: 1, Target: database.WorkshopRef{Kind: "part", LocalRef: "a"}, Data: []byte(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
			{Kind: "create", At: at, Order: 2, Target: database.WorkshopRef{Kind: "part", LocalRef: "b"}, Data: []byte(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
		},
		nil,
	} {
		if changes == nil {
			changes = []database.WorkshopChange{{Kind: "merge", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "part", ID: refs["a"]}, Data: mustMarshalJSON(t, map[string]string{"primaryId": refs["b"]})}}
		}
		req := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: changes}
		p, err := db.PreviewWorkshop(ctx, source, req)
		if err != nil {
			t.Fatal(err)
		}
		req.Digest = p.Digest
		result, err := db.CommitWorkshop(ctx, source, req)
		if err != nil {
			t.Fatalf("%v %+v", err, p.Issues)
		}
		revision = result.Revision
		if refs == nil {
			refs = map[string]string{"a": result.References["a"].ID, "b": result.References["b"].ID}
		}
	}
	var parts []map[string]any
	var requests, ops []byte
	if err := pool.QueryRow(ctx, `SELECT
 (SELECT jsonb_agg(c) FROM gear_components c WHERE c.user_id=$1),
 (SELECT jsonb_agg(to_jsonb(r)-'body_hash'-'digest'-'result') FROM workshop_requests r WHERE r.user_id=$1),
 (SELECT jsonb_agg(o) FROM workshop_operations o WHERE o.user_id=$1)`, source).Scan(&parts, &requests, &ops); err != nil {
		t.Fatal(err)
	}
	archive := func(rows []map[string]any) string {
		data, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return buildExportZip(t, zipBuildOpts{sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
			extraFiles: map[string][]byte{"data/gear_components.json": data, "data/workshop_requests.json": requests, "data/workshop_operations.json": ops}})
	}
	var alias []map[string]any
	for _, row := range parts {
		if row["id"] == refs["a"] {
			alias = append(alias, row)
		}
	}
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive(alias)), TargetUserID: owner}); err == nil {
		t.Fatal("missing merge destination accepted")
	}
	assertRowCount(t, pool, "gear_components", owner, 0)
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive(parts)), TargetUserID: owner}); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_operations o
 JOIN gear_components a ON a.user_id=o.user_id AND a.id=o.target_id AND a.review_status='converted'
 JOIN gear_components b ON b.user_id=o.user_id AND b.id::text=o.payload#>>'{merge,primaryId}' AND b.review_status<>'converted'
 WHERE o.user_id=$1 AND o.kind='merge' AND o.target_kind='part' AND a.id<>$2::uuid AND b.id<>$3::uuid)`, owner, refs["a"], refs["b"]).Scan(&ok); err != nil || !ok {
		t.Fatalf("restored merge: %v", err)
	}
	assertRowCount(t, pool, "gear_components", owner, 2)
}

// A booking whose receipt is not in the archive (deleted in the source
// account) restores with a stable placeholder instead of dropping the
// account's whole journal.
func TestWorkshopRestoreMissingReceipt(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	owner, source := createTestUser(t, pool), uuid.NewString()
	gear, receipt, request, op := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Now().UTC().Truncate(time.Second)
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{{"id": gear, "name": "Tour", "type": "bike", "user_id": source}},
		extraFiles: map[string][]byte{
			"data/workshop_requests.json": mustMarshalJSON(t, []map[string]any{
				{"id": request, "user_id": source, "recorded_at": at, "operation_count": 1},
			}),
			"data/workshop_operations.json": mustMarshalJSON(t, []map[string]any{
				{"id": op, "user_id": source, "sequence": 1, "request_id": request, "kind": "cost", "target_kind": "gear", "target_id": gear, "version": 1, "source": "manual", "effective_at": at, "extra_ns": 0,
					"payload": map[string]any{"cost": map[string]any{"posting": map[string]any{"kind": "purchase", "state": "booked", "payerGearId": gear, "amount": "40", "currency": "EUR", "receiptIds": []string{receipt}}}}},
			}),
		},
	})
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	var ids []string
	if err := pool.QueryRow(ctx, `SELECT coalesce(array_agg(payload#>>'{cost,posting,receiptIds,0}'),'{}') FROM workshop_operations WHERE user_id=$1 AND kind='cost'`, owner).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != missingDocumentID(owner, receipt) || ids[0] == receipt {
		t.Fatalf("receipt reference %v", ids)
	}
	assertRowCount(t, pool, "gear_documents", owner, 0)
}

// A cut-off journal file is no lost database connection: the restore keeps
// the equipment and does not ask for another attempt.
func TestTruncatedJournalFileIsPermanent(t *testing.T) {
	path := writeZipFileForReaderTest(t, filepath.Join(t.TempDir(), "export.zip"), map[string][]byte{"data/workshop_operations.json": []byte(`[{"id":"a"`)})
	src, err := NewZipSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	archive, err := openWorkshopArchive(src, &Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := archive.operationsErr; err == nil || database.IsTransientDBError(err) {
		t.Fatalf("got %v", err)
	}
}

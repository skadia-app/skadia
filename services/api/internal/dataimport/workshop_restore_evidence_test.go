package dataimport

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// usedWorkshop is a switched account with two bikes, a chain and rides.
type usedWorkshop struct {
	pool                              *pgxpool.Pool
	db                                *database.DB
	owner, tour, race, chain, invoice string
}

// newUsedWorkshop builds the account and switches it. retiredAt, when set,
// retires the touring bike on that day before the switch; prepare adds more
// records before it.
func newUsedWorkshop(t *testing.T, pool *pgxpool.Pool, retiredAt time.Time, prepare ...func(w usedWorkshop)) usedWorkshop {
	t.Helper()
	w := usedWorkshop{pool: pool, db: &database.DB{Pool: pool}, owner: createTestUser(t, pool)}
	now := time.Now().UTC()
	w.scan(t, &w.tour, `INSERT INTO gear(user_id,name,type,scope,status) VALUES($1,'Tour','bike','bike','active') RETURNING id`, w.owner)
	w.scan(t, &w.race, `INSERT INTO gear(user_id,name,type,scope,status) VALUES($1,'Race','bike','bike','active') RETURNING id`, w.owner)
	w.scan(t, &w.chain, `INSERT INTO gear_components(gear_id,name,type,status,installed_at) VALUES($1,'Chain','chain','active',$2) RETURNING id`, w.tour, now.AddDate(0, 0, -60))
	w.scan(t, &w.invoice, `INSERT INTO gear_documents(user_id,gear_id,doc_type,title,original_filename,content_type,file_size_bytes) VALUES($1,$2,'invoice','Invoice','invoice.pdf','application/pdf',10) RETURNING id`, w.owner, w.tour)
	w.exec(t, `INSERT INTO bike_setups(gear_id,name,is_active) VALUES($1,'Summer',true)`, w.tour)
	w.ride(t, "Morning", w.tour, "")
	if !retiredAt.IsZero() {
		w.exec(t, `UPDATE gear SET status='retired',is_retired=true,retired_at=$2::date WHERE id=$1`, w.tour, retiredAt.Format(time.DateOnly))
	}
	for _, add := range prepare {
		add(w)
	}
	for _, id := range []string{w.tour, w.race} {
		if err := w.db.RefreshGearAndDependentUsageStatsOwnerVerified(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	w.switchOver(t, w.owner)
	return w
}

func (w usedWorkshop) switchOver(t *testing.T, owner string) {
	t.Helper()
	if out, err := w.db.RunWorkshopTakeover(t.Context(), owner, database.WorkshopTakeoverOptions{}); err != nil || out.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("switch %+v: %v", out, err)
	}
}

func (w usedWorkshop) scan(t *testing.T, dst any, sql string, args ...any) {
	t.Helper()
	if err := w.pool.QueryRow(t.Context(), sql, args...).Scan(dst); err != nil {
		t.Fatal(err)
	}
}

func (w usedWorkshop) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := w.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// ride records a ride five days ago with primary and, if set, a second bike.
func (w usedWorkshop) ride(t *testing.T, title, primary, second string) string {
	t.Helper()
	var id string
	w.scan(t, &id, `INSERT INTO activities(user_id,title,sport_type,started_at,distance_m,moving_time_s,elapsed_time_s,source)
 VALUES($1,$2,'cycling',$3,10000,1000,1100,'manual') RETURNING id`, w.owner, title, time.Now().UTC().AddDate(0, 0, -5))
	w.exec(t, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, w.owner, id, primary)
	if second != "" {
		w.exec(t, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'secondary','user')`, w.owner, id, second)
	}
	return id
}

// archive exports the account; edit may change the rows of a table.
func (w usedWorkshop) archive(t *testing.T, edit map[string]func(row map[string]any), extra map[string][]byte) string {
	t.Helper()
	files := map[string][]byte{}
	maps.Copy(files, extra)
	for table, sql := range map[string]string{
		"gear":                        `SELECT * FROM gear WHERE user_id=$1`,
		"gear_components":             `SELECT * FROM gear_components WHERE user_id=$1`,
		"component_assignments":       `SELECT a.* FROM component_assignments a JOIN gear_components c ON c.id=a.component_id WHERE c.user_id=$1`,
		"gear_documents":              `SELECT * FROM gear_documents WHERE user_id=$1`,
		"bike_setups":                 `SELECT s.* FROM bike_setups s JOIN gear g ON g.id=s.gear_id WHERE g.user_id=$1`,
		"activity_gear_assignments":   `SELECT * FROM activity_gear_assignments WHERE user_id=$1`,
		"activity_gear_removals":      `SELECT r.* FROM activity_gear_removals r JOIN gear g ON g.id=r.gear_id WHERE g.user_id=$1`,
		"workshop_assignment_reviews": `SELECT * FROM workshop_assignment_reviews WHERE user_id=$1`,
		"workshop_accounts":           `SELECT * FROM workshop_accounts WHERE user_id=$1`,
		"workshop_requests":           `SELECT user_id,id,recorded_at,operation_count FROM workshop_requests WHERE user_id=$1`,
		"workshop_operations":         `SELECT * FROM workshop_operations WHERE user_id=$1`,
		"workshop_takeover_checks":    `SELECT * FROM workshop_takeover_checks WHERE user_id=$1`,
		"activities":                  `SELECT id,user_id,title,sport_type,started_at,distance_m,moving_time_s,elapsed_time_s,source FROM activities WHERE user_id=$1`,
	} {
		var rows []map[string]any
		w.scan(t, &rows, `SELECT coalesce(jsonb_agg(to_jsonb(x)),'[]') FROM (`+sql+`) x`, w.owner)
		if edit[table] != nil {
			for _, row := range rows {
				edit[table](row)
			}
		}
		files["data/"+table+".json"] = mustMarshalJSON(t, rows)
	}
	return buildExportZip(t, zipBuildOpts{sourceUserID: w.owner, schemaMigration: currentSchemaMigration(t, w.pool), extraFiles: files})
}

// clear deletes the activities of owner, as before restoring them.
func (w usedWorkshop) clear(t *testing.T, owner string) {
	t.Helper()
	w.exec(t, `DELETE FROM activities WHERE user_id=$1`, owner)
}

func (w usedWorkshop) restore(t *testing.T, archive, owner string) *ImportResult {
	t.Helper()
	result, err := newEngine(w.pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("restore: %v", result.Errors)
	}
	return result
}

// uses lists the assignments of owner as "ride: gear role".
func (w usedWorkshop) uses(t *testing.T, owner string) []string {
	t.Helper()
	var uses []string
	w.scan(t, &uses, `SELECT coalesce(array_agg(a.title||': '||g.name||' '||r.role_key ORDER BY a.title,g.name,r.role_key),'{}')
 FROM activity_gear_assignments r JOIN activities a ON a.id=r.activity_id JOIN gear g ON g.id=r.gear_id WHERE r.user_id=$1`, owner)
	return uses
}

func (w usedWorkshop) commit(t *testing.T, kind, target string, data string) {
	t.Helper()
	commitWorkshopChanges(t, w.pool, w.owner, database.WorkshopChange{Kind: kind, At: time.Now().UTC().Truncate(time.Microsecond),
		Target: database.WorkshopRef{Kind: "gear", ID: target}, Data: json.RawMessage(data)})
}

// Another writer adds equipment while a restore is running. The archive's
// history does not know it, so it must not take over the account: the new
// equipment would have no state and refuse every later change.
func TestWorkshopRestoreWithEquipmentAddedMeanwhile(t *testing.T) {
	w := newUsedWorkshop(t, testDB(t), time.Time{})
	ctx := t.Context()
	owner := createTestUser(t, w.pool)
	var late string
	result, err := newEngine(w.pool).RunImport(ctx, ImportInput{Source: openZipSource(t, w.archive(t, nil, nil)), TargetUserID: owner, OnProgress: func(e ProgressEvent) {
		if e.Phase == 5 && late == "" {
			w.scan(t, &late, `INSERT INTO gear(user_id,name,type,scope,status) VALUES($1,'Late','bike','bike','active') RETURNING id`, owner)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if s := readWorkshopTarget(t, w.pool, owner); result.WorkshopNotice != database.WorkshopRestoreIncomplete || s.takenOver || s.operations != 0 || s.gear != 3 {
		t.Fatalf("notice %q, account %+v", result.WorkshopNotice, s)
	}
	if uses := w.uses(t, owner); !slices.Equal(uses, []string{"Morning: Tour primary"}) {
		t.Fatalf("uses %v", uses)
	}
	w.switchOver(t, owner)
	if err := w.db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, late); err != nil {
		t.Fatalf("refresh the added equipment: %v", err)
	}
	var ride string
	w.scan(t, &ride, `INSERT INTO activities(user_id,title,sport_type,started_at,distance_m,source) VALUES($1,'New','cycling',now(),1000,'manual') RETURNING id`, owner)
	if _, err := w.db.UpdateActivity(ctx, ride, owner, &model.ActivityUpdate{GearID: json.RawMessage(`"` + late + `"`)}); err != nil {
		t.Fatalf("assign the added equipment: %v", err)
	}
}

// A ride on equipment that was retired by then is a contradiction for the
// review. Restoring it again neither stops nor drops the assignment.
func TestWorkshopRestoreAgainKeepsContradictingAssignment(t *testing.T) {
	w := newUsedWorkshop(t, testDB(t), time.Now().UTC().AddDate(0, 0, -20))
	archive := w.archive(t, nil, nil)
	w.clear(t, w.owner)
	other := createTestUser(t, w.pool)
	w.restore(t, archive, other)
	w.clear(t, other)
	for _, owner := range []string{w.owner, other} {
		result := w.restore(t, archive, owner)
		if uses := w.uses(t, owner); !slices.Equal(uses, []string{"Morning: Tour primary"}) || result.WorkshopNotice != "" {
			t.Fatalf("same account %v: uses %v, notice %q", owner == w.owner, uses, result.WorkshopNotice)
		}
		view, err := w.db.WorkshopView(t.Context(), owner, database.WorkshopQuery{Section: "conflicts"})
		if err != nil || len(view.Conflicts) != 1 {
			t.Fatalf("contradictions %d: %v", len(view.Conflicts), err)
		}
	}
}

// The account's history went on after the export. It includes the archive's
// history, so nothing is missing and everything about its equipment returns.
func TestWorkshopRestoreEarlierExportOfSameHistory(t *testing.T) {
	w := newUsedWorkshop(t, testDB(t), time.Time{})
	archive := w.archive(t, nil, nil)
	w.commit(t, "status", w.tour, `{"state":"stored"}`)
	w.clear(t, w.owner)
	w.exec(t, `DELETE FROM gear_documents WHERE user_id=$1`, w.owner)
	w.exec(t, `DELETE FROM bike_setups WHERE gear_id=$1`, w.tour)
	result := w.restore(t, archive, w.owner)
	if result.WorkshopNotice != "" {
		t.Fatalf("notice %q", result.WorkshopNotice)
	}
	if uses := w.uses(t, w.owner); !slices.Equal(uses, []string{"Morning: Tour primary"}) {
		t.Fatalf("uses %v", uses)
	}
	var documents, setups, operations int
	var state string
	var distance float64
	if err := w.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM gear_documents WHERE gear_id=g.id),(SELECT count(*) FROM bike_setups WHERE gear_id=g.id),
 (SELECT count(*) FROM workshop_operations WHERE user_id=g.user_id),g.status,g.total_distance_m FROM gear g WHERE g.id=$1`, w.tour).Scan(&documents, &setups, &operations, &state, &distance); err != nil {
		t.Fatal(err)
	}
	if documents != 1 || setups != 1 || operations != 2 || state != "stored" || distance != 10000 {
		t.Fatalf("documents %d, setups %d, operations %d, state %s, distance %v", documents, setups, operations, state, distance)
	}
}

// The archive's history went on after the account's. The account keeps its
// history; rides and documents of equipment it holds return all the same,
// those of other equipment stay out and are counted.
func TestWorkshopRestoreDifferentHistoryKeepsLinks(t *testing.T) {
	w := newUsedWorkshop(t, testDB(t), time.Time{})
	owner := createTestUser(t, w.pool)
	w.restore(t, w.archive(t, nil, nil), owner)
	w.clear(t, owner)
	w.exec(t, `DELETE FROM gear_documents WHERE user_id=$1`, owner)

	created := commitWorkshopChanges(t, w.pool, w.owner, database.WorkshopChange{Kind: "create", At: time.Now().UTC().Truncate(time.Microsecond),
		Target: database.WorkshopRef{Kind: "gear", LocalRef: "g"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike","scope":"bike","name":"Cargo"}}`)})
	cargo := created.References["g"].ID
	w.ride(t, "Shopping", cargo, "")
	w.exec(t, `INSERT INTO gear_documents(user_id,gear_id,doc_type,title,original_filename,content_type,file_size_bytes) VALUES($1,$2,'invoice','Cargo','cargo.pdf','application/pdf',10)`, w.owner, cargo)
	for _, removed := range []string{w.race, cargo} {
		w.exec(t, `INSERT INTO activity_gear_removals(activity_id,gear_id) SELECT id,$2 FROM activities WHERE user_id=$1 AND title='Morning'`, w.owner, removed)
	}

	result := w.restore(t, w.archive(t, nil, nil), owner)
	if result.WorkshopNotice != database.WorkshopRestoreHistoryDiffers {
		t.Fatalf("notice %q", result.WorkshopNotice)
	}
	if uses := w.uses(t, owner); !slices.Equal(uses, []string{"Morning: Tour primary"}) {
		t.Fatalf("uses %v", uses)
	}
	var documents []string
	w.scan(t, &documents, `SELECT array_agg(title) FROM gear_documents WHERE user_id=$1`, owner)
	if !slices.Equal(documents, []string{"Invoice"}) {
		t.Fatalf("documents %v", documents)
	}
	var removals []string
	w.scan(t, &removals, `SELECT coalesce(array_agg(a.title||': '||g.name),'{}') FROM activity_gear_removals r
 JOIN activities a ON a.id=r.activity_id JOIN gear g ON g.id=r.gear_id WHERE a.user_id=$1`, owner)
	if !slices.Equal(removals, []string{"Morning: Race"}) {
		t.Fatalf("removals %v", removals)
	}
	var skipped map[string]int
	w.scan(t, &skipped, `SELECT details->'skipped' FROM workshop_restore_notices WHERE user_id=$1 AND dismissed_at IS NULL`, owner)
	if skipped["gear"] != 1 || skipped["activity_gear_assignments"] != 1 || skipped["activity_gear_removals"] != 1 || skipped["gear_documents"] != 1 || skipped["gear_components"] != 0 {
		t.Fatalf("skipped %v", skipped)
	}
}

// Equipment merged after the export takes the restored rides and documents
// of the merged record, as the merge did with those it found.
func TestWorkshopRestoreFollowsLaterMerge(t *testing.T) {
	w := newUsedWorkshop(t, testDB(t), time.Time{})
	w.ride(t, "Relay", w.tour, w.race)
	contradicting := w.ride(t, "Triathlon", w.race, w.tour)
	w.exec(t, `UPDATE activity_gear_assignments SET distance_m_override=CASE role_key WHEN 'primary' THEN 6000 ELSE 4000 END WHERE activity_id=$1`, contradicting)
	archive := w.archive(t, nil, nil)
	w.clear(t, w.owner)
	w.exec(t, `DELETE FROM gear_documents WHERE user_id=$1`, w.owner)
	w.exec(t, `DELETE FROM bike_setups WHERE gear_id=$1`, w.tour)
	w.commit(t, "merge", w.tour, `{"primaryId":"`+w.race+`"}`)

	result := w.restore(t, archive, w.owner)
	if uses := w.uses(t, w.owner); !slices.Equal(uses, []string{"Morning: Race primary", "Relay: Race primary", "Triathlon: Race primary"}) {
		t.Fatalf("uses %v", uses)
	}
	var document, setup string
	var distance float64
	w.scan(t, &setup, `SELECT s.gear_id::text FROM bike_setups s JOIN gear g ON g.id=s.gear_id WHERE g.user_id=$1`, w.owner)
	w.scan(t, &document, `SELECT gear_id::text FROM gear_documents WHERE user_id=$1`, w.owner)
	w.scan(t, &distance, `SELECT total_distance_m FROM gear WHERE id=$1`, w.race)
	if document != w.race || setup != w.race || distance != 26000 {
		t.Fatalf("document at %s, setup at %s, distance %v", document, setup, distance)
	}
	if !slices.ContainsFunc(result.Warnings, func(s string) bool { return strings.HasPrefix(s, "1 activity assignment(s) not restored") }) {
		t.Fatalf("warnings %v", result.Warnings)
	}
}

// Equipment converted to a part after the export is no longer ridden. Its
// document returns at the part.
func TestWorkshopRestoreFollowsLaterConversion(t *testing.T) {
	var spare string
	w := newUsedWorkshop(t, testDB(t), time.Time{}, func(w usedWorkshop) {
		w.scan(t, &spare, `INSERT INTO gear(user_id,name,type,scope,status) VALUES($1,'Spare chain','bike.chain','bike','active') RETURNING id`, w.owner)
		w.exec(t, `INSERT INTO gear_documents(user_id,gear_id,doc_type,title,original_filename,content_type,file_size_bytes) VALUES($1,$2,'invoice','Spare','spare.pdf','application/pdf',10)`, w.owner, spare)
		w.exec(t, `INSERT INTO bike_setups(gear_id,name) VALUES($1,'Odd')`, spare)
		w.ride(t, "Evening", spare, "")
	})
	archive := w.archive(t, nil, nil)
	w.clear(t, w.owner)
	w.exec(t, `DELETE FROM gear_documents WHERE user_id=$1`, w.owner)
	w.exec(t, `DELETE FROM bike_setups WHERE gear_id=$1`, spare)
	at := time.Now().UTC().Truncate(time.Microsecond)
	converted := commitWorkshopChanges(t, w.pool, w.owner,
		database.WorkshopChange{Kind: "create", At: at, Target: database.WorkshopRef{Kind: "part", LocalRef: "p"}, Data: mustMarshalJSON(t, map[string]string{"sourceGearId": spare})},
		database.WorkshopChange{Kind: "conversion", At: at, Order: 1, Target: database.WorkshopRef{Kind: "gear", ID: spare}, Data: json.RawMessage(`{"conversion":{"action":"convert","partId":"p"}}`)})

	result := w.restore(t, archive, w.owner)
	if uses := w.uses(t, w.owner); !slices.Equal(uses, []string{"Morning: Tour primary"}) {
		t.Fatalf("uses %v", uses)
	}
	var document string
	w.scan(t, &document, `SELECT component_id::text FROM gear_documents WHERE user_id=$1 AND title='Spare'`, w.owner)
	if document != converted.References["p"].ID {
		t.Fatalf("document at %s", document)
	}
	if !slices.ContainsFunc(result.Warnings, func(s string) bool { return strings.HasPrefix(s, "1 activity assignment(s) not restored") }) {
		t.Fatalf("warnings %v", result.Warnings)
	}
}

// The rows of an archive can differ from its history. After the restore they
// follow it, so that later updates of the usage are not refused.
func TestWorkshopRestoreAlignsRowsWithHistory(t *testing.T) {
	w := newUsedWorkshop(t, testDB(t), time.Time{})
	archive := w.archive(t, map[string]func(map[string]any){"gear_components": func(row map[string]any) {
		row["gear_id"], row["status"], row["slot_key"] = nil, "stored", nil
	}}, nil)
	owner := createTestUser(t, w.pool)
	result := w.restore(t, archive, owner)
	if result.WorkshopNotice != "" || !slices.ContainsFunc(result.Warnings, func(s string) bool { return strings.HasPrefix(s, "1 equipment record(s) had another place or state") }) {
		t.Fatalf("notice %q, warnings %v", result.WorkshopNotice, result.Warnings)
	}
	var mounted bool
	w.scan(t, &mounted, `SELECT status='active' AND gear_id=(SELECT id FROM gear WHERE user_id=$1 AND name='Tour') FROM gear_components WHERE user_id=$1`, owner)
	if !mounted {
		t.Fatal("the chain does not follow the history")
	}
}

// deletingShadowFS also deletes the record of a deleted file.
type deletingShadowFS struct{ *contentDBMockShadowFS }

func (m *deletingShadowFS) Delete(ctx context.Context, userID, fileID string) error {
	_, err := m.pool.Exec(ctx, `DELETE FROM user_files WHERE user_id=$1 AND id=$2`, userID, fileID)
	return err
}

// Files of documents that stay out, or whose document the account still
// has, never remain without a record. A document that lost its file gets it
// back.
func TestWorkshopRestoreDocumentFiles(t *testing.T) {
	w := newUsedWorkshop(t, testDB(t), time.Time{})
	owner := createTestUser(t, w.pool)
	w.restore(t, w.archive(t, nil, nil), owner)
	w.clear(t, owner)

	created := commitWorkshopChanges(t, w.pool, w.owner, database.WorkshopChange{Kind: "create", At: time.Now().UTC().Truncate(time.Microsecond),
		Target: database.WorkshopRef{Kind: "gear", LocalRef: "g"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike","scope":"bike","name":"Cargo"}}`)})
	w.exec(t, `INSERT INTO gear_documents(user_id,gear_id,doc_type,title,original_filename,content_type,file_size_bytes) VALUES($1,$2,'invoice','Cargo','cargo.pdf','application/pdf',10)`, w.owner, created.References["g"].ID)

	pdf := []byte("%PDF-1.4\n%%EOF\n")
	files := map[string]string{"Invoice": "11111111-0000-4000-8000-000000000001", "Cargo": "11111111-0000-4000-8000-000000000002"}
	extra := map[string][]byte{}
	var records []map[string]any
	for title, id := range files {
		records = append(records, map[string]any{"id": id, "file_type": "document", "content_type": "application/pdf", "file_name": title + ".pdf", "size_bytes": len(pdf), "status": "active"})
		extra["files/document/"+title+".pdf"] = pdf
	}
	extra["data/user_files.json"] = mustMarshalJSON(t, records)
	archive := w.archive(t, map[string]func(map[string]any){"gear_documents": func(row map[string]any) {
		row["file_id"] = files[row["title"].(string)]
	}}, extra)

	engine := newEngine(w.pool)
	engine.ShadowFS = &deletingShadowFS{&contentDBMockShadowFS{newDBMockShadowFS(w.pool)}}
	result, err := engine.RunImport(t.Context(), ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
	if err != nil || result.EntitiesFailed != 0 || result.WorkshopNotice != database.WorkshopRestoreHistoryDiffers {
		t.Fatalf("restore %+v: %v", result, err)
	}
	var stored []string
	w.scan(t, &stored, `SELECT coalesce(array_agg(f.file_name||' '||coalesce(d.title,'unused')),'{}') FROM user_files f LEFT JOIN gear_documents d ON d.file_id=f.id WHERE f.user_id=$1`, owner)
	if !slices.Equal(stored, []string{"Invoice.pdf Invoice"}) || result.FilesImported != 1 {
		t.Fatalf("files %v, %d counted", stored, result.FilesImported)
	}
}

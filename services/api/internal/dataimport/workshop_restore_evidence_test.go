package dataimport

import (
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

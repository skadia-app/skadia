package auth

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
)

type equipmentAccount struct {
	t     *testing.T
	pool  *pgxpool.Pool
	owner string
}

func (a equipmentAccount) db() *database.DB { return &database.DB{Pool: a.pool} }

func (a equipmentAccount) exec(query string, args ...any) {
	a.t.Helper()
	if _, err := a.pool.Exec(a.t.Context(), query, args...); err != nil {
		a.t.Fatalf("%s: %v", query, err)
	}
}

func (a equipmentAccount) commit(changes ...database.WorkshopChange) database.WorkshopResult {
	a.t.Helper()
	view, err := a.db().WorkshopView(a.t.Context(), a.owner, database.WorkshopQuery{})
	if err != nil {
		a.t.Fatal(err)
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: changes}
	preview, err := a.db().PreviewWorkshop(a.t.Context(), a.owner, r)
	if err != nil {
		a.t.Fatalf("preview %s: %v", changes[0].Kind, err)
	}
	r.Digest = preview.Digest
	result, err := a.db().CommitWorkshop(a.t.Context(), a.owner, r)
	if err != nil {
		a.t.Fatalf("commit %s: %v %+v", changes[0].Kind, err, preview.Issues)
	}
	return result
}

func (a equipmentAccount) switchToHistory() {
	a.t.Helper()
	r, err := a.db().RunWorkshopTakeover(a.t.Context(), a.owner, database.WorkshopTakeoverOptions{})
	if err != nil || r.Outcome != database.WorkshopTakeoverActivated {
		state, _ := a.db().WorkshopView(a.t.Context(), a.owner, database.WorkshopQuery{})
		a.t.Fatalf("switch: %v %+v %+v", err, r, state.Takeover)
	}
}

func (a equipmentAccount) restore(archive string) {
	a.t.Helper()
	src, err := dataimport.NewZipSource(archive)
	if err != nil {
		a.t.Fatal(err)
	}
	defer src.Close()
	result, err := (&dataimport.Engine{DB: a.pool, ShadowFS: newRoundtripShadowFS()}).RunImport(a.t.Context(), dataimport.ImportInput{Source: src, TargetUserID: a.owner})
	if err != nil || result.EntitiesFailed != 0 || result.WorkshopNotice != "" {
		a.t.Fatalf("restore: %v %q %+v %v", err, result.WorkshopNotice, result.Errors, result.Warnings)
	}
}

// delete removes the account and checks that none of its equipment stays:
// neither rows of the account nor any of the given records.
func (a equipmentAccount) delete(records []string) {
	a.t.Helper()
	ctx := a.t.Context()
	a.exec(`INSERT INTO workshop_restore_notices(user_id,reason,archive) VALUES($1,'history_differs','archive')`, a.owner)
	a.exec(`UPDATE users SET deleted_at=now() WHERE id=$1`, a.owner)
	if err := a.db().DeleteUserData(ctx, a.owner, nil); err != nil {
		a.t.Fatal(err)
	}
	// A restored history keeps its operation IDs, so a table with an owner is
	// checked by owner and only the others by record.
	rows, err := a.pool.Query(ctx, `SELECT table_name, max(column_name) FROM information_schema.columns JOIN information_schema.tables USING (table_schema, table_name)
 WHERE table_schema='public' AND table_type='BASE TABLE' AND column_name IN ('user_id','id') AND udt_name='uuid'
   AND (table_name LIKE 'workshop%' OR table_name LIKE '%gear%' OR table_name LIKE 'chain_rotation%' OR table_name IN ('component_assignments','bike_setups'))
 GROUP BY table_name`)
	if err != nil {
		a.t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Table, Column string }])
	if err != nil {
		a.t.Fatal(err)
	}
	if len(columns) < 17 {
		a.t.Fatalf("found only %d equipment tables", len(columns))
	}
	for _, c := range columns {
		var n int
		if err := a.pool.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{c.Table}.Sanitize()+` WHERE `+c.Column+`::text = ANY($1)`, append(records, a.owner)).Scan(&n); err != nil {
			a.t.Fatal(err)
		}
		if n != 0 {
			a.t.Errorf("deletion left %d rows in %s", n, c.Table)
		}
	}
}

// equipmentRecords selects every stored equipment record of an account with
// a label that does not depend on the IDs a restore assigns.
var equipmentRecords = map[string]string{
	"gear":                        `SELECT id::text, name, to_jsonb(r) FROM gear r WHERE user_id=$1`,
	"gear_components":             `SELECT id::text, name, to_jsonb(r) FROM gear_components r WHERE user_id=$1`,
	"component_assignments":       `SELECT r.id::text, concat_ws('/',c.name,g.name,r.installed_at), to_jsonb(r) FROM component_assignments r JOIN gear_components c ON c.id=r.component_id JOIN gear g ON g.id=r.gear_id WHERE c.user_id=$1`,
	"gear_component_swap_events":  `SELECT id::text, concat_ws('/',slot_key,swap_date), to_jsonb(r) FROM gear_component_swap_events r WHERE user_id=$1`,
	"gear_service_intervals":      `SELECT r.id::text, r.name, to_jsonb(r) FROM gear_service_intervals r JOIN gear_components c ON c.id=r.component_id WHERE c.user_id=$1`,
	"gear_service_events":         `SELECT r.id::text, r.description, to_jsonb(r) FROM gear_service_events r JOIN gear_components c ON c.id=r.component_id WHERE c.user_id=$1`,
	"chain_rotation_groups":       `SELECT id::text, name, to_jsonb(r) FROM chain_rotation_groups r WHERE user_id=$1`,
	"chain_rotation_members":      `SELECT r.id::text, c.name, to_jsonb(r) FROM chain_rotation_members r JOIN gear_components c ON c.id=r.component_id WHERE c.user_id=$1`,
	"gear_documents":              `SELECT id::text, original_filename, to_jsonb(r) FROM gear_documents r WHERE user_id=$1`,
	"gear_schema_definitions":     `SELECT id::text, type_key, to_jsonb(r) FROM gear_schema_definitions r WHERE user_id=$1`,
	"bike_setups":                 `SELECT r.id::text, r.name, to_jsonb(r) FROM bike_setups r JOIN gear g ON g.id=r.gear_id WHERE g.user_id=$1`,
	"activities":                  `SELECT id::text, title, '{}'::jsonb FROM activities r WHERE user_id=$1`,
	"activity_gear_assignments":   `SELECT r.id::text, concat_ws('/',a.title,r.role_key), to_jsonb(r) FROM activity_gear_assignments r JOIN activities a ON a.id=r.activity_id WHERE r.user_id=$1`,
	"gear_distinct_pairs":         `SELECT '', concat_ws('/',least(a.name,b.name),greatest(a.name,b.name)), '{}'::jsonb FROM gear_distinct_pairs r JOIN gear a ON a.id=gear_a JOIN gear b ON b.id=gear_b WHERE r.user_id=$1`,
	"workshop_assignment_reviews": `SELECT '', concat_ws('/',a.title,g.name), to_jsonb(r) FROM workshop_assignment_reviews r JOIN activities a ON a.id=r.activity_id JOIN gear g ON g.id=r.gear_id WHERE r.user_id=$1`,
	"workshop_accounts":           `SELECT '', 'account', to_jsonb(r)-'revision' FROM workshop_accounts r WHERE user_id=$1`,
	"workshop_requests":           `SELECT r.id::text, 'from '||(SELECT min(sequence) FROM workshop_operations o WHERE o.user_id=r.user_id AND o.request_id=r.id), jsonb_build_object('count',operation_count,'recorded_at',recorded_at) FROM workshop_requests r WHERE user_id=$1`,
	"workshop_operations":         `SELECT id::text, sequence::text, to_jsonb(r) FROM workshop_operations r WHERE user_id=$1`,
	"workshop_takeover_checks":    `SELECT '', 'switch', jsonb_build_object('checked_at',checked_at,'zone',zone,'zone_source',zone_source,'reconciliation',reconciliation-'readings') FROM workshop_takeover_checks WHERE user_id=$1 AND outcome='activated'`,
	"users":                       `SELECT id::text, 'owner', jsonb_build_object('currency',currency) FROM users WHERE id=$1`,
}

var uuidPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// records returns the equipment of the account by table and label, with
// every ID replaced by the label of its row. Reading it from two accounts
// compares them without regard to their IDs.
func (a equipmentAccount) records() (rows map[string]string, labels map[string]string) {
	a.t.Helper()
	rows, labels = map[string]string{}, map[string]string{}
	for table, query := range equipmentRecords {
		result, err := a.pool.Query(a.t.Context(), query, a.owner)
		if err != nil {
			a.t.Fatalf("%s: %v", table, err)
		}
		var id, label string
		var row map[string]any
		if _, err := pgx.ForEachRow(result, []any{&id, &label, &row}, func() error {
			key := table + ":" + label
			if _, twice := rows[key]; twice {
				return fmt.Errorf("label %s is not unique", key)
			}
			for _, column := range []string{"created_at", "updated_at", "imported_id"} {
				delete(row, column)
			}
			data, err := json.Marshal(row)
			rows[key], row = string(data), nil
			if id != "" {
				labels[id] = "<" + key + ">"
			}
			return err
		}); err != nil {
			a.t.Fatalf("%s: %v", table, err)
		}
	}
	for key, row := range rows {
		rows[key] = replaceIDs(row, labels)
	}
	return rows, labels
}

// forecastTime is the moment a forecast was calculated.
var forecastTime = regexp.MustCompile(`"asOf":"[^"]*\.\d+Z"`)

func replaceIDs(s string, labels map[string]string) string {
	return uuidPattern.ReplaceAllStringFunc(s, func(id string) string {
		if label, ok := labels[id]; ok {
			return label
		}
		return "<unknown>"
	})
}

// views returns what the workshop shows for the account and each gear and
// part, with IDs replaced and without the moment of reading.
func (a equipmentAccount) views(labels map[string]string) map[string]string {
	a.t.Helper()
	out := map[string]string{}
	add := func(key string, q database.WorkshopQuery) {
		a.t.Helper()
		q.AsOf = "2025-06-01T00:00:00Z"
		view, err := a.db().WorkshopView(a.t.Context(), a.owner, q)
		if err != nil {
			a.t.Fatalf("view %s: %v", key, err)
		}
		view.Revision, view.Now = "", time.Time{}
		data, err := json.Marshal(view)
		if err != nil {
			a.t.Fatal(err)
		}
		out["view "+key] = canonicalJSON(a.t, forecastTime.ReplaceAllString(replaceIDs(string(data), labels), `"asOf":""`))
	}
	add("overview", database.WorkshopQuery{})
	for id, label := range labels {
		switch {
		case strings.HasPrefix(label, "<gear:"):
			add(label+" costs", database.WorkshopQuery{Gear: id, View: "costs"})
			add(label+" history", database.WorkshopQuery{Gear: id, View: "history", Section: "audit"})
		case strings.HasPrefix(label, "<gear_components:"):
			add(label, database.WorkshopQuery{Part: id})
		}
	}
	return out
}

// canonicalJSON sorts lists whose order follows IDs.
func canonicalJSON(t *testing.T, s string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			for k := range v {
				v[k] = walk(v[k])
			}
		case []any:
			keys := make([]string, len(v))
			for i := range v {
				data, _ := json.Marshal(walk(v[i]))
				keys[i] = string(data)
			}
			slices.Sort(keys)
			for i := range v {
				v[i] = json.RawMessage(keys[i])
			}
		}
		return v
	}
	data, err := json.Marshal(walk(v))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// compareRecords reports each difference with its surroundings.
func compareRecords(t *testing.T, got, want map[string]string) {
	t.Helper()
	keys := map[string]bool{}
	for k := range got {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if got[k] != want[k] {
			at := 0
			for at < min(len(got[k]), len(want[k])) && got[k][at] == want[k][at] {
				at++
			}
			near := func(s string) string { return s[max(0, at-200):min(len(s), at+200)] }
			t.Errorf("%s\n got …%s…\nwant …%s…", k, near(got[k]), near(want[k]))
		}
	}
}

// mustEqual compares all records and views of two accounts. Matches of
// ignore are left out of the comparison.
func (a equipmentAccount) mustEqual(want equipmentAccount, ignore ...*regexp.Regexp) {
	a.t.Helper()
	read := func(account equipmentAccount) map[string]string {
		rows, labels := account.records()
		maps.Copy(rows, account.views(labels))
		for key, row := range rows {
			for _, pattern := range ignore {
				row = pattern.ReplaceAllString(row, "")
			}
			rows[key] = canonicalJSON(a.t, row)
		}
		return rows
	}
	compareRecords(a.t, read(a), read(want))
}

// seedEquipment records the account's equipment before the switch.
func seedEquipment(t *testing.T, pool *pgxpool.Pool) (equipmentAccount, testdb.LegacyEquipment) {
	t.Helper()
	a := equipmentAccount{t: t, pool: pool, owner: createUserForGearTest(t, pool)}
	return a, testdb.SeedLegacyEquipment(t, pool, a.owner)
}

func newAccount(t *testing.T, pool *pgxpool.Pool) equipmentAccount {
	t.Helper()
	return equipmentAccount{t: t, pool: pool, owner: createUserForGearTest(t, pool)}
}

func exportEquipment(a equipmentAccount) string {
	path := runExportForUser(a.t, a.pool, a.owner)
	a.t.Cleanup(func() { os.Remove(path) })
	return path
}

// useWorkshopSettings adds what a user can record before and after the
// switch alike: the currency, pairs kept apart and an open review.
func useWorkshopSettings(a equipmentAccount, ids testdb.LegacyEquipment) {
	a.t.Helper()
	a.exec(`UPDATE users SET currency='CHF' WHERE id=$1`, a.owner)
	if err := a.db().SetGearDistinct(a.t.Context(), a.owner, ids["tour"], ids["commuter"], true); err != nil {
		a.t.Fatal(err)
	}
	a.exec(`INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source)
 SELECT $1,id,$3,started_at,'rule' FROM activities WHERE id=$2`, a.owner, ids["errand"], ids["tour"])
}

// recordWorkshopHistory uses each kind of record the history knows: a
// merge, a status, a task with its service, a measurement, costs with
// receipts, one of them without a subject, and a rotation.
func recordWorkshopHistory(a equipmentAccount, ids testdb.LegacyEquipment) {
	a.t.Helper()
	now := func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }
	at := now()
	effects := func(format string, args ...any) json.RawMessage {
		data := json.RawMessage(fmt.Sprintf(format, args...))
		if !json.Valid(data) {
			a.t.Fatalf("invalid change %s", data)
		}
		return data
	}
	gear := func(name string) database.WorkshopRef { return database.WorkshopRef{Kind: "gear", ID: ids[name]} }
	created := a.commit(
		database.WorkshopChange{Kind: "create", At: at, Target: database.WorkshopRef{Kind: "part", LocalRef: "one"}, Data: effects(`{"identity":{"typeKey":"bike.chain","name":"Spare one"}}`)},
		database.WorkshopChange{Kind: "create", At: at, Order: 1, Target: database.WorkshopRef{Kind: "part", LocalRef: "two"}, Data: effects(`{"identity":{"typeKey":"bike.chain","name":"Spare two"}}`)},
	)
	one, two := created.References["one"].ID, created.References["two"].ID
	a.commit(database.WorkshopChange{Kind: "merge", At: now(), Target: database.WorkshopRef{Kind: "part", ID: one}, Data: effects(`{"primaryId":"%s"}`, two)})
	a.commit(database.WorkshopChange{Kind: "status", At: now(), Target: gear("commuter"), Data: effects(`{"state":"active","reason":"Back in use"}`)})
	a.commit(database.WorkshopChange{Kind: "rotation", At: now(), Target: gear("tour"), Data: effects(`{"rotation":{"kind":"set","group":{"id":%q,"legacy":true,"name":"Chains","position":"chain","memberIds":[%q,%q],"interval":{"metric":"distance_m","limit":400000}}}}`, ids["rotation"], ids["chainB"], ids["chainA"])})
	receipt := uuid.NewString()
	a.exec(`INSERT INTO gear_documents(id,user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,processing_status)
 VALUES($1,$2,$3,'receipt','service.pdf','application/pdf',900,'processed')`, receipt, a.owner, ids["tour"])
	at = now()
	a.commit(
		database.WorkshopChange{Kind: "service", Ref: "inspect", At: at, Target: gear("tour"), Data: effects(`{"service":{"task":{"name":"Inspect","zone":"UTC","start":%q,"conditions":[{"metric":"distance_m","limit":500000}]}}}`, at.Format(time.RFC3339))},
		database.WorkshopChange{Kind: "service", Ref: "wear", At: at, Order: 1, Target: gear("tour"), Data: effects(`{"service":{"series":{"name":"Wear","key":"wear","unit":"mm","direction":"increasing","limit":2}}}`)},
		database.WorkshopChange{Kind: "service", At: at, Order: 2, Target: gear("tour"), Data: effects(`{"service":{"point":{"seriesId":"wear","value":1.5}}}`)},
		database.WorkshopChange{Kind: "service", Ref: "work", At: at, Order: 3, Target: gear("tour"), Data: effects(`{"service":{"event":{"taskIds":["inspect"],"description":"Inspected"}}}`)},
		database.WorkshopChange{Kind: "cost", At: at, Order: 4, Target: gear("tour"), Data: effects(`{"cost":{"receipt":{"id":%q}}}`, receipt)},
		database.WorkshopChange{Kind: "cost", At: at, Order: 5, Target: gear("tour"), Data: effects(`{"cost":{"posting":{"kind":"service","state":"booked","amount":"40","currency":"CHF","payerGearId":%q,"serviceId":"work","receiptIds":[%q]}}}`, ids["tour"], receipt)},
	)
}

// An account that has not switched restores with all its records, and the
// restored account switches to the same history as the original.
func TestEquipmentArchiveBeforeSwitch(t *testing.T) {
	pool := openGearExportDB(t)
	source, ids := seedEquipment(t, pool)
	useWorkshopSettings(source, ids)
	target := newAccount(t, pool)
	target.restore(exportEquipment(source))
	target.mustEqual(source)
}

// A switched account restores with its complete history, the summary of the
// switch and everything recorded since.
func TestEquipmentArchiveAfterSwitch(t *testing.T) {
	pool := openGearExportDB(t)
	source, ids := seedEquipment(t, pool)
	useWorkshopSettings(source, ids)
	source.switchToHistory()
	recordWorkshopHistory(source, ids)
	rows, labels := source.records()
	for table := range equipmentRecords {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(rows)), func(key string) bool { return strings.HasPrefix(key, table+":") }) {
			t.Errorf("the account holds no %s", table)
		}
	}
	target := newAccount(t, pool)
	target.restore(exportEquipment(source))
	target.mustEqual(source)
	source.delete(slices.Collect(maps.Keys(labels)))
}

// archiveBeforeWorkshop rewrites an export the way the last version without
// the workshop wrote it.
func archiveBeforeWorkshop(t *testing.T, path string) string {
	t.Helper()
	in, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var buf bytes.Buffer
	out := zip.NewWriter(&buf)
	added := map[string][]string{"data/gear_components.json": {"user_id", "part_number"}, "data/profile.json": {"currency"}}
	for _, f := range in.File {
		if strings.HasPrefix(f.Name, "data/workshop_") || f.Name == "data/gear_distinct_pairs.json" {
			continue
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if columns := added[f.Name]; columns != nil {
			if err := json.Unmarshal(data, &v); err != nil {
				t.Fatal(err)
			}
			rows, _ := v.([]any)
			if rows == nil {
				rows = []any{v}
			}
			for _, row := range rows {
				for _, c := range columns {
					delete(row.(map[string]any), c)
				}
			}
		}
		if f.Name == "manifest.json" {
			var manifest map[string]any
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			manifest["schema_migration"] = 452
			if counts, ok := manifest["entity_counts"].(map[string]any); ok {
				maps.DeleteFunc(counts, func(table string, _ any) bool {
					return strings.HasPrefix(table, "workshop_") || table == "gear_distinct_pairs"
				})
			}
			v = manifest
		}
		if v != nil {
			if data, err = json.Marshal(v); err != nil {
				t.Fatal(err)
			}
		}
		w, err := out.Create(f.Name)
		if err == nil {
			_, err = w.Write(data)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(t.TempDir(), "before.zip")
	if err := os.WriteFile(old, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return old
}

// An archive written before the workshop restores the same equipment, and
// both accounts then switch to the same history.
func TestEquipmentArchiveFromBeforeWorkshop(t *testing.T) {
	pool := openGearExportDB(t)
	source, _ := seedEquipment(t, pool)
	target := newAccount(t, pool)
	target.restore(archiveBeforeWorkshop(t, exportEquipment(source)))
	// The archive holds no part numbers; each account assigns its own.
	numbers := regexp.MustCompile(`"(part_number|number)":\d+,?`)
	target.mustEqual(source, numbers)
	source.switchToHistory()
	target.switchToHistory()
	// Each account switched at its own moment; the equipment is older.
	target.mustEqual(source, numbers, regexp.MustCompile(`20(2[6-9]|[3-9]\d)-[-0-9T:.]+(Z|[-+]\d\d:\d\d)`), regexp.MustCompile(`"extra_ns":\d+,?`))
}

package strava

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func commitWorkshopTest(t *testing.T, db *database.DB, owner string, change database.WorkshopChange) {
	t.Helper()
	view, err := db.WorkshopView(t.Context(), owner, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{change}}
	preview, err := db.PreviewWorkshop(t.Context(), owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(t.Context(), owner, r); err != nil {
		t.Fatalf("%v: %+v", err, preview.Issues)
	}
}

// An account kept in the workshop receives imported gear and parts as
// workshop entries from the import. The export dates no mount: every
// generation of a part is unproven at its bike, also after a repeated import.
func TestGearImporterAfterWorkshopTakeover(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	owner := insertStravaTestUser(t, db)
	if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	source := memorySource{files: map[string][][]string{
		"bikes.csv":      {{"Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"}, {"Gravel", "", "", ""}},
		"shoes.csv":      {{"Schuhname", "Schuhmarke", "Schuhmodell", "Schuh-Standardsportarten"}, {"Trainer", "", "", "Run"}},
		"components.csv": {{"Fahrradname", "Komponentenart", "Komponentenmarke", "Komponentenmodell"}, {"Gravel", "Kette", "", "Alpha"}, {"Gravel", "Kette", "", "Alpha"}, {"Gravel", "Kette", "", "Beta"}},
	}}
	result, err := (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db})
	if err != nil || len(result.Errors) > 0 || result.Imported != 5 || result.Open != 0 {
		t.Fatalf("import after takeover: %+v %v", result, err)
	}
	// place counts the parts reported as unproven.
	place := func(result *ImportResult) int {
		if len(result.Kinds) != 2 || result.Kinds[1].Kind != "parts" || len(result.Kinds[1].Review) != 1 || result.Kinds[1].Review[0].Reason != importutil.ReviewPartPlace {
			return 0
		}
		return result.Kinds[1].Review[0].Count
	}
	if place(result) != 3 {
		t.Fatalf("unproven places not reported: %+v", result.Kinds)
	}
	var gear, mounted, entries int
	if err := db.Pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM gear WHERE user_id=$1),
 (SELECT count(*) FROM gear_components c JOIN gear g ON g.id=c.gear_id WHERE c.user_id=$1 AND g.name='Gravel'),
 (SELECT count(*) FROM workshop_operations WHERE user_id=$1 AND source='import')`, owner).Scan(&gear, &mounted, &entries); err != nil {
		t.Fatal(err)
	}
	if gear != 2 || mounted != 0 || entries != 5 {
		t.Fatalf("gear=%d mounted=%d import entries=%d", gear, mounted, entries)
	}
	var bike string
	if err := db.Pool.QueryRow(ctx, `SELECT id FROM gear WHERE user_id=$1 AND name='Gravel'`, owner).Scan(&bike); err != nil {
		t.Fatal(err)
	}
	unproven := func() []database.WorkshopRow {
		t.Helper()
		view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{View: "equipment", Gear: bike, Mount: "presumed"})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range view.Items {
			if row.TypeKey != "bike.chain" || row.Today.State != workshop.StatusUnknown || row.Today.Free || row.Today.GearID != "" || row.Today.PresumedGearID != bike {
				t.Fatalf("part is not unproven at its bike: %+v", row)
			}
		}
		return view.Items
	}
	rows := unproven()
	if len(rows) != 3 {
		t.Fatalf("offered %d of 3 generations", len(rows))
	}
	if result, err = (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db}); err != nil || result.Imported != 0 || result.Skipped != 5 || place(result) != 3 || len(unproven()) != 3 {
		t.Fatalf("repeated import: %+v %v", result, err)
	}

	// A part whose place was settled stays settled, wherever it went.
	commitWorkshopTest(t, db, owner, database.WorkshopChange{Kind: "status", At: time.Now().UTC(),
		Target: database.WorkshopRef{Kind: workshop.PartTarget, ID: rows[0].Target.ID}, Data: json.RawMessage(`{"state":"retired"}`)})
	if result, err = (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db}); err != nil || result.Imported != 0 || place(result) != 2 || len(unproven()) != 2 {
		t.Fatalf("import after settling a part: %+v %v", result, err)
	}
}

// A part type without a match cannot enter the workshop. The import keeps the
// row with its original text as a proposal for the bike.
func TestGearImporterProposesUnknownPartType(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	source := memorySource{files: map[string][][]string{
		"bikes.csv": {{"Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"}, {"Gravel", "", "", ""}},
		"components.csv": {{"Fahrradname", "Komponentenart", "Komponentenmarke", "Komponentenmodell"},
			{"Gravel", "Kettenführung", "", ""}, {"Gravel", "Bremsscheibe", "", ""}, {"Gravel", "Schaltung", "", "Alpha"}},
	}}
	types := func(owner string) map[string]string {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `SELECT name,type FROM gear_components WHERE user_id=$1`, owner)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var name, typ string
			if err := rows.Scan(&name, &typ); err != nil {
				t.Fatal(err)
			}
			out[name] = typ
		}
		return out
	}

	legacy := insertStravaTestUser(t, db)
	result, err := (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: legacy, DB: db})
	unknown := []importutil.ReviewNote{{Reason: importutil.ReviewPartType, Count: 1, Names: []string{"Gravel: Schaltung Alpha"}}}
	if err != nil || len(result.Errors) > 0 || result.Imported != 4 || !reflect.DeepEqual(result.Kinds[1].Review, unknown) {
		t.Fatalf("import: %+v %v", result, err)
	}
	got := types(legacy)
	if got["Kettenführung"] != "bike.chain_guide" || got["Bremsscheibe"] != "bike.brake_rotor" || got["Schaltung Alpha"] != "Schaltung" {
		t.Fatalf("types: %v", got)
	}
	// A second import keeps every type chosen since.
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET type=CASE name WHEN 'Kettenführung' THEN 'bike.chain' ELSE 'bike.crank_arms' END
 WHERE user_id=$1 AND name<>'Bremsscheibe'`, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: legacy, DB: db}); err != nil {
		t.Fatal(err)
	}
	if got = types(legacy); got["Kettenführung"] != "bike.chain" || got["Schaltung Alpha"] != "bike.crank_arms" {
		t.Fatalf("types after second import: %v", got)
	}

	owner := insertStravaTestUser(t, db)
	if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	result, err = (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db})
	if err != nil || result.Imported != 3 || result.Open != 1 || len(result.Errors) != 0 {
		t.Fatalf("import after takeover: %+v %v", result, err)
	}
	var bike, part string
	if err := db.Pool.QueryRow(ctx, `SELECT gear_id,id FROM gear_components
 WHERE user_id=$1 AND type='Schaltung' AND review_status='pending_review'`, owner).Scan(&bike, &part); err != nil {
		t.Fatal(err)
	}
	// The parts of known type are unproven at the bike as well.
	presumed := func() []database.WorkshopRow {
		t.Helper()
		view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{View: "equipment", Gear: bike, Mount: "presumed"})
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(view.Items, func(row database.WorkshopRow) bool { return row.Name != "Schaltung Alpha" })
	}
	if rows := presumed(); len(rows) != 1 || rows[0].Target.ID != part || rows[0].TypeKey != "Schaltung" || rows[0].Review != "pending_review" || rows[0].Today.Free {
		t.Fatalf("proposed parts: %+v", rows)
	}
	again := func() {
		t.Helper()
		result, err := (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db})
		if err != nil || result.Imported != 0 || len(result.Errors) != 0 {
			t.Fatalf("repeated import: %+v %v", result, err)
		}
	}
	again()

	// A discarded proposal returns with the next import only.
	if _, err := db.DeleteComponent(ctx, owner, part); err != nil {
		t.Fatal(err)
	}
	if rows := presumed(); len(rows) != 0 {
		t.Fatalf("discarded proposal: %+v", rows)
	}
	if result, err := (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db}); err != nil || result.Open != 1 {
		t.Fatalf("import after discarding: %+v %v", result, err)
	}

	// The account chooses the type. The part stays unproven at the bike.
	commit := func(user string, change database.WorkshopChange) error {
		view, err := db.WorkshopView(ctx, user, database.WorkshopQuery{})
		if err != nil {
			return err
		}
		r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{change}}
		preview, err := db.PreviewWorkshop(ctx, user, r)
		if err != nil {
			return err
		}
		r.Digest = preview.Digest
		_, err = db.CommitWorkshop(ctx, user, r)
		return err
	}
	target := database.WorkshopRef{Kind: workshop.PartTarget, ID: part}
	approve := func(user, typeKey string) error {
		return commit(user, database.WorkshopChange{Kind: "approve", At: time.Now().UTC(), Target: target,
			Data: json.RawMessage(`{"identity":{"typeKey":"` + typeKey + `","condition":"used","approveProposal":true}}`)})
	}
	if err := approve(owner, "Schaltung"); !errors.Is(err, database.ErrWorkshopInvalid) {
		t.Fatalf("approved without a catalog type: %v", err)
	}
	other := insertStravaTestUser(t, db)
	if res, err := db.RunWorkshopTakeover(ctx, other, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	if err := approve(other, "bike.crank_arms"); !errors.Is(err, database.ErrWorkshopTarget) {
		t.Fatalf("approved the part of another account: %v", err)
	}
	if err := approve(owner, "bike.crank_arms"); err != nil {
		t.Fatal(err)
	}
	rows := presumed()
	if len(rows) != 1 || rows[0].TypeKey != "bike.crank_arms" || rows[0].Today.State != workshop.StatusUnknown || rows[0].Today.Free || rows[0].Today.PresumedGearID != bike {
		t.Fatalf("approved part: %+v", rows)
	}
	again()

	// Recording that it was put aside earlier settles its place.
	past := time.Now().UTC().AddDate(0, -1, 0)
	if err := commit(owner, database.WorkshopChange{Kind: "status", At: past.AddDate(0, -1, 0), Target: target, Data: json.RawMessage(`{"state":"stored"}`)}); err != nil {
		t.Fatal(err)
	}
	if rows := presumed(); len(rows) != 0 {
		t.Fatalf("stored part still unproven: %+v", rows)
	}

	// Approving the type did not assign a place. A later installation
	// requires the crankset slot even when the import suggested the bike.
	mount := func(slot string) error {
		data, err := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: part, GearID: bike, Slot: slot}}})
		if err != nil {
			return err
		}
		return commit(owner, database.WorkshopChange{Kind: "move", At: past, Target: target, Data: data})
	}
	if condition, issues := database.WorkshopViolation(mount("")); condition != database.WorkshopInvalidUnsettled ||
		len(issues) != 1 || issues[0].Code != "bikePlace" || issues[0].Target.ID != part {
		t.Fatalf("mount without a slot: %s %+v", condition, issues)
	}
	if err := mount(workshop.BikeCrank); err != nil {
		t.Fatal(err)
	}
	var mountedAt string
	if err := db.Pool.QueryRow(ctx, `SELECT coalesce(gear_id::text,'') FROM gear_components WHERE id=$1`, part).Scan(&mountedAt); err != nil {
		t.Fatal(err)
	}
	if rows := presumed(); len(rows) != 0 || mountedAt != bike {
		t.Fatalf("mounted at %q, still unproven: %+v", mountedAt, rows)
	}
}

// Gear the export lists without default sports, or only with unknown ones, is
// stored without sports whether or not the account is kept in the workshop.
func TestGearImporterKeepsMissingSportsEmpty(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	source := memorySource{files: map[string][][]string{
		"bikes.csv": {{"Bike Name", "Bike Brand", "Bike Model", "Bike Default Sport Types"}, {"None", "", "", ""}, {"Unknown", "", "", "Definitely Unknown"}, {"Known", "", "", "Ride"}},
		"shoes.csv": {{"Shoe Name", "Shoe Brand", "Shoe Model", "Shoe Default Sport Types"}, {"Plain", "", "", ""}},
	}}
	for name, takeover := range map[string]bool{"workshop": true, "without workshop": false} {
		t.Run(name, func(t *testing.T) {
			owner := insertStravaTestUser(t, db)
			if takeover {
				if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover: %+v %v", res, err)
				}
			}
			if result, err := (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db}); err != nil || len(result.Errors) > 0 || result.Imported != 4 {
				t.Fatalf("import: %+v %v", result, err)
			}
			var got string
			if err := db.Pool.QueryRow(ctx, `SELECT string_agg(name || ' ' || jsonb_path_query_array(applicable_sport_predicates, '$[*].sport_type'), ', ' ORDER BY name) FROM gear WHERE user_id=$1`, owner).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if want := `Known ["cycling"], None [], Plain [], Unknown []`; got != want {
				t.Fatalf("sports: %s, want %s", got, want)
			}
		})
	}
}

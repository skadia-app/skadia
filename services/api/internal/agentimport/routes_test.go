package agentimport

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// course is a route of three points that begins at a latitude, with a small
// detour in the middle.
func course(lat, detour float64) string {
	return fmt.Sprintf(`<rte><name>Course %g</name><rtept lat="%g" lon="2"><ele>10</ele></rtept><rtept lat="%g" lon="%g"/><rtept lat="%g" lon="2"><ele>30</ele></rtept></rte>`,
		lat, lat, lat+0.01, 2+detour, lat+0.02)
}

func (e *env) saveRoutes(entries ...RouteEntry) []database.ImportAcceptance {
	e.t.Helper()
	batch, err := PrepareRoutes(e.ctx, e.db, e.user, e.access, entries)
	if err != nil {
		e.t.Fatal(err)
	}
	var got []database.ImportAcceptance
	if err := e.db.WithUserTx(e.ctx, e.user, func(tx pgx.Tx) (err error) {
		got, err = batch.SaveTx(e.ctx, tx, "logbook")
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return got
}

func (e *env) routes() (n int) {
	e.t.Helper()
	e.read(`SELECT count(*) FROM planned_routes WHERE user_id = $1`, &n, e.user)
	return n
}

func TestSaveRoutes(t *testing.T) {
	e := newEnv(t)
	file := e.upload(gpxFile("logbook", course(1, 0)+course(3, 0)+course(5, 0)))
	entry := func(name string, line int) RouteEntry {
		return RouteEntry{ExternalID: name, FileID: file, Line: line, Title: "Ridge " + name, Description: "Dry paths", Sport: "cycling", SubType: "gravel_cycling", TagIDs: []string{e.tag}}
	}
	got := e.saveRoutes(entry("1", 1), entry("2", 2), entry("3", 3), entry("no line", 0), entry("beyond", 4))
	for i, a := range got[:3] {
		if a.Err != nil || a.State != database.ImportCreated {
			t.Fatalf("route %d: %+v", i+1, a)
		}
	}
	for _, a := range got[3:] {
		choice, ok := errors.AsType[*LineError](a.Err)
		if !ok || len(choice.Lines) != 3 || choice.Lines[1].Number != 2 || choice.Lines[1].Name != "Course 3" || choice.Lines[1].Points != 3 || choice.Lines[1].DistanceM < 2000 {
			t.Errorf("%s: %+v", a.ExternalID, a)
		}
	}
	var s string
	e.read(`SELECT concat_ws(' | ', name, description, sport_type, sub_type, profile, source_platform, (SELECT string_agg(t.name, ',') FROM route_tags l JOIN tags t ON t.id = l.tag_id WHERE l.route_id = r.id),
		jsonb_path_query_array(elevation_profile, '$[*].ele_m')) FROM planned_routes r WHERE id = $1`, &s, got[1].TargetID)
	if s != "Ridge 2 | Dry paths | cycling | gravel_cycling | gravel | gpx | Ferry | [10, null, 30]" {
		t.Errorf("route = %s", s)
	}

	if a := e.saveRoutes(entry("1", 1))[0]; a.State != database.ImportCreated || a.Ignored {
		t.Errorf("the same once more: %+v", a)
	}

	// A second pass by another program, with the file written anew and in part with
	// another line.
	e.newAccess()
	file = e.upload(gpxFile("another export", course(1, 0)+course(3, 0.05)+course(5, 0)))
	if err := e.db.DeleteRoute(e.ctx, got[2].TargetID, e.user); err != nil {
		t.Fatal(err)
	}
	third := entry("3", 3)
	third.EvenIfSimilar = true
	again := e.saveRoutes(entry("1", 1), entry("2", 2), third)
	for i, want := range []struct {
		state   database.ImportState
		ignored bool
	}{{database.ImportCreated, true}, {database.ImportCreated, true}, {database.ImportDeleted, true}} {
		if a := again[i]; a.Err != nil || a.State != want.state || a.Ignored != want.ignored {
			t.Errorf("second pass, route %d: %+v, want %+v", i+1, a, want)
		}
	}
	if a := e.saveRoutes(entry("2", 1))[0]; a.State != database.ImportCreated || !a.Ignored {
		t.Errorf("another line of the same file: %+v", a)
	}
	if e.routes() != 2 {
		t.Errorf("%d routes", e.routes())
	}
}

func TestSaveRoutesLikeOthers(t *testing.T) {
	e := newEnv(t)
	entry := func(name string, lat, detour float64) RouteEntry {
		return RouteEntry{ExternalID: name, FileID: e.upload(gpxFile(name, course(lat, detour))), Title: name, Sport: "hiking"}
	}
	first := e.saveRoutes(entry("first", 1, 0))[0]
	wanted := func(r RouteEntry) RouteEntry { r.EvenIfSimilar = true; return r }
	got := e.saveRoutes(
		entry("same line", 1, 0), wanted(entry("same line on request", 1, 0)),
		entry("similar", 1.0003, 0), wanted(entry("similar on request", 1.0004, 0)),
		entry("new", 7, 0), entry("similar in the same call", 7.0003, 0), entry("same line in the same call", 7, 0))
	for i, want := range []database.ImportAcceptance{
		{State: database.ImportExists, TargetID: first.TargetID},
		{State: database.ImportExists, TargetID: first.TargetID},
		{State: database.ImportSimilar, SimilarID: first.TargetID},
		{State: database.ImportCreated, TargetID: got[3].TargetID},
		{State: database.ImportCreated, TargetID: got[4].TargetID},
		{State: database.ImportSimilar, SimilarID: got[4].TargetID},
		{State: database.ImportExists, TargetID: got[4].TargetID},
	} {
		if a := got[i]; a.Err != nil || a.State != want.State || a.TargetID != want.TargetID || a.SimilarID != want.SimilarID {
			t.Errorf("%s: %+v, want %+v", a.ExternalID, a, want)
		}
	}
	if e.routes() != 3 {
		t.Errorf("%d routes", e.routes())
	}
	// The limit of the user decides what is similar.
	e.exec(`UPDATE user_enrichment_settings SET route_duplicate_hausdorff_m = 10 WHERE user_id = $1`, e.user)
	if a := e.saveRoutes(entry("similar", 1.0006, 0))[0]; a.State != database.ImportCreated {
		t.Errorf("with a smaller limit: %+v", a)
	}
}

// What is wrong with one route does not stop the others.
func TestSaveRoutesSingleErrors(t *testing.T) {
	e := newEnv(t)
	good := e.upload(gpxFile("logbook", course(1, 0)))
	other := e.access
	e.newAccess()
	foreign, mine := good, e.upload(gpxFile("logbook", course(1, 0)))
	fine := RouteEntry{FileID: mine, Title: "Ridge", Sport: "hiking"}
	change := func(name string, f func(*RouteEntry)) RouteEntry {
		r := fine
		r.ExternalID = name
		f(&r)
		return r
	}
	got := e.saveRoutes(
		change("file of another access", func(r *RouteEntry) { r.FileID = foreign }),
		change("no file", func(r *RouteEntry) { r.FileID = "'" }),
		change("recording", func(r *RouteEntry) { r.FileID = e.upload([]byte(`<TrainingCenterDatabase/>`)) }),
		change("damaged", func(r *RouteEntry) { r.FileID = e.upload([]byte(`<gpx version="1.1"><rte>`)) }),
		change("title", func(r *RouteEntry) { r.Title = " " }),
		change("long title", func(r *RouteEntry) { r.Title = strings.Repeat("x", 2000) }),
		change("no sport", func(r *RouteEntry) { r.Sport = "" }),
		change("unknown sport", func(r *RouteEntry) { r.Sport = "sofa" }),
		change("unknown tag", func(r *RouteEntry) { r.TagIDs = []string{uuid.NewString()} }),
		change("good", func(*RouteEntry) {}),
		change("good", func(*RouteEntry) {}),
	)
	_, damaged := errors.AsType[*routing.GPXFileError](got[3].Err)
	if !damaged {
		t.Errorf("damaged: %+v", got[3])
	}
	for i, want := range []error{database.ErrAgentFileUnknown, database.ErrAgentFileUnknown, ErrNotGPX, got[3].Err, ErrRouteDetails, ErrRouteDetails,
		ErrRouteDetails, ErrRouteDetails, database.ErrGPXTags, nil, database.ErrImportEntryTwice} {
		if !errors.Is(got[i].Err, want) || (got[i].State == database.ImportCreated) != (want == nil) {
			t.Errorf("%s: %+v, want %v", got[i].ExternalID, got[i], want)
		}
	}
	// A file that served no route stays for a corrected entry.
	e.saveRoutes(change("corrected later", func(r *RouteEntry) { r.FileID, r.Title = e.upload(gpxFile("logbook", course(9, 0))), "a\x00b" }))
	var short int
	e.read(`SELECT count(*) FROM agent_files WHERE user_id = $1 AND expires_at < now() + interval '1 hour'`, &short, e.user)
	if short != 1 {
		t.Errorf("%d files count as used", short)
	}
	var rows int
	e.read(`SELECT count(*) FROM agent_import_origins WHERE user_id = $1`, &rows, e.user)
	if rows != 1 || e.routes() != 1 || other == e.access {
		t.Errorf("%d entries, %d routes", rows, e.routes())
	}
}

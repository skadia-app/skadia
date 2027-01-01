package komoot

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// deletedTourImport is an account of the service with three tours. The import works
// through the program's connections, owner prepares and inspects.
type deletedTourImport struct {
	*testing.T
	KomootImportParams
	ctx       context.Context
	owner     *pgxpool.Pool
	downloads []string
	serve     stubTransport
	routes    bool // import planned instead of recorded tours
}

func newDeletedTourImport(t *testing.T) *deletedTourImport {
	t.Helper()
	owner, user := testdb.Open(t), uuid.NewString()
	i := &deletedTourImport{T: t, owner: owner, ctx: dbaccount.As(t.Context(), user)}
	i.exec(`INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1, $2, $3, true, 'test')`,
		user, "tour-"+user, user+"@example.invalid")
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	svc := importer.NewService(db, nil, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineTour{}, Geocoder: offlineTour{}}
	t.Cleanup(svc.Close)
	i.KomootImportParams = KomootImportParams{DB: db, UserID: user, ImportService: svc}
	i.serve = pagedTours("tour_recorded", new(string), &i.downloads, "91", "93", "92")
	return i
}

func (i *deletedTourImport) exec(sql string, args ...any) {
	i.Helper()
	if _, err := i.owner.Exec(i.Context(), sql, args...); err != nil {
		i.Fatal(err)
	}
}

// run imports with the option and checks what it created, how often it names
// something as left out for the reason, and which of the tours it downloaded.
func (i *deletedTourImport) run(step string, include bool, created, leftOut int, reason string, downloads ...string) {
	i.Helper()
	p, client := i.KomootImportParams, testTourClient(i.serve)
	p.Options.IncludeDeleted = include
	i.downloads = nil
	run := (&ActivitiesImporter{Client: client}).Import
	if i.routes {
		run = (&RoutesImporter{Client: client}).Import
	}
	result, err := run(i.ctx, p)
	if err != nil || len(result.Errors) != 0 {
		i.Fatalf("%s: %+v, %v", step, result, err)
	}
	named := 0
	for _, note := range result.Review {
		if note.Reason != reason {
			i.Errorf("%s: note %+v", step, note)
		}
		named += note.Count
	}
	slices.Sort(i.downloads)
	if got := slices.Compact(i.downloads); result.Imported != created || named != leftOut || result.Skipped < leftOut || !slices.Equal(got, downloads) {
		i.Errorf("%s: created %d, skipped %d, left out %d, downloaded %v; want %d, %d or more, %d, %v",
			step, result.Imported, result.Skipped, named, got, created, leftOut, leftOut, downloads)
	}
}

func (i *deletedTourImport) remove(tours ...int64) {
	i.Helper()
	var ids []string
	if err := i.owner.QueryRow(i.Context(), `SELECT array_agg(id::text) FROM activities WHERE user_id = $1 AND komoot_tour_id = ANY($2)`,
		i.UserID, tours).Scan(&ids); err != nil || len(ids) != len(tours) {
		i.Fatalf("activities to delete = %v, %v", ids, err)
	}
	if _, err := i.DB.DeleteActivities(i.ctx, i.UserID, ids); err != nil {
		i.Fatal(err)
	}
}

func (i *deletedTourImport) unfinished() (pending int) {
	i.Helper()
	if err := i.owner.QueryRow(i.Context(), `SELECT count(*) FROM activities WHERE user_id = $1 AND import_pending_hash IS NOT NULL`, i.UserID).Scan(&pending); err != nil {
		i.Fatal(err)
	}
	return pending
}

func TestDeletedTourStaysDeleted(t *testing.T) {
	i := newDeletedTourImport(t)
	const reason = importutil.ReviewDeleted
	i.run("first import", false, 3, 0, reason, "91", "92", "93")
	i.remove(92, 93)
	i.run("deleted", false, 0, 2, reason, "91")
	i.run("once more", false, 0, 2, reason, "91")

	// The newest page is always read, so its tour is downloaded as well.
	i.run("wanted", true, 2, 0, reason, "91", "92", "93")
	i.run("there again", false, 0, 0, reason, "91")
	i.remove(92)
	i.run("deleted again", false, 0, 1, reason, "91")

	var history int
	if err := i.owner.QueryRow(t.Context(), `SELECT count(*) FROM import_log WHERE user_id = $1 AND skip_reason = 'deleted'`, i.UserID).Scan(&history); err != nil || history != 5 {
		t.Errorf("deletions in the history = %d, %v", history, err)
	}
}

// add stores the file of a tour as another way to import it does, moved by later.
func (i *deletedTourImport) add(tour string, later time.Duration) string {
	i.Helper()
	response, err := i.serve(httptest.NewRequest(http.MethodGet, "/tours/"+tour+".gpx", nil))
	if err != nil {
		i.Fatal(err)
	}
	file, err := io.ReadAll(response.Body)
	if err != nil {
		i.Fatal(err)
	}
	data, err := gpximport.ParseGPX(bytes.NewReader(file), "upload.gpx")
	if err != nil {
		i.Fatal(err)
	}
	if later != 0 {
		file = append(file, '\n')
		data.StartedAt, data.EndedAt = data.StartedAt.Add(later), data.EndedAt.Add(later)
		for n := range data.Streams {
			data.Streams[n].Time = data.Streams[n].Time.Add(later)
			data.Streams[n].Lat = new(*data.Streams[n].Lat + 1)
		}
	}
	added, err := i.ImportService.FinishActivity(i.ctx, i.UserID, data, file, "gpx", "upload.gpx", importer.ImportMetadata{SourcePlatform: "webui"})
	if err != nil || added.Status != "created" {
		i.Fatalf("upload: %+v, %v", added, err)
	}
	return added.ActivityID
}

// Once the recording is there again in any way, the import completes it like
// that of a tour that was never deleted.
func TestDeletedTourThatWasUploadedAgain(t *testing.T) {
	i := newDeletedTourImport(t)
	const reason = importutil.ReviewDeleted
	i.run("first import", false, 3, 0, reason, "91", "92", "93")
	i.remove(92, 93)
	id := i.add("92", 0)
	i.run("uploaded again", false, 0, 1, reason, "91", "92")
	var tour int64
	if err := i.owner.QueryRow(t.Context(), `SELECT COALESCE(komoot_tour_id, 0) FROM activities WHERE id = $1`, id).Scan(&tour); err != nil || tour != 92 {
		t.Errorf("tour of the uploaded activity = %d, %v", tour, err)
	}
	i.run("linked", false, 0, 1, reason, "91")
	i.remove(92)
	i.run("deleted again", false, 0, 2, reason, "91")

	// Another ride at that time only costs one look at the file.
	i.add("93", 30*time.Second)
	i.run("another ride", false, 0, 2, reason, "91", "93")
	i.run("another ride, once more", false, 0, 2, reason, "91")
}

// A server of an earlier version remembers the file but not the tour.
func TestTourDeletedByAnEarlierVersion(t *testing.T) {
	i := newDeletedTourImport(t)
	i.run("first import", false, 3, 0, importutil.ReviewDeleted, "91", "92", "93")
	i.remove(92)
	i.exec(`DELETE FROM deleted_recordings WHERE user_id = $1 AND file_hash LIKE 'komoot%'`, i.UserID)
	i.run("recognized by its file", false, 0, 1, importutil.ReviewDeleted, "91", "92")
	i.run("recognized by its ID", false, 0, 1, importutil.ReviewDeleted, "91")
}

// An interrupted import of a wanted tour is finished, whatever the next one is
// told about deleted activities.
func TestInterruptedImportOfAWantedTour(t *testing.T) {
	for name, change := range map[string]string{
		"linked":     `UPDATE activities SET import_pending_hash = file_hash WHERE user_id = $1 AND komoot_tour_id = 92`,
		"not linked": `UPDATE activities SET import_pending_hash = file_hash, komoot_tour_id = NULL WHERE user_id = $1 AND komoot_tour_id = 92`,
	} {
		t.Run(name, func(t *testing.T) {
			i := newDeletedTourImport(t)
			i.run("first import", false, 3, 0, importutil.ReviewDeleted, "91", "92", "93")
			i.remove(92)
			i.run("wanted", true, 1, 0, importutil.ReviewDeleted, "91", "92")
			i.exec(change, i.UserID)
			if i.unfinished() != 1 {
				t.Fatal("nothing is unfinished")
			}
			i.run("finished", false, 1, 0, importutil.ReviewDeleted, "91", "92")
			if pending := i.unfinished(); pending != 0 {
				t.Errorf("unfinished imports = %d", pending)
			}
		})
	}
}

// multisportTour answers with one tour of a ride and a run.
func multisportTour(t *testing.T, downloads *[]string) stubTransport {
	t.Helper()
	start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)
	fileID := mesgdef.NewFileId(nil)
	fileID.Type, fileID.TimeCreated = typedef.FileActivity, start
	messages := []proto.Message{fileID.ToMesg(nil)}
	for leg, sport := range []typedef.Sport{typedef.SportCycling, typedef.SportRunning} {
		at := start.Add(time.Duration(leg) * 40 * time.Second)
		for n := range 3 {
			r := mesgdef.NewRecord(nil)
			r.Timestamp, r.Distance = at.Add(time.Duration(n)*15*time.Second), uint32(n*5000)
			messages = append(messages, r.ToMesg(nil))
		}
		s := mesgdef.NewSession(nil)
		s.Sport, s.StartTime, s.Timestamp = sport, at, at.Add(30*time.Second)
		s.TotalElapsedTime, s.TotalTimerTime, s.TotalDistance = 30000, 30000, 10000
		messages = append(messages, s.ToMesg(nil))
	}
	var file bytes.Buffer
	if err := encoder.New(&file, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: messages}); err != nil {
		t.Fatal(err)
	}
	return func(r *http.Request) (*http.Response, error) {
		body := `{"_embedded":{"tours":[{"id":91,"type":"tour_recorded","name":"Brick","date":"2021-06-13T07:00:00Z","sport":"touringbicycle"}]},"page":{"totalPages":1}}`
		if strings.HasSuffix(r.URL.Path, ".fit") {
			*downloads = append(*downloads, strconv.Itoa(91))
			body = file.String()
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

func TestDeletedMultisportTour(t *testing.T) {
	removeWhere := func(condition string) func(*deletedTourImport) {
		return func(i *deletedTourImport) {
			i.Helper()
			var ids []string
			if err := i.owner.QueryRow(i.Context(), `SELECT array_agg(id::text) FROM activities WHERE user_id = $1 AND `+condition, i.UserID).Scan(&ids); err != nil {
				i.Fatal(err)
			}
			if _, err := i.DB.DeleteActivities(i.ctx, i.UserID, ids); err != nil {
				i.Fatal(err)
			}
		}
	}
	forget := func(i *deletedTourImport) {
		i.exec(`DELETE FROM deleted_recordings WHERE user_id = $1`, i.UserID)
	}
	for _, tc := range []struct {
		name      string
		change    []func(*deletedTourImport)
		reason    string   // of the next import
		downloads []string // of the next import
		later     []string // of the one after it
		restored  int      // activities that a wanted import creates
	}{
		{"with its legs", []func(*deletedTourImport){removeWhere("true")}, importutil.ReviewDeleted, nil, nil, 2},
		{"one leg", []func(*deletedTourImport){removeWhere("sport_type = 'running'")}, importutil.ReviewDeleted, []string{"91"}, []string{"91"}, 1},
		{"without its legs", []func(*deletedTourImport){removeWhere("parent_id IS NULL")}, importutil.ReviewDeleted, nil, nil, 0},
		{"without its legs, not remembered", []func(*deletedTourImport){removeWhere("parent_id IS NULL"), forget}, importutil.ReviewLegsKept, []string{"91"}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := newDeletedTourImport(t)
			i.serve = multisportTour(t, &i.downloads)
			i.run("first import", false, 2, 0, "", "91")
			for _, change := range tc.change {
				change(i)
			}
			i.run("deleted", false, 0, 1, tc.reason, tc.downloads...)
			i.run("once more", false, 0, 1, importutil.ReviewDeleted, tc.later...)
			kept := 0
			if tc.restored == 0 {
				kept = 1
			}
			i.run("wanted", true, tc.restored, kept, importutil.ReviewLegsKept, "91")
		})
	}
}

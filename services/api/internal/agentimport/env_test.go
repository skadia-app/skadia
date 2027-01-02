package agentimport

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

var morning = time.Date(2026, 5, 4, 8, 0, 0, 0, time.UTC)

// env is an account with an external access and a tag. The connections of db are
// strict, owner prepares and inspects.
type env struct {
	t            *testing.T
	ctx          context.Context
	owner        *pgxpool.Pool
	db           *database.DB
	user, access string
	tag          string
	files        shadowfs.ShadowFS
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, owner: testdb.Open(t), user: uuid.NewString()}
	e.exec(`INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1, $2, $2 || '@example.com', true, 'test')`, e.user, "import-"+e.user[:8])
	t.Cleanup(func() { _, _ = e.owner.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, e.user) })
	e.ctx = dbaccount.As(t.Context(), e.user)
	e.db = e.process()
	e.exec(`INSERT INTO tags (user_id, name) VALUES ($1, 'Ferry')`, e.user)
	e.read(`SELECT id::text FROM tags WHERE user_id = $1 AND name = 'Ferry'`, &e.tag, e.user)
	e.newAccess()
	return e
}

// process returns the database connections of another process.
func (e *env) process(observers ...pgx.QueryTracer) *database.DB {
	pool, accounts := strict.Open(e.t, observers...)
	return &database.DB{Pool: pool, Accounts: accounts}
}

func (e *env) newAccess() {
	e.t.Helper()
	random := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	access, err := e.db.CreateExternalAccess(e.ctx, "Agent", []string{"activities"}, database.NewAPIKey{UserID: e.user, Prefix: "ska_" + random[:8], Hash: random})
	if err != nil {
		e.t.Fatal(err)
	}
	e.access = access.ID
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.owner.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read(sql string, into any, args ...any) {
	e.t.Helper()
	if err := e.owner.QueryRow(e.t.Context(), sql, args...).Scan(into); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) activities() (n int) {
	e.t.Helper()
	e.read(`SELECT count(*) FROM activities WHERE user_id = $1`, &n, e.user)
	return n
}

// upload hands over a file and returns its ID.
func (e *env) upload(content []byte) string {
	e.t.Helper()
	file, err := StoreFile(e.ctx, e.db, e.user, e.access, func(string, int) database.ImportRight { return nil }, content)
	if err != nil {
		e.t.Fatal(err)
	}
	return file.ID
}

// offer hands over a recording as an entry.
func (e *env) offer(name string, content []byte, details database.ImportDetails) database.ImportAcceptance {
	e.t.Helper()
	entry := database.ImportEntry{ExternalID: name, FileID: e.upload(content), Details: details}
	var got []database.ImportAcceptance
	if err := e.db.WithUserTx(e.ctx, e.user, func(tx pgx.Tx) (err error) {
		got, err = database.AcceptRecordingsTx(e.ctx, tx, e.user, e.access, "logbook", []database.ImportEntry{entry})
		return err
	}); err != nil || got[0].Err != nil {
		e.t.Fatal(err, got)
	}
	return got[0]
}

type noWeather struct{}

func (noWeather) FetchReadings(context.Context, []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	return nil, nil
}

type noPlaces struct{}

func (noPlaces) Reverse(context.Context, *database.DB, string, enrichment.Spot) (*enrichment.GeoResult, error) {
	return nil, nil
}

// recordings returns the importer of a process.
func (e *env) recordings(db *database.DB) Recordings {
	service := importer.NewService(db, nil, nil)
	service.Stage1Deps = &enrichment.Stage1Deps{Weather: noWeather{}, Geocoder: noPlaces{}}
	e.t.Cleanup(service.Close)
	return Recordings{DB: db, Service: service, Files: e.files, ReadTime: time.Minute}
}

func (e *env) run() RunResult {
	e.t.Helper()
	result, err := e.recordings(e.db).Run(e.ctx, e.user, time.Now().Add(time.Hour), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return result
}

func (e *env) status(name string) database.ImportStatus {
	e.t.Helper()
	known, err := database.ImportStatuses(e.ctx, e.db.Pool, e.user, database.ImportRecording, "logbook", []string{name})
	if err != nil {
		e.t.Fatal(err)
	}
	return known[name]
}

// imported hands over a recording, runs the import and expects the state.
func (e *env) imported(name string, content []byte, details database.ImportDetails, want database.ImportState) database.ImportStatus {
	e.t.Helper()
	e.offer(name, content, details)
	e.run()
	got := e.status(name)
	if got.State != want {
		e.t.Errorf("%s: %+v, want %s", name, got, want)
	}
	return got
}

// ride is a GPX recording of ten minutes. Another creator makes another file of the
// same recording.
func ride(start time.Time, creator string) []byte {
	return gpxFile(creator, rideTrack(start, true))
}

func gpxFile(creator, tracks string) []byte {
	return fmt.Appendf(nil, `<?xml version="1.0"?><gpx version="1.1" creator="%s" xmlns="http://www.topografix.com/GPX/1/1">%s</gpx>`, creator, tracks)
}

func rideTrack(start time.Time, timed bool) string {
	var b strings.Builder
	b.WriteString(`<trk><name>Name in the file</name><type>cycling</type><trkseg>`)
	for i := range 61 {
		fmt.Fprintf(&b, `<trkpt lat="%.6f" lon="2.000000"><ele>%d</ele>`, 1+float64(i)*0.0005, 100+i)
		if timed {
			fmt.Fprintf(&b, `<time>%s</time>`, start.Add(time.Duration(i)*10*time.Second).Format(time.RFC3339))
		}
		b.WriteString(`</trkpt>`)
	}
	b.WriteString(`</trkseg></trk>`)
	return b.String()
}

// fitFile is a FIT recording without GPS that has a session of ten minutes for each
// sport, with a pause of two minutes between them. serial makes another file of the
// same recording.
func fitFile(t testing.TB, start time.Time, serial uint32, sports ...typedef.Sport) []byte {
	t.Helper()
	id := mesgdef.NewFileId(nil)
	id.Type, id.Manufacturer, id.SerialNumber, id.TimeCreated = typedef.FileActivity, typedef.ManufacturerDevelopment, serial, start
	messages := []proto.Message{id.ToMesg(nil)}
	at := start
	for _, sport := range sports {
		for i := range uint32(61) {
			record := mesgdef.NewRecord(nil)
			record.Timestamp, record.Distance, record.HeartRate = at.Add(time.Duration(i)*10*time.Second), i*5000, 120
			messages = append(messages, record.ToMesg(nil))
		}
		session := mesgdef.NewSession(nil)
		session.Sport, session.StartTime, session.Timestamp = sport, at, at.Add(10*time.Minute)
		session.TotalElapsedTime, session.TotalTimerTime, session.TotalDistance = 600_000, 600_000, 300_000
		messages = append(messages, session.ToMesg(nil))
		at = at.Add(12 * time.Minute)
	}
	return encodeFIT(t, messages)
}

func encodeFIT(t testing.TB, messages []proto.Message) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := encoder.New(&b).Encode(&proto.FIT{Messages: messages}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

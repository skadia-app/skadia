package handler

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// reimportTestShadowFS serves original files from memory. Only Get is used by
// the re-import; the embedded nil interface makes any other call fail loudly.
type reimportTestShadowFS struct {
	shadowfs.ShadowFS
	mu    *sync.Mutex
	blobs map[string][]byte
}

func (m reimportTestShadowFS) Get(_ context.Context, _, fileID string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	blob, ok := m.blobs[fileID]
	if !ok {
		return nil, fmt.Errorf("file %s not found", fileID)
	}
	return io.NopCloser(bytes.NewReader(blob)), nil
}

// store registers an original file: the blob in memory and a user_files row
// so activities.file_id can reference it.
func (m reimportTestShadowFS) store(t *testing.T, pool *pgxpool.Pool, userID string, data []byte) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path,
			 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
		VALUES ($1, $2, 'activity', 'local', $3, 'application/octet-stream', 'synthetic.fit', $4, false, false, 'active')`,
		id, userID, "/synthetic/"+id, len(data)); err != nil {
		t.Fatalf("insert user file: %v", err)
	}
	m.mu.Lock()
	m.blobs[id] = data
	m.mu.Unlock()
	return id
}

type reimportFixture struct {
	pool    *pgxpool.Pool
	h       *Handler
	fs      reimportTestShadowFS
	inval   *event.FakeInvalidator
	userID  string
	temp    string // synthetic scaled field: uint16, scale 100, field number 1
	extra   string // synthetic unscaled field: uint16, field number 2
	base    time.Time
	created time.Time
}

func newReimportFixture(t *testing.T) reimportFixture {
	t.Helper()
	pool := fusionTestPool(t)
	fs := reimportTestShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}}
	inval := &event.FakeInvalidator{}
	h := newTestHandler(t, pool)
	h.ShadowFS = fs
	h.AnalyticsInvalidator = inval
	userID := insertTestUser(t, pool)

	appID := make([]byte, 16)
	if _, err := rand.Read(appID); err != nil {
		t.Fatalf("random application id: %v", err)
	}
	temp := "synthetic_temp_" + randomHex(4)
	// Stored as the importer stores the definition: uint16 (base type 132), scale 100.
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO developer_field_definitions
		    (application_id, developer_data_index, field_definition_number, field_name, fit_base_type, scale)
		VALUES ($1, 0, 1, $2, 132, 100)`, appID, temp); err != nil {
		t.Fatalf("insert field definition: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM developer_field_definitions WHERE application_id = $1`, appID)
	})
	return reimportFixture{
		pool: pool, h: h, fs: fs, inval: inval, userID: userID, temp: temp,
		extra:   "synthetic_extra_" + randomHex(4),
		base:    time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC),
		created: time.Date(2026, 1, 10, 10, 0, 0, 0, time.UTC),
	}
}

// fitRecord is one record of a synthetic FIT file: developer field values by
// field number (1 temp, 2 extra, 3 running_smoothness, 4 glucose).
type fitRecord map[uint8]proto.Value

// fitFile encodes a synthetic FIT activity, one record per second. sessionVO2
// > 0 adds an estimated_vo2_max session developer field (uint16, scale 10).
func (f reimportFixture) fitFile(t *testing.T, records []fitRecord, sessionVO2 uint16) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = f.base

	ddi := mesgdef.NewDeveloperDataId(nil)
	ddi.DeveloperDataIndex = 0
	ddi.ApplicationId = []byte("synthetic-app-01")

	desc := func(num uint8, name string, base basetype.BaseType, scale uint8) proto.Message {
		fd := mesgdef.NewFieldDescription(nil)
		fd.DeveloperDataIndex = 0
		fd.FieldDefinitionNumber = num
		fd.FieldName = []string{name}
		fd.FitBaseTypeId = base
		fd.Scale = scale
		return fd.ToMesg(nil)
	}
	msgs := []proto.Message{fileID.ToMesg(nil), ddi.ToMesg(nil),
		desc(1, f.temp, basetype.Uint16, 100),
		desc(2, f.extra, basetype.Uint16, basetype.Uint8Invalid),
		desc(3, "running_smoothness", basetype.Uint8, basetype.Uint8Invalid),
		desc(4, "glucose", basetype.Uint16, basetype.Uint8Invalid),
		desc(9, "estimated_vo2_max", basetype.Uint16, 10),
	}
	for i, r := range records {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = f.base.Add(time.Duration(i) * time.Second)
		rec.HeartRate = 140
		var dfs []proto.DeveloperField
		for _, num := range []uint8{1, 2, 3, 4} {
			if v, ok := r[num]; ok {
				dfs = append(dfs, proto.DeveloperField{DeveloperDataIndex: 0, Num: num, Value: v})
			}
		}
		rec.SetDeveloperFields(dfs...)
		msgs = append(msgs, rec.ToMesg(nil))
	}
	sess := mesgdef.NewSession(nil)
	sess.Sport = typedef.SportRunning
	sess.StartTime = f.base
	sess.Timestamp = f.base.Add(time.Hour)
	sess.TotalElapsedTime = 3_600_000
	sess.TotalTimerTime = 3_600_000
	if sessionVO2 > 0 {
		sess.SetDeveloperFields(proto.DeveloperField{DeveloperDataIndex: 0, Num: 9, Value: proto.Uint16(sessionVO2)})
	}
	act := mesgdef.NewActivity(nil)
	act.Timestamp = f.base.Add(time.Hour)
	act.NumSessions = 1
	act.Type = typedef.ActivityManual
	msgs = append(msgs, sess.ToMesg(nil), act.ToMesg(nil))

	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode FIT: %v", err)
	}
	return buf.Bytes()
}

// tempFile is a FIT file with only the scaled temp field.
func (f reimportFixture) tempFile(t *testing.T, raw ...uint16) []byte {
	t.Helper()
	records := make([]fitRecord, len(raw))
	for i, v := range raw {
		records[i] = fitRecord{1: proto.Uint16(v)}
	}
	return f.fitFile(t, records, 0)
}

// storedRow is a stream row as an earlier import stored it.
type storedRow struct {
	Offset    int    // seconds after base
	Fields    string // developer_fields JSON, "" for NULL
	Smooth    *float64
	Glucose   *float64
	HeartRate int
}

type activityOpts struct {
	file      []byte
	format    string
	createdAt *time.Time
	suuntoVO2 *float64
}

// activity inserts an activity with stored stream rows and, optionally, its
// original file.
func (f reimportFixture) activity(t *testing.T, opts activityOpts, rows ...storedRow) string {
	t.Helper()
	ctx := context.Background()
	var fileID *string
	if opts.file != nil {
		id := f.fs.store(t, f.pool, f.userID, opts.file)
		fileID = &id
	}
	format := opts.format
	if format == "" {
		format = "fit"
	}
	created := f.created
	if opts.createdAt != nil {
		created = *opts.createdAt
	}
	activityID := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, file_id, original_file_format,
		                        original_filename, created_at, suunto_vo2max)
		VALUES ($1, $2, 'running', $3, $4, $5, 'synthetic.fit', $6, $7)`,
		activityID, f.userID, f.base, fileID, format, created, opts.suuntoVO2); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	for _, r := range rows {
		var fields *string
		if r.Fields != "" {
			fields = &r.Fields
		}
		hr := r.HeartRate
		if hr == 0 {
			hr = 141
		}
		if _, err := f.pool.Exec(ctx, `
			INSERT INTO activity_streams (activity_id, time, heart_rate, altitude_m, developer_fields,
			                              running_smoothness_pct, glucose_mg_dl)
			VALUES ($1, $2, $3, 512.5, $4::jsonb, $5, $6)`,
			activityID, f.base.Add(time.Duration(r.Offset)*time.Second), hr, fields, r.Smooth, r.Glucose); err != nil {
			t.Fatalf("insert stream row: %v", err)
		}
	}
	return activityID
}

// tempJSON renders {"<temp>": v} plus optional extra members.
func (f reimportFixture) tempJSON(v string, extra ...string) string {
	members := append([]string{`"` + f.temp + `": ` + v}, extra...)
	return "{" + strings.Join(members, ", ") + "}"
}

type gotRow struct {
	Offset   int
	Fields   string // without marker; "NULL" when empty
	Format   string // marker value, "" when absent
	HR       int
	Altitude float64
	Smooth   string
	Glucose  string
}

func (f reimportFixture) rows(t *testing.T, activityID string) []gotRow {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `
		SELECT extract(epoch FROM time - $2)::int,
		       COALESCE((developer_fields - $3::text)::text, 'NULL'),
		       COALESCE(developer_fields ->> $3, ''),
		       heart_rate, altitude_m,
		       COALESCE(running_smoothness_pct::text, 'NULL'), COALESCE(glucose_mg_dl::text, 'NULL')
		FROM activity_streams WHERE activity_id = $1
		ORDER BY time, developer_fields IS NULL, developer_fields::text, heart_rate NULLS FIRST`,
		activityID, f.base, model.DeveloperFieldsFormatKey)
	if err != nil {
		t.Fatalf("read stream rows: %v", err)
	}
	defer rows.Close()
	var out []gotRow
	for rows.Next() {
		var r gotRow
		if err := rows.Scan(&r.Offset, &r.Fields, &r.Format, &r.HR, &r.Altitude, &r.Smooth, &r.Glucose); err != nil {
			t.Fatalf("scan stream row: %v", err)
		}
		out = append(out, r)
	}
	return out
}

func (f reimportFixture) canonical(t *testing.T, j string) string {
	t.Helper()
	var s string
	if err := f.pool.QueryRow(context.Background(), `SELECT $1::jsonb::text`, j).Scan(&s); err != nil {
		t.Fatalf("canonicalize %s: %v", j, err)
	}
	return s
}

func (f reimportFixture) candidates(t *testing.T, filter database.DeveloperFieldReimportFilter) map[string]bool {
	t.Helper()
	list, err := f.h.DB.ListDeveloperFieldReimportCandidates(context.Background(), filter)
	if err != nil {
		t.Fatalf("list candidates: %v", err)
	}
	out := map[string]bool{}
	for _, c := range list {
		out[c.ActivityID] = true
	}
	return out
}

func (f reimportFixture) reimport(t *testing.T, activityID string) (developerFieldReimportResult, error) {
	t.Helper()
	return f.h.reimportActivityDeveloperFields(context.Background(),
		database.DeveloperFieldReimportCandidate{ActivityID: activityID, UserID: f.userID})
}

func (f reimportFixture) mustReimport(t *testing.T, activityID string) developerFieldReimportResult {
	t.Helper()
	res, err := f.reimport(t, activityID)
	if err != nil {
		t.Fatalf("reimport %s: %v", activityID, err)
	}
	return res
}

func assertRows(t *testing.T, stage string, got, want []gotRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d rows, want %d:\n got %+v", stage, len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s: row %d\n got %+v\nwant %+v", stage, i, got[i], want[i])
		}
	}
}

// TestDeveloperFieldReimport_RewritesUnmarkedActivity covers the main path:
// a legacy activity with its original file gets the importer's scaled values
// and the marker, other columns stay as stored, and a second pass has no work.
// Requires TEST_DATABASE_URL to be set.
func TestDeveloperFieldReimport_RewritesUnmarkedActivity(t *testing.T) {
	f := newReimportFixture(t)
	id := f.activity(t, activityOpts{file: f.tempFile(t, 3302, 3310, 3325)},
		storedRow{Offset: 0, Fields: f.tempJSON("3302")},
		storedRow{Offset: 1, Fields: f.tempJSON("3310")},
		storedRow{Offset: 2, Fields: f.tempJSON("3325")})

	if !f.candidates(t, database.DeveloperFieldReimportFilter{UserID: f.userID})[id] {
		t.Fatal("legacy activity is not a candidate (scoped search)")
	}
	if !f.candidates(t, database.DeveloperFieldReimportFilter{})[id] {
		t.Fatal("legacy activity is not a candidate (full search)")
	}
	if res := f.mustReimport(t, id); res.Rewritten != 3 || res.Unmatched != 0 {
		t.Fatalf("result = %+v, want 3 rewritten", res)
	}
	// heart_rate and altitude keep the stored (edited/corrected) values.
	want := []gotRow{
		{0, f.canonical(t, f.tempJSON("33.02")), "1", 141, 512.5, "NULL", "NULL"},
		{1, f.canonical(t, f.tempJSON("33.1")), "1", 141, 512.5, "NULL", "NULL"},
		{2, f.canonical(t, f.tempJSON("33.25")), "1", 141, 512.5, "NULL", "NULL"},
	}
	assertRows(t, "after reimport", f.rows(t, id), want)

	if f.candidates(t, database.DeveloperFieldReimportFilter{UserID: f.userID})[id] {
		t.Error("reimported activity is still a candidate")
	}
	if res := f.mustReimport(t, id); res.Rewritten != 0 {
		t.Fatalf("second reimport rewrote %d rows, want 0", res.Rewritten)
	}
	assertRows(t, "after second reimport", f.rows(t, id), want)
}

// TestDeveloperFieldReimport_DuplicateTimestamps verifies that every unmarked
// copy of a timestamp that holds developer fields gets the file point: lossless
// duplicates/complements collapse via copyStreams's lossless guard, while
// genuine non-nil conflicting rows (differing heart_rate) are both rewritten
// and preserved untouched. Requires TEST_DATABASE_URL to be set.
func TestDeveloperFieldReimport_DuplicateTimestamps(t *testing.T) {
	f := newReimportFixture(t)
	id := f.activity(t, activityOpts{file: f.tempFile(t, 3302, 3310, 3325)},
		storedRow{Offset: 0, Fields: f.tempJSON("3302")},
		storedRow{Offset: 0},
		storedRow{Offset: 1, Fields: f.tempJSON("3310")},
		storedRow{Offset: 1, Fields: f.tempJSON("3310")},
		storedRow{Offset: 2, Fields: f.tempJSON("3325"), HeartRate: 141},
		storedRow{Offset: 2, Fields: f.tempJSON("3325"), HeartRate: 165})

	if res := f.mustReimport(t, id); res.Rewritten != 5 {
		t.Fatalf("result = %+v, want 5 rewritten", res)
	}
	assertRows(t, "after reimport", f.rows(t, id), []gotRow{
		{0, f.canonical(t, f.tempJSON("33.02")), "1", 141, 512.5, "NULL", "NULL"},
		{1, f.canonical(t, f.tempJSON("33.1")), "1", 141, 512.5, "NULL", "NULL"},
		{2, f.canonical(t, f.tempJSON("33.25")), "1", 141, 512.5, "NULL", "NULL"},
		{2, f.canonical(t, f.tempJSON("33.25")), "1", 165, 512.5, "NULL", "NULL"},
	})
}

// TestDeveloperFieldReimport_DerivedColumns verifies that promoted columns are
// set from the file as a fresh import sets them, and cleared when a fresh
// import leaves them empty. Requires TEST_DATABASE_URL to be set.
func TestDeveloperFieldReimport_DerivedColumns(t *testing.T) {
	f := newReimportFixture(t)
	file := f.fitFile(t, []fitRecord{{
		3: proto.Uint8(87),
		4: proto.Uint16(basetype.Uint16Invalid), // a fresh import does not promote the sentinel
	}}, 0)
	stale := 99.0
	id := f.activity(t, activityOpts{file: file},
		storedRow{Offset: 0, Fields: `{"running_smoothness": 87, "glucose": 65535}`, Glucose: &stale})

	if !f.candidates(t, database.DeveloperFieldReimportFilter{UserID: f.userID})[id] {
		t.Fatal("activity with an unpromoted integer field is not a candidate")
	}
	f.mustReimport(t, id)
	assertRows(t, "after reimport", f.rows(t, id), []gotRow{
		{0, f.canonical(t, `{"running_smoothness": 87, "glucose": 65535}`), "1", 141, 512.5, "87", "NULL"},
	})
}

// TestDeveloperFieldReimport_MixedMarkedRows verifies that rows that already
// carry the marker stay as stored. Requires TEST_DATABASE_URL to be set.
func TestDeveloperFieldReimport_MixedMarkedRows(t *testing.T) {
	f := newReimportFixture(t)
	marked := `{"` + f.temp + `": 12.5, "` + model.DeveloperFieldsFormatKey + `": 1}`
	id := f.activity(t, activityOpts{file: f.tempFile(t, 3302, 3310)},
		storedRow{Offset: 0, Fields: f.tempJSON("3302")},
		storedRow{Offset: 1, Fields: marked})

	if res := f.mustReimport(t, id); res.Rewritten != 1 {
		t.Fatalf("result = %+v, want 1 rewritten", res)
	}
	assertRows(t, "after reimport", f.rows(t, id), []gotRow{
		{0, f.canonical(t, f.tempJSON("33.02")), "1", 141, 512.5, "NULL", "NULL"},
		{1, f.canonical(t, f.tempJSON("12.5")), "1", 141, 512.5, "NULL", "NULL"},
	})
}

// TestDeveloperFieldReimport_KeepsStoredFieldSet verifies that only fields the
// row already holds are written (a merged file may carry more), that numeric
// keys of older imports become field names as on a fresh import, and that
// rows without a file point stay unchanged. Requires TEST_DATABASE_URL.
func TestDeveloperFieldReimport_KeepsStoredFieldSet(t *testing.T) {
	f := newReimportFixture(t)
	file := f.fitFile(t, []fitRecord{
		{1: proto.Uint16(3302), 2: proto.Uint16(7)},
		{1: proto.Uint16(3310), 2: proto.Uint16(8)},
	}, 0)
	id := f.activity(t, activityOpts{file: file},
		storedRow{Offset: 0, Fields: f.tempJSON("3302")},
		storedRow{Offset: 1, Fields: `{"1": 3310}`},
		storedRow{Offset: 30, Fields: f.tempJSON("999")})

	res := f.mustReimport(t, id)
	if res.Rewritten != 2 || res.Unmatched != 1 {
		t.Fatalf("result = %+v, want 2 rewritten, 1 unmatched", res)
	}
	assertRows(t, "after reimport", f.rows(t, id), []gotRow{
		{0, f.canonical(t, f.tempJSON("33.02")), "1", 141, 512.5, "NULL", "NULL"},
		{1, f.canonical(t, f.tempJSON("33.1")), "1", 141, 512.5, "NULL", "NULL"},
		{30, f.canonical(t, f.tempJSON("999")), "", 141, 512.5, "NULL", "NULL"},
	})
}

// TestDeveloperFieldReimport_Failures covers the permanent failure reasons;
// none of them changes data. Requires TEST_DATABASE_URL to be set.
func TestDeveloperFieldReimport_Failures(t *testing.T) {
	f := newReimportFixture(t)
	legacy := storedRow{Offset: 0, Fields: f.tempJSON("3302")}
	wantLegacy := []gotRow{{0, f.canonical(t, f.tempJSON("3302")), "", 141, 512.5, "NULL", "NULL"}}

	cases := []struct {
		name   string
		id     string
		reason string
		owner  string
		setup  func()
	}{
		{name: "no original file", id: f.activity(t, activityOpts{}, legacy), reason: reimportReasonNoFile},
		{name: "unparsable file", id: f.activity(t, activityOpts{file: []byte("not a FIT file")}, legacy), reason: reimportReasonParse},
		{name: "not a FIT file", id: f.activity(t, activityOpts{file: []byte("<gpx/>"), format: "gpx"}, legacy), reason: reimportReasonNotFIT},
		{name: "owner changed", id: f.activity(t, activityOpts{file: f.tempFile(t, 3302)}, legacy),
			reason: reimportReasonOwnerChanged, owner: uuid.NewString()},
		{name: "panic", id: f.activity(t, activityOpts{file: f.tempFile(t, 3302)}, legacy), reason: reimportReasonPanic,
			setup: func() {
				previous := reimportParseFIT
				reimportParseFIT = func(io.Reader, string) (*model.ActivityData, error) { panic("synthetic parser panic") }
				t.Cleanup(func() { reimportParseFIT = previous })
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup()
			}
			owner := f.userID
			if tc.owner != "" {
				owner = tc.owner
			}
			_, err := f.h.reimportActivityDeveloperFields(context.Background(),
				database.DeveloperFieldReimportCandidate{ActivityID: tc.id, UserID: owner})
			var rerr *reimportError
			if !errors.As(err, &rerr) || rerr.reason != tc.reason || !rerr.permanent {
				t.Fatalf("err = %v, want permanent %s", err, tc.reason)
			}
			assertRows(t, tc.name, f.rows(t, tc.id), wantLegacy)
		})
	}
}

type capturedLogs struct {
	mu    sync.Mutex
	lines []string
}

func (c *capturedLogs) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, string(p))
	return len(p), nil
}

func (c *capturedLogs) contains(parts ...string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, l := range c.lines {
		all := true
		for _, p := range parts {
			all = all && strings.Contains(l, p)
		}
		if all {
			return true
		}
	}
	return false
}

func (c *capturedLogs) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = nil
}

func (c *capturedLogs) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, "")
}

// runFixture prepares a job run limited to the fixture user: no recorded pass,
// no pacing, captured logs.
func (f reimportFixture) runFixture(t *testing.T) (*capturedLogs, database.DeveloperFieldReimportFilter) {
	t.Helper()
	const settingKey = "maintenance.developer_fields_reimport"
	reset := func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = $1`, settingKey)
	}
	reset()
	t.Cleanup(reset)

	previousPause := reimportPause
	reimportPause = func(ctx context.Context) error { return ctx.Err() }
	t.Cleanup(func() { reimportPause = previousPause })

	logs := &capturedLogs{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs, database.DeveloperFieldReimportFilter{UserID: f.userID}
}

func (f reimportFixture) completedAt(t *testing.T) *time.Time {
	t.Helper()
	at, err := f.h.DB.DeveloperFieldReimportCompletedAt(context.Background())
	if err != nil {
		t.Fatalf("read reimport state: %v", err)
	}
	return at
}

// TestRunDeveloperFieldReimport_Pass runs the job: candidates are rewritten,
// Suunto columns take the session values, failures are logged with their
// activity ID and left unchanged, analytics are invalidated, the pass is
// recorded, and a later start only looks at activities created since.
// Requires TEST_DATABASE_URL to be set.
func TestRunDeveloperFieldReimport_Pass(t *testing.T) {
	f := newReimportFixture(t)
	f.h.DB.Pool, f.h.DB.Accounts = strict.Open(t)
	ctx := context.Background()
	logs, filter := f.runFixture(t)

	rawVO2 := 540.0 // raw value an earlier backfill wrote
	rewritten := f.activity(t, activityOpts{
		file:      f.fitFile(t, []fitRecord{{1: proto.Uint16(3302)}}, 540),
		suuntoVO2: &rawVO2,
	}, storedRow{Offset: 0, Fields: f.tempJSON("3302")})
	noFile := f.activity(t, activityOpts{}, storedRow{Offset: 0, Fields: f.tempJSON("3302")})

	if err := f.h.runDeveloperFieldReimport(ctx, filter); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if rows := f.rows(t, rewritten); len(rows) != 1 || rows[0].Format != "1" {
		t.Errorf("activity with file not rewritten: %+v", rows)
	}
	var vo2 *float64
	if err := f.pool.QueryRow(ctx, `SELECT suunto_vo2max::float8 FROM activities WHERE id = $1`, rewritten).Scan(&vo2); err != nil {
		t.Fatalf("read suunto_vo2max: %v", err)
	}
	if vo2 == nil || *vo2 != 54 {
		t.Errorf("suunto_vo2max = %v, want 54 from the session", vo2)
	}
	if rows := f.rows(t, noFile); len(rows) != 1 || rows[0].Format != "" {
		t.Errorf("activity without file changed: %+v", rows)
	}
	if !logs.contains("left unchanged", "activity_id="+noFile, "reason="+reimportReasonNoFile) {
		t.Errorf("activity without file not logged; logs:\n%s", logs)
	}
	if !logs.contains("developer field reimport complete", "rewritten=1", "failed_"+reimportReasonNoFile+"=1") {
		t.Errorf("completion log without counters; logs:\n%s", logs)
	}
	if calls := f.inval.CallsCopy(); len(calls) != 1 || calls[0] != f.userID {
		t.Errorf("analytics invalidations = %v, want [%s]", calls, f.userID)
	}
	first := f.completedAt(t)
	if first == nil {
		t.Fatal("pass not recorded")
	}

	// A later start only searches activities created since the recorded pass:
	// the old activity without file is not retried, a new legacy one is found.
	now := time.Now()
	later := f.activity(t, activityOpts{file: f.tempFile(t, 3302), createdAt: &now},
		storedRow{Offset: 0, Fields: f.tempJSON("3302")})
	logs.reset()
	if err := f.h.runDeveloperFieldReimport(ctx, filter); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if logs.contains("activity_id=" + noFile) {
		t.Errorf("second run retried an old activity; logs:\n%s", logs)
	}
	if rows := f.rows(t, later); len(rows) != 1 || rows[0].Format != "1" {
		t.Errorf("activity created after the pass not rewritten: %+v", rows)
	}
	if second := f.completedAt(t); second == nil || !second.After(*first) {
		t.Errorf("second pass not recorded: %v (first %v)", second, first)
	}
}

// A pass whose release statement fails must not leave its lock on a
// connection that went back to the pool.
func TestRunDeveloperFieldReimport_FreesItsLockAfterAFailedRelease(t *testing.T) {
	f := newReimportFixture(t)
	_, filter := f.runFixture(t)
	f.h.DB = &database.DB{Pool: testdb.OpenFailing(t, "pg_advisory_unlock")}

	if err := f.h.runDeveloperFieldReimport(context.Background(), filter); err != nil {
		t.Fatalf("run: %v", err)
	}
	// The pass held the lock: it was recorded.
	if f.completedAt(t) == nil {
		t.Fatal("pass not recorded")
	}
	testdb.WaitAdvisoryLockFree(t, f.pool, database.LockDeveloperFieldReimport)
}

// TestRunDeveloperFieldReimport_NotRecorded covers runs that must not record
// the pass: another instance holds the lock, the run is canceled, every
// candidate fails for the same reason. Requires TEST_DATABASE_URL to be set.
func TestRunDeveloperFieldReimport_NotRecorded(t *testing.T) {
	f := newReimportFixture(t)
	ctx := context.Background()
	_, filter := f.runFixture(t)
	legacy := storedRow{Offset: 0, Fields: f.tempJSON("3302")}

	t.Run("lock held elsewhere", func(t *testing.T) {
		id := f.activity(t, activityOpts{file: f.tempFile(t, 3302)}, legacy)
		conn, err := f.pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		defer conn.Release()
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, database.LockDeveloperFieldReimport); err != nil {
			t.Fatalf("take lock: %v", err)
		}
		defer func() { _, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, database.LockDeveloperFieldReimport) }()

		if err := f.h.runDeveloperFieldReimport(ctx, filter); err != nil {
			t.Fatalf("run: %v", err)
		}
		if f.completedAt(t) != nil {
			t.Error("pass recorded although another instance holds the lock")
		}
		if rows := f.rows(t, id); rows[0].Format != "" {
			t.Error("activity rewritten although another instance holds the lock")
		}
		_ = f.mustReimport(t, id) // leave no candidate for the next subtests
	})

	t.Run("canceled", func(t *testing.T) {
		a := f.activity(t, activityOpts{file: f.tempFile(t, 3302)}, legacy)
		b := f.activity(t, activityOpts{file: f.tempFile(t, 3302)}, legacy)
		runCtx, cancel := context.WithCancel(ctx)
		previous := reimportPause
		reimportPause = func(context.Context) error { cancel(); return context.Canceled }
		defer func() { reimportPause = previous }()

		if err := f.h.runDeveloperFieldReimport(runCtx, filter); !errors.Is(err, context.Canceled) {
			t.Fatalf("run = %v, want context.Canceled", err)
		}
		if f.completedAt(t) != nil {
			t.Error("canceled pass recorded")
		}
		_ = f.mustReimport(t, a)
		_ = f.mustReimport(t, b)
	})

	t.Run("all candidates fail for the same reason", func(t *testing.T) {
		f.activity(t, activityOpts{}, legacy)
		f.activity(t, activityOpts{}, legacy)
		if err := f.h.runDeveloperFieldReimport(ctx, filter); err != nil {
			t.Fatalf("run: %v", err)
		}
		if f.completedAt(t) != nil {
			t.Error("pass recorded although every candidate failed for the same reason")
		}
	})
}

func TestRunDeveloperFieldReimport_ColumnFailureKeepsMarker(t *testing.T) {
	f := newReimportFixture(t)
	f.h.DB.Pool, f.h.DB.Accounts = strict.Open(t, testdb.FailQueries("WITH possibly_raw AS"))
	logs, filter := f.runFixture(t)
	id := f.activity(t, activityOpts{file: f.tempFile(t, 3302)}, storedRow{Offset: 0, Fields: f.tempJSON("3302")})
	if err := f.h.runDeveloperFieldReimport(t.Context(), filter); err != nil {
		t.Fatal(err)
	}
	if !logs.contains("column backfill incomplete", "failed_users=1") || logs.contains("developer field reimport complete") {
		t.Fatal(logs)
	}
	if rows := f.rows(t, id); len(rows) != 1 || rows[0].Format != "1" || f.completedAt(t) == nil {
		t.Fatal("missing format or completion marker", rows)
	}
	if calls := f.inval.CallsCopy(); len(calls) != 1 || calls[0] != f.userID {
		t.Fatal(calls)
	}
}

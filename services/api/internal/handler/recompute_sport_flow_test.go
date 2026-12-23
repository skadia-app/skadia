package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// sportFlowShadowFS serves original files from memory and records .meta
// companions. Any other storage call hits the nil embedded interface and
// fails loudly.
type sportFlowShadowFS struct {
	shadowfs.ShadowFS
	mu    *sync.Mutex
	blobs map[string][]byte
	metas map[string][]byte
}

func (m sportFlowShadowFS) Get(_ context.Context, _, fileID string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	blob, ok := m.blobs[fileID]
	if !ok {
		return nil, fmt.Errorf("file %s: %w", fileID, os.ErrNotExist)
	}
	return io.NopCloser(bytes.NewReader(blob)), nil
}

func (m sportFlowShadowFS) PutCompanion(_ context.Context, _, fileID, suffix string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.metas[fileID+suffix] = data
	return nil
}

// sportFlowPublisher records published activity-uploaded events.
type sportFlowPublisher struct {
	mu     sync.Mutex
	events []event.ActivityUploadedEvent
}

func (p *sportFlowPublisher) PublishActivityUploaded(evt event.ActivityUploadedEvent) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, evt)
	return nil
}

type sportFlowFixture struct {
	pool   *pgxpool.Pool
	h      *Handler
	fs     sportFlowShadowFS
	pub    *sportFlowPublisher
	userID string
}

func newSportFlowFixture(t *testing.T) sportFlowFixture {
	t.Helper()
	pool := fusionTestPool(t)
	fs := sportFlowShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}, metas: map[string][]byte{}}
	pub := &sportFlowPublisher{}
	h := newTestHandler(t, pool)
	h.ShadowFS = fs
	h.ActivityUploadedPublisher = pub
	return sportFlowFixture{pool: pool, h: h, fs: fs, pub: pub, userID: insertTestUser(t, pool)}
}

// sportFlowActivity describes the stored state of the activity under test.
type sportFlowActivity struct {
	sportType, parsedSportType string
	manual                     bool
	electric, commute          bool
}

// activity stores an original GPX file and an activity row pointing at it.
func (f sportFlowFixture) activity(t *testing.T, gpx []byte, a sportFlowActivity) string {
	t.Helper()
	ctx := context.Background()
	fileID := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path,
			 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
		VALUES ($1, $2, 'activity', 'local', $3, 'application/gpx+xml', 'synthetic.gpx', $4, false, false, 'active')`,
		fileID, f.userID, "/synthetic/"+fileID, len(gpx)); err != nil {
		t.Fatalf("insert user file: %v", err)
	}
	f.fs.mu.Lock()
	f.fs.blobs[fileID] = gpx
	f.fs.mu.Unlock()

	activityID := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, parsed_sport_type, sport_type_is_manual,
		                        is_electric, is_commute, started_at, file_id,
		                        original_file_format, original_filename)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'gpx', 'synthetic.gpx')`,
		activityID, f.userID, a.sportType, a.parsedSportType, a.manual, a.electric, a.commute,
		time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC), fileID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

func (f sportFlowFixture) reprocess(t *testing.T, activityID string, scope ...string) {
	t.Helper()
	m := map[string]bool{}
	for _, s := range scope {
		m[s] = true
	}
	if err := f.h.reprocessActivity(context.Background(), activityID, f.userID, m, 0, false, nil); err != nil {
		t.Fatalf("reprocessActivity: %v", err)
	}
}

func (f sportFlowFixture) uploadedSport(t *testing.T) string {
	t.Helper()
	f.pub.mu.Lock()
	defer f.pub.mu.Unlock()
	if len(f.pub.events) != 1 {
		t.Fatalf("published events = %d, want 1", len(f.pub.events))
	}
	return f.pub.events[0].SportType
}

// A platform GPX without a track type keeps its stored sport and modifiers
// through a sport_type reprocess, and every consumer of the reprocessed sport
// (activity row, heatmap, upload event, moving time) uses it.
func TestReprocessSportFlowKeepsPlatformSport(t *testing.T) {
	f := newSportFlowFixture(t)
	activityID := f.activity(t, buildReprocessSportTestGPX(""), sportFlowActivity{
		sportType: "cycling", parsedSportType: "cycling", electric: true, commute: true,
	})

	f.reprocess(t, activityID, "streams", "metrics", "sport_type")

	var sportType, parsedSportType string
	var electric, commute, manual bool
	var moving int
	if err := f.pool.QueryRow(context.Background(), `
		SELECT sport_type, parsed_sport_type, is_electric, is_commute, sport_type_is_manual, moving_time_s
		FROM activities WHERE id = $1`, activityID).
		Scan(&sportType, &parsedSportType, &electric, &commute, &manual, &moving); err != nil {
		t.Fatalf("read activity: %v", err)
	}
	if sportType != "cycling" || parsedSportType != "cycling" || manual {
		t.Errorf("sport = %q parsed = %q manual = %v, want cycling cycling false", sportType, parsedSportType, manual)
	}
	if !electric || !commute {
		t.Errorf("electric = %v commute = %v, want both kept", electric, commute)
	}
	if moving != 600 {
		t.Errorf("moving_time_s = %d, want 600 (cycling threshold)", moving)
	}

	rows, err := f.pool.Query(context.Background(),
		`SELECT DISTINCT sport_type FROM heatmap_lines WHERE activity_id = $1`, activityID)
	if err != nil {
		t.Fatalf("read heatmap: %v", err)
	}
	var heatmapSports []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan heatmap: %v", err)
		}
		heatmapSports = append(heatmapSports, s)
	}
	rows.Close()
	if len(heatmapSports) != 1 || heatmapSports[0] != "cycling" {
		t.Errorf("heatmap sports = %v, want [cycling]", heatmapSports)
	}

	if got := f.uploadedSport(t); got != "cycling" {
		t.Errorf("upload event sport = %q, want cycling", got)
	}
}

// A manually set sport survives a reprocess of a file with another sport, and
// running form, the upload event and the .meta companion follow it.
func TestReprocessSportFlowUsesManualSport(t *testing.T) {
	f := newSportFlowFixture(t)
	activityID := f.activity(t, buildReprocessSportTestGPX("cycling"), sportFlowActivity{
		sportType: "running", parsedSportType: "cycling", manual: true,
	})

	// Running dynamics for 20 minutes at 1 Hz: enough for running form.
	start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)
	var pts []model.StreamPoint
	for i := range 1200 {
		pts = append(pts, model.StreamPoint{
			Time:                start.Add(time.Duration(i) * time.Second),
			Cadence:             new(int16(170)),
			GroundContactTimeMs: new(int16(250)),
		})
	}
	if err := f.h.DB.InsertStreams(context.Background(), activityID, pts); err != nil {
		t.Fatalf("insert streams: %v", err)
	}

	f.reprocess(t, activityID, "metrics", "sport_type", "running_form")

	var sportType string
	var tier *int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT sport_type, running_form_tier FROM activities WHERE id = $1`, activityID).
		Scan(&sportType, &tier); err != nil {
		t.Fatalf("read activity: %v", err)
	}
	if sportType != "running" {
		t.Errorf("sport = %q, want running (manual)", sportType)
	}
	if tier == nil {
		t.Errorf("running form not computed for the manual running sport")
	}
	if got := f.uploadedSport(t); got != "running" {
		t.Errorf("upload event sport = %q, want running", got)
	}

	f.fs.mu.Lock()
	var metaBytes []byte
	for _, m := range f.fs.metas {
		metaBytes = m
	}
	f.fs.mu.Unlock()
	var meta struct {
		SportType string `json:"sport_type"`
	}
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		t.Fatalf("decode .meta companion: %v (%s)", err, metaBytes)
	}
	if meta.SportType != "running" {
		t.Errorf(".meta sport = %q, want running", meta.SportType)
	}
}

// chosenWhileParsing gives the activity another sport once its original has
// been read.
type chosenWhileParsing struct {
	sportFlowShadowFS
	choose func()
}

func (c chosenWhileParsing) Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error) {
	rc, err := c.sportFlowShadowFS.Get(ctx, userID, fileID)
	c.choose()
	return rc, err
}

func TestReprocessKeepsSportChosenMeanwhile(t *testing.T) {
	f := newSportFlowFixture(t)
	id := f.activity(t, buildReprocessSportTestGPX("cycling"), sportFlowActivity{sportType: "cycling", parsedSportType: "cycling"})
	f.h.ShadowFS = chosenWhileParsing{f.fs, func() {
		if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'hiking', sport_type_is_manual = true WHERE id = $1`, id); err != nil {
			t.Error(err)
		}
	}}
	f.reprocess(t, id, "metrics", "sport_type")
	var sportType, reference string
	if err := f.pool.QueryRow(t.Context(), `SELECT sport_type, parsed_sport_type FROM activities WHERE id = $1`, id).Scan(&sportType, &reference); err != nil {
		t.Fatal(err)
	}
	if sportType != "hiking" || reference != "cycling" {
		t.Fatalf("sport %s, reference %s, want hiking and cycling", sportType, reference)
	}
}

// The sport can also be chosen after the last check, while the metrics wait for
// the activity. The remaining steps then use the chosen one.
func TestReprocessUsesSportChosenBeforeTheMetrics(t *testing.T) {
	f := newSportFlowFixture(t)
	id := f.activity(t, buildReprocessSportTestGPX("cycling"), sportFlowActivity{sportType: "cycling", parsedSportType: "cycling"})
	run := activityRecompute{h: f.h, activityID: id, userID: f.userID,
		scope: buildRecomputeScopeFlags(map[string]bool{"metrics": true, "sport_type": true})}
	original, err := f.h.loadRecomputeOriginal(t.Context(), id, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.checkOriginal(t.Context(), original.info); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'hiking', sport_type_is_manual = true WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	final, err := run.rewriteFromOriginal(t.Context(), original)
	if err != nil {
		t.Fatal(err)
	}
	if final.SportType != "hiking" {
		t.Fatalf("the remaining steps use %s, want hiking", final.SportType)
	}
}

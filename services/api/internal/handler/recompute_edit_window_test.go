package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// editWindowShadowFS adds the edit-sidecar writes of the editor, trim and
// split operations to the in-memory original-file store, with the
// user_files row the activity's sidecar_file_id points at.
type editWindowShadowFS struct {
	sportFlowShadowFS
	pool  *pgxpool.Pool
	edits *shadowfs.UnifiedShadowFS
}

func (m editWindowShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	raw, err := io.ReadAll(data)
	if err != nil {
		return shadowfs.FileRecord{}, err
	}
	if entry.LinkActivityEdits {
		rec, err := m.edits.Put(ctx, entry, bytes.NewReader(raw))
		if err != nil {
			return shadowfs.FileRecord{}, err
		}
		m.mu.Lock()
		m.blobs[rec.ID] = raw
		m.mu.Unlock()
		return rec, nil
	}
	id := uuid.NewString()
	if _, err := m.pool.Exec(ctx, `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path, content_type, file_name,
			 size_bytes, has_sidecar, is_renaming, status, parent_type, parent_id, file_hash)
		VALUES ($1, $2, $3, 'local', $4, $5, $6, $7, false, false, 'active', $8, $9, NULLIF($10, ''))`,
		id, entry.UserID, entry.FileType, "/synthetic/"+id, entry.ContentType, entry.FileName,
		len(raw), entry.ParentType, entry.ParentID, entry.FileHash); err != nil {
		return shadowfs.FileRecord{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blobs[id] = raw
	return shadowfs.FileRecord{ID: id, UserID: entry.UserID, FileType: entry.FileType}, nil
}

func (m editWindowShadowFS) Delete(ctx context.Context, _, fileID string) error {
	if _, err := m.pool.Exec(ctx, `DELETE FROM user_files WHERE id = $1`, fileID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.blobs, fileID)
	return nil
}

func newEditWindowFixture(t *testing.T) sportFlowFixture {
	t.Helper()
	f := newSportFlowFixture(t)
	base := t.TempDir()
	f.h.ShadowFS = editWindowShadowFS{sportFlowShadowFS: f.fs, pool: f.pool,
		edits: shadowfs.NewUnifiedShadowFS(f.pool, shadowfs.NewLocalBackend(base), nil, "local", base, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "")}
	return f
}

// importedActivity stores the synthetic 30-minute cycling GPX and imports
// its streams and metrics through a reprocess.
func (f sportFlowFixture) importedActivity(t *testing.T) string {
	t.Helper()
	return f.importedFile(t, "gpx", buildEditWindowGPX(0))
}

func (f sportFlowFixture) postEdit(t *testing.T, op, activityID string, body any) []byte {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+activityID+"/"+op, bytes.NewReader(raw))
	req = req.WithContext(withUserAndAdmin(req.Context(), f.userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", activityID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	switch op {
	case "trim":
		f.h.TrimActivity(w, req)
	case "split":
		f.h.SplitActivity(w, req)
	default:
		t.Fatalf("unknown edit op %q", op)
	}
	if w.Code != http.StatusOK && w.Code != http.StatusCreated {
		t.Fatalf("%s status = %d, body = %s", op, w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

// windowState is the part of an activity row a trim or split rewrites.
type windowState struct {
	startedAt, endedAt time.Time
	elapsed, moving    int
	distance, avgSpeed float64
	// Latitude of the start and end position, nil without a position.
	startLat, endLat *float64
}

func (f sportFlowFixture) windowState(t *testing.T, activityID string) windowState {
	t.Helper()
	var s windowState
	if err := f.pool.QueryRow(context.Background(), `
		SELECT started_at, ended_at, COALESCE(elapsed_time_s, 0), COALESCE(moving_time_s, 0),
		       COALESCE(distance_m, 0), COALESCE(avg_speed_ms, 0),
		       ST_Y(start_location), ST_Y(end_location)
		FROM activities WHERE id = $1`, activityID).
		Scan(&s.startedAt, &s.endedAt, &s.elapsed, &s.moving, &s.distance, &s.avgSpeed, &s.startLat, &s.endLat); err != nil {
		t.Fatalf("read activity window: %v", err)
	}
	return s
}

var editWindowBase = time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)

func assertWindow(t *testing.T, label string, got windowState, from, to time.Time) {
	t.Helper()
	if !got.startedAt.Equal(from) || !got.endedAt.Equal(to) {
		t.Errorf("%s: window = [%s, %s], want [%s, %s]", label,
			got.startedAt.UTC().Format(time.TimeOnly), got.endedAt.UTC().Format(time.TimeOnly),
			from.Format(time.TimeOnly), to.Format(time.TimeOnly))
	}
	if want := int(to.Sub(from).Seconds()); got.elapsed != want {
		t.Errorf("%s: elapsed_time_s = %d, want %d", label, got.elapsed, want)
	}
	if got.moving > got.elapsed {
		t.Errorf("%s: moving_time_s = %d exceeds elapsed %d", label, got.moving, got.elapsed)
	}
}

// A reprocess of a trimmed activity keeps the trimmed window and the totals
// over it, for every scope that rewrites the activity's metric columns.
func TestReprocessKeepsTrimmedWindow(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	whole := f.windowState(t, id)
	assertWindow(t, "imported", whole, editWindowBase, editWindowBase.Add(30*time.Minute))
	if whole.startLat == nil || whole.endLat == nil {
		t.Fatalf("imported activity has no start/end position")
	}

	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339),
	})
	trimmed := f.windowState(t, id)
	assertWindow(t, "trimmed", trimmed, from, to)
	if trimmed.distance >= whole.distance {
		t.Fatalf("trim kept distance %.1f of the whole file (%.1f)", trimmed.distance, whole.distance)
	}

	// The recording has the time in zones only as a whole, so that of the part stays.
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, seconds) VALUES ($1, 'hr', 1, 600)`, id); err != nil {
		t.Fatal(err)
	}

	for _, scope := range [][]string{{"metrics"}, {"sport_type"}, {"details"}, {"streams", "metrics", "sport_type", "details"}} {
		f.reprocess(t, id, scope...)
		got := f.windowState(t, id)
		label := "reprocess " + scopeLabel(scope)
		if zones, err := f.h.DB.GetTimeInZones(t.Context(), id, nil, nil); err != nil || len(zones) != 1 {
			t.Errorf("%s: %d zones, %v, want the stored one", label, len(zones), err)
		}
		assertWindow(t, label, got, from, to)
		if math.Abs(got.distance-trimmed.distance) > 0.01 {
			t.Errorf("%s: distance_m = %.2f, want trimmed %.2f", label, got.distance, trimmed.distance)
		}
		if math.Abs(got.avgSpeed-trimmed.avgSpeed) > 0.0001 {
			t.Errorf("%s: avg_speed_ms = %.4f, want trimmed %.4f", label, got.avgSpeed, trimmed.avgSpeed)
		}
		// Cycling moves for the first 5 minutes of the window (3 m/s) and
		// crawls below the threshold for the rest (0.3 m/s).
		if got.moving != 300 {
			t.Errorf("%s: moving_time_s = %d, want 300", label, got.moving)
		}
		if got.startLat == nil || got.endLat == nil ||
			*got.startLat <= *whole.startLat || *got.endLat >= *whole.endLat {
			t.Errorf("%s: positions = (%v, %v), want inside the whole-file (%.6f, %.6f)",
				label, got.startLat, got.endLat, *whole.startLat, *whole.endLat)
		}
	}
}

// A reprocess of the first part of a split activity keeps its end at the
// split point instead of re-covering the second part.
func TestReprocessKeepsSplitWindow(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)

	// The corrected sport and the question about it belong to both parts.
	if corrected, err := f.h.DB.ReportSportConflict(t.Context(), f.userID, id, map[string]any{
		"activity_id": id, "platform_source": "strava", "platform_sport": "hiking", "file_sport": "cycling",
	}, &database.SportCorrection{SportType: "hiking"}); err != nil || !corrected {
		t.Fatalf("correct sport: %v, %v", corrected, err)
	}
	splitAt := editWindowBase.Add(20 * time.Minute)
	var resp struct {
		NewActivityID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(f.postEdit(t, "split", id, map[string]string{"split_at": splitAt.Format(time.RFC3339)}), &resp); err != nil {
		t.Fatalf("decode split response: %v", err)
	}
	for _, part := range []string{id, resp.NewActivityID} {
		a, err := f.h.DB.GetActivity(t.Context(), part)
		if err != nil {
			t.Fatal(err)
		}
		if q := a.SportConflictMeta; a.SportType != "hiking" || !a.SportTypeIsManual || !a.SportConflictPending || q == nil || !q.Corrected || q.FileSport != "cycling" {
			t.Fatalf("part %s: sport %s, manual %v, question %+v", part, a.SportType, a.SportTypeIsManual, q)
		}
	}
	split := f.windowState(t, id)
	assertWindow(t, "split part 1", split, editWindowBase, splitAt)

	f.reprocess(t, id, "metrics")
	got := f.windowState(t, id)
	assertWindow(t, "reprocess part 1", got, editWindowBase, splitAt)
	if math.Abs(got.distance-split.distance) > 0.01 {
		t.Errorf("distance_m = %.2f, want split %.2f", got.distance, split.distance)
	}

	// Part two keeps independent stored streams and the original timing evidence.
	f.reprocess(t, resp.NewActivityID, "metrics")
	assertWindow(t, "reprocess part 2", f.windowState(t, resp.NewActivityID), splitAt, editWindowBase.Add(30*time.Minute))

	// Older parts can end at a sample after the recording stopped.
	if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET ended_at = ended_at + interval '20 seconds', elapsed_time_s = elapsed_time_s + 20
		WHERE id = $1`, resp.NewActivityID); err != nil {
		t.Fatal(err)
	}
	f.reprocess(t, resp.NewActivityID, "metrics")
	assertWindow(t, "reprocess older part 2", f.windowState(t, resp.NewActivityID), splitAt, editWindowBase.Add(30*time.Minute))
}

// A split of a trimmed activity cuts inside the trimmed window: neither part
// regains the trimmed-off start or end, and a reprocess keeps both cuts.
func TestSplitOfTrimmedActivityKeepsTrim(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)

	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(25*time.Minute)
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339),
	})
	splitAt := editWindowBase.Add(15 * time.Minute)
	var resp struct {
		NewActivityID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(f.postEdit(t, "split", id, map[string]string{"split_at": splitAt.Format(time.RFC3339)}), &resp); err != nil {
		t.Fatalf("decode split response: %v", err)
	}

	assertWindow(t, "part 1", f.windowState(t, id), from, splitAt)
	assertWindow(t, "part 2", f.windowState(t, resp.NewActivityID), splitAt, to)

	f.reprocess(t, id, "metrics")
	assertWindow(t, "reprocess part 1", f.windowState(t, id), from, splitAt)
}

// A stored window with fewer than two points of the original file (none, or
// a single one without duration) stops the reprocess instead of restoring the
// whole file.
func TestNarrowRejectsTooFewPoints(t *testing.T) {
	for name, bounds := range map[string][2]time.Duration{
		"empty":     {2 * time.Hour, 3 * time.Hour},
		"one point": {5*time.Minute - time.Second, 5*time.Minute + time.Second},
	} {
		data := parseReprocessSportTestGPX(t, "cycling")
		from, to := editWindowBase.Add(bounds[0]), editWindowBase.Add(bounds[1])
		_, err := activityedit.Narrow(data, editor.Window{From: &from, To: &to}, "cycling", "", false)
		if !errors.Is(err, editor.ErrWindowTooFewPoints) {
			t.Errorf("%s: err = %v, want ErrWindowTooFewPoints", name, err)
		}
		if !data.StartedAt.Equal(editWindowBase) {
			t.Errorf("%s: started_at changed to %s on a rejected window", name, data.StartedAt)
		}
	}
}

// The recording stays whole, because edits are non-destructive. The copy holds
// the points and values of the window.
func TestNarrowKeepsRecording(t *testing.T) {
	data := parseReprocessSportTestGPX(t, "cycling")
	streams, track := len(data.Streams), len(data.TrackPoints)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	shown, err := activityedit.Narrow(data, editor.Window{From: &from, To: &to}, "cycling", "", false)
	if err != nil {
		t.Fatalf("Narrow: %v", err)
	}
	if len(data.Streams) != streams || len(data.TrackPoints) != track || !data.StartedAt.Equal(editWindowBase) {
		t.Errorf("recording has %d/%d points from %s, want whole %d/%d", len(data.Streams), len(data.TrackPoints), data.StartedAt, streams, track)
	}
	if !shown.StartedAt.Equal(from) || !shown.EndedAt.Equal(to) || shown.ElapsedTimeS != 600 {
		t.Errorf("window = [%s, %s] elapsed %d, want [%s, %s] 600", shown.StartedAt, shown.EndedAt, shown.ElapsedTimeS, from, to)
	}
	if n := len(shown.Streams); n == 0 || n >= streams || shown.Streams[0].Time.Before(from) || shown.Streams[n-1].Time.After(to) {
		t.Errorf("window holds %d of %d points", n, streams)
	}
}

func scopeLabel(scope []string) string {
	if len(scope) == 0 {
		return "all"
	}
	b, _ := json.Marshal(scope)
	return string(b)
}

// powerTCXFile is a recording with one point per second from editWindowBase; a
// negative value is a point without power.
func powerTCXFile(watts []int) []byte {
	var b bytes.Buffer
	at := func(i int) string { return editWindowBase.Add(time.Duration(i) * time.Second).Format(time.RFC3339) }
	fmt.Fprintf(&b, `<?xml version="1.0"?>
<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2">
<Activities><Activity Sport="Biking"><Id>%[1]s</Id><Lap StartTime="%[1]s"><TotalTimeSeconds>%[2]d</TotalTimeSeconds><Track>`, at(0), len(watts)-1)
	for i, w := range watts {
		fmt.Fprintf(&b, `<Trackpoint><Time>%s</Time><DistanceMeters>%d</DistanceMeters>`, at(i), 5*i)
		if w >= 0 {
			fmt.Fprintf(&b, `<Extensions><TPX xmlns="http://www.garmin.com/xmlschemas/ActivityExtension/v2"><Watts>%d</Watts></TPX></Extensions>`, w)
		}
		b.WriteString(`</Trackpoint>`)
	}
	b.WriteString(`</Track></Lap></Activity></Activities></TrainingCenterDatabase>`)
	return b.Bytes()
}

// Trim and recompute agree on the average power of a window: freewheeling
// counts, an average of 0 W is kept, and in a merged activity the points of
// the other device do not count.
func TestTrimmedPowerSurvivesReprocess(t *testing.T) {
	alternating := make([]int, 121)
	coasting := make([]int, 121)
	for i := range alternating {
		alternating[i], coasting[i] = 250, 250
		if i%2 == 1 {
			alternating[i] = -1
		}
		if i >= 60 {
			coasting[i] = 0
		}
	}
	for _, c := range []struct {
		name     string
		watts    []int
		merged   bool
		from, to int
		want     float64
	}{
		{"missing samples of one recording", alternating, false, 1, 60, 125},
		{"missing samples of a merged activity", alternating, true, 1, 60, 250},
		{"freewheeling window", coasting, false, 70, 110, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newEditWindowFixture(t)
			id := f.importedFile(t, "tcx", powerTCXFile(c.watts))
			if c.merged {
				if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET source = 'fusion' WHERE id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			check := func(label string) {
				t.Helper()
				var avg *float64
				if err := f.pool.QueryRow(t.Context(), `SELECT avg_power_w FROM activities WHERE id = $1`, id).Scan(&avg); err != nil {
					t.Fatal(err)
				}
				if avg == nil || math.Abs(*avg-c.want) > 0.5 {
					t.Errorf("%s: average power = %v, want %.0f", label, avg, c.want)
				}
			}
			f.postEdit(t, "trim", id, map[string]string{
				"trim_start": editWindowBase.Add(time.Duration(c.from) * time.Second).Format(time.RFC3339),
				"trim_end":   editWindowBase.Add(time.Duration(c.to) * time.Second).Format(time.RFC3339),
			})
			check("trim")
			f.reprocess(t, id, "metrics")
			check("recompute")
		})
	}
}

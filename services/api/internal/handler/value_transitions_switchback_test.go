package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Switch-back from the elevation model (reset-elevation and the elevation
// transitions to file, recording or the policy) on the synthetic hike of
// recompute_value_totals_test.go, with the elevation model tile of
// rvtDEMTile.

const vsbDEM = 830.0

// vsbFITOptions vary the synthetic hike file.
type vsbFITOptions struct {
	// altOffset is added to every recorded altitude.
	altOffset float64
	// noPosEvery drops the position of every n-th record (0: none).
	noPosEvery int
}

// vsbFIT encodes the hike with heart rate, the session distance of the
// walked path and total ascent/descent 300 m.
func vsbFIT(t *testing.T, o vsbFITOptions) []byte {
	t.Helper()
	pts, total := rvtTrack()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = rvtStart
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for i, p := range pts {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = p.t
		if o.noPosEvery == 0 || i%o.noPosEvery != 0 {
			rec.SetPositionLatDegrees(p.lat)
			rec.SetPositionLongDegrees(p.lng)
		}
		rec.SetEnhancedAltitudeScaled(p.alt + o.altOffset)
		rec.SetDistanceScaled(p.dist)
		rec.SetEnhancedSpeedScaled(p.speed)
		rec.HeartRate = uint8(100 + i%40)
		rec.GpsAccuracy = 4
		msgs = append(msgs, rec.ToMesg(nil))
	}
	s := mesgdef.NewSession(nil)
	s.StartTime = rvtStart
	s.Timestamp = rvtStart.Add(rvtDurationS * time.Second)
	s.Sport = typedef.SportHiking
	s.SetTotalElapsedTimeScaled(rvtDurationS)
	s.SetTotalTimerTimeScaled(rvtDurationS - rvtStopS)
	s.SetTotalDistanceScaled(rvtRound(total))
	s.SetTotalAscent(300)
	s.SetTotalDescent(300)
	msgs = append(msgs, s.ToMesg(nil))
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

// vsbGPXWithoutElevation encodes the hike as a track without <ele>.
func vsbGPXWithoutElevation() []byte {
	pts, _ := rvtTrack()
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk><name>synthetic</name><type>hiking</type><trkseg>` + "\n")
	for _, p := range pts {
		fmt.Fprintf(&b, `<trkpt lat="%.7f" lon="%.7f"><time>%s</time></trkpt>`+"\n", p.lat, p.lng, p.t.Format(time.RFC3339))
	}
	b.WriteString("</trkseg></trk></gpx>\n")
	return []byte(b.String())
}

// vsbFile stores an original file for the user and returns its id.
func (e *rvtEnv) vsbFile(blob []byte, name string) string {
	e.t.Helper()
	fileID := uuid.NewString()
	e.exec(`
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path,
			 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
		VALUES ($1, $2, 'activity', 'local', $3, 'application/octet-stream', $4, $5, false, false, 'active')`,
		fileID, e.userID, "/synthetic/"+fileID, name, len(blob))
	e.setBlob(fileID, blob)
	return fileID
}

// vsbActivity stores the original and imports it (streams and metrics).
func (e *rvtEnv) vsbActivity(blob []byte, format string) (activityID, fileID string) {
	e.t.Helper()
	name := "synthetic." + format
	fileID = e.vsbFile(blob, name)
	activityID = uuid.NewString()
	e.exec(`
		INSERT INTO activities (id, user_id, sport_type, parsed_sport_type, started_at, file_id,
		                        original_file_format, original_filename)
		VALUES ($1, $2, 'hiking', 'hiking', $3, $4, $5, $6)`,
		activityID, e.userID, rvtStart, fileID, format, name)
	e.reprocess(activityID, "streams", "metrics")
	return activityID, fileID
}

// vsbApplyDEM applies the elevation model through correct-elevation and
// its job.
func (e *rvtEnv) vsbApplyDEM(id string) {
	e.t.Helper()
	e.vtdRequest(id)
	if _, err := e.vtrRun(vtrTTL); err != nil {
		e.t.Fatalf("run: %v", err)
	}
	if alt := e.firstPositionedAltitude(id); alt != vsbDEM {
		e.t.Fatalf("stored altitude %.2f after the elevation model, want %.2f", alt, vsbDEM)
	}
}

func (e *rvtEnv) firstPositionedAltitude(id string) float64 {
	e.t.Helper()
	var alt float64
	if err := e.pool.QueryRow(e.ctx, `
		SELECT altitude_m FROM activity_streams WHERE activity_id = $1 AND lat IS NOT NULL
		ORDER BY time LIMIT 1`, id).Scan(&alt); err != nil {
		e.t.Fatalf("read altitude: %v", err)
	}
	return alt
}

// vsbRow is one stored stream row.
type vsbRow struct {
	t             time.Time
	lat, lng, alt *float64
	hr            *int16
	dev           *string
}

func (r vsbRow) String() string {
	return fmt.Sprintf("%s lat %s lng %s alt %s", r.t.Format(time.RFC3339Nano), rvtF(r.lat), rvtF(r.lng), rvtF(r.alt))
}

func (e *rvtEnv) vsbRows(id string) []vsbRow {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, `
		SELECT time, lat, lng, altitude_m, heart_rate, developer_fields::text
		FROM activity_streams WHERE activity_id = $1 ORDER BY time, lat NULLS FIRST`, id)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []vsbRow
	for rows.Next() {
		var r vsbRow
		if err := rows.Scan(&r.t, &r.lat, &r.lng, &r.alt, &r.hr, &r.dev); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func vsbPtrEq[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// vsbSameRows fails unless got equals want row by row (all compared
// columns).
func vsbSameRows(t *testing.T, what string, got, want []vsbRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d rows, want %d", what, len(got), len(want))
	}
	for i := range got {
		g, w := got[i], want[i]
		if !g.t.Equal(w.t) || !vsbPtrEq(g.lat, w.lat) || !vsbPtrEq(g.lng, w.lng) || !vsbPtrEq(g.alt, w.alt) ||
			!vsbPtrEq(g.hr, w.hr) || !vsbPtrEq(g.dev, w.dev) {
			t.Fatalf("%s: row %d = %s, want %s", what, i, g, w)
		}
	}
}

// vsbRequest records the elevation switch-back to ud and starts the job;
// it fails unless the request was queued.
func (e *rvtEnv) vsbRequest(id string, ud database.UserDecision) {
	e.t.Helper()
	res, err := e.h.DB.RequestActivityValueDecision(e.ctx, id, e.userID, ud, database.ValueRequestOptions{})
	if err != nil || !res.Queued {
		e.t.Fatalf("request switch-back = %+v, %v; want queued", res, err)
	}
	if _, err := e.h.startValueTransitionJob(e.ctx, e.userID); err != nil {
		e.t.Fatal(err)
	}
}

// vsbRun runs the user's job and returns its metadata counts.
func (e *rvtEnv) vsbRun() valueTransitionCounts {
	e.t.Helper()
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		e.t.Fatalf("run: %v", err)
	}
	var meta []byte
	if err := e.pool.QueryRow(e.ctx, `SELECT metadata FROM background_jobs WHERE id = $1`, jobID).Scan(&meta); err != nil {
		e.t.Fatal(err)
	}
	return valueTransitionCountsFromMetadata(meta)
}

func (e *rvtEnv) vsbQueued(id string) int {
	return e.vtrCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
}

// Apply the elevation model, then reset-elevation: every stored altitude is
// the recorded one again (rows without a position included), every other
// column stays, the decision is the user's file value with its totals and
// mirror, and the derived results are queued.
func TestElevationSwitchBack_ToFile(t *testing.T) {
	e, fs := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	id, fileID := e.vsbActivity(vsbFIT(t, vsbFITOptions{noPosEvery: 97}), "fit")
	e.exec(`UPDATE activity_streams SET developer_fields = '{"synthetic_field": 7}'::jsonb
		WHERE activity_id = $1 AND extract(epoch FROM time)::bigint % 11 = 0`, id)
	recorded := e.vsbRows(id)
	unpositioned := 0
	for _, r := range recorded {
		if r.lat == nil {
			unpositioned++
			if r.alt == nil {
				t.Fatal("fixture: a row without a position has no recorded altitude")
			}
		}
	}
	if unpositioned == 0 {
		t.Fatal("fixture: no rows without a position")
	}
	rvtDEMTile(t, e, vsbDEM)
	e.vsbApplyDEM(id)
	for _, r := range e.vsbRows(id) {
		if r.lat == nil && r.alt != nil {
			t.Fatal("a row without a position kept its altitude under the elevation model")
		}
	}
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
	window := e.vsbWindow(id)

	e.vcResetElevation(id)
	vsbSameRows(t, "after the switch-back", e.vsbRows(id), recorded)
	r, _ := e.row(id, valuecheck.MetricElevation)
	c := e.cols(id)
	if rvtStr(r.Source) != "file" || rvtStr(r.Origin) != "user" || !rvtNear(c.GainM, 300, 1e-6) || !rvtNear(c.LossM, 300, 1e-6) || rvtStr(c.ElevationSource) != "device" {
		t.Fatalf("decision %s/%s gain %s loss %s mirror %s, want user file 300/300 device",
			rvtStr(r.Source), rvtStr(r.Origin), rvtF(c.GainM), rvtF(c.LossM), rvtStr(c.ElevationSource))
	}
	if n := e.vsbQueued(id); n != 1 {
		t.Fatalf("derived recompute queue rows = %d, want 1", n)
	}
	if got := e.vsbWindow(id); got != window {
		t.Fatalf("window %v, want %v", got, window)
	}
	if ds := fs.metaDecisions(t, fileID); !hasMetaDecision(ds, valuecheck.MetricElevation, valuecheck.SourceFile) {
		t.Fatalf(".meta lists %+v, want the file elevation decision", ds)
	}
}

type vsbWindowCols struct{ start, end time.Time }

func (e *rvtEnv) vsbWindow(id string) vsbWindowCols {
	e.t.Helper()
	var w vsbWindowCols
	if err := e.pool.QueryRow(e.ctx, `SELECT started_at, ended_at FROM activities WHERE id = $1`, id).Scan(&w.start, &w.end); err != nil {
		e.t.Fatal(err)
	}
	return w
}

// The transition to recording restores the altitude and makes the
// recording's elevation effective; clearing the decision lets the policy
// decide (the file value without automatic decisions).
func TestElevationSwitchBack_ToRecordingAndClear(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)

	recID, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	recorded := e.vsbRows(recID)
	e.vsbApplyDEM(recID)
	e.vsbRequest(recID, database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceRecording})
	counts := e.vsbRun()
	if counts.Processed != 1 || counts.Failed != 0 || counts.AltitudeRestored != 1 || counts.AltitudeReparsed != 0 || counts.AltitudeUnmatchedRows != 0 {
		t.Fatalf("job counts %+v, want one row-by-row restore without unmatched rows", counts)
	}
	vsbSameRows(t, "recording", e.vsbRows(recID), recorded)
	r, _ := e.row(recID, valuecheck.MetricElevation)
	c := e.cols(recID)
	if rvtStr(r.Source) != "recording" || rvtStr(r.Origin) != "user" || rvtStr(c.ElevationSource) != "recording" ||
		r.Applied == nil || !rvtNear(c.GainM, *r.Applied, 1e-6) {
		t.Fatalf("decision %s/%s applied %s gain %s mirror %s, want the user's recording value",
			rvtStr(r.Source), rvtStr(r.Origin), rvtF(r.Applied), rvtF(c.GainM), rvtStr(c.ElevationSource))
	}

	clearID, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.vsbApplyDEM(clearID)
	e.vsbRequest(clearID, database.UserDecision{Metric: valuecheck.MetricElevation, Clear: true})
	e.vsbRun()
	vsbSameRows(t, "clear", e.vsbRows(clearID), recorded)
	r, _ = e.row(clearID, valuecheck.MetricElevation)
	c = e.cols(clearID)
	if r.Source != nil || !rvtNear(c.GainM, 300, 1e-6) || rvtStr(c.ElevationSource) != "device" {
		t.Fatalf("after clear: decision %s gain %s mirror %s, want none, file 300, device", rvtStr(r.Source), rvtF(c.GainM), rvtStr(c.ElevationSource))
	}
}

// A row an editor moved keeps its new position; its altitude comes back
// through the per-timestamp fallback.
func TestElevationSwitchBack_EditorMovedRow(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	recorded := e.vsbRows(id)
	e.vsbApplyDEM(id)
	moved := rvtStart.Add(1234 * time.Second)
	e.exec(`UPDATE activity_streams SET lat = lat + 0.0001 WHERE activity_id = $1 AND time = $2`, id, moved)

	e.vcResetElevation(id)
	got := e.vsbRows(id)
	for i := range recorded {
		if recorded[i].t.Equal(moved) {
			if !vsbPtrEq(got[i].alt, recorded[i].alt) || vsbPtrEq(got[i].lat, recorded[i].lat) {
				t.Fatalf("moved row %s, want the recorded altitude %s at the moved position", got[i], rvtF(recorded[i].alt))
			}
			*recorded[i].lat += 0.0001
			got[i].lat = recorded[i].lat
		}
	}
	vsbSameRows(t, "after the switch-back", got, recorded)
}

// More than 1 % of the rows with shifted timestamps (a parser change since
// the import) cannot be matched: the streams are replaced by the parsed
// original instead; the window stays.
func TestElevationSwitchBack_ReparseFallback(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	recorded := e.vsbRows(id)
	e.vsbApplyDEM(id)
	e.exec(`UPDATE activity_streams SET time = time + interval '400 milliseconds'
		WHERE activity_id = $1 AND extract(epoch FROM time)::bigint % 20 = 0`, id)
	window := e.vsbWindow(id)

	e.vsbRequest(id, database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile})
	counts := e.vsbRun()
	if counts.AltitudeReparsed != 1 || counts.AltitudeRestored != 0 || counts.AltitudeUnmatchedRows == 0 {
		t.Fatalf("job counts %+v, want one re-parse with unmatched rows", counts)
	}
	vsbSameRows(t, "after the re-parse", e.vsbRows(id), recorded)
	if got := e.vsbWindow(id); got != window {
		t.Fatalf("window %v, want %v", got, window)
	}
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "file" {
		t.Fatalf("decision %s, want file", rvtStr(r.Source))
	}
}

// A trim under the elevation model derives the edited file elevation from
// the recorded altitude of the original, as a reprocess does, not from the
// model's altitude: a reprocess under the model and the switch-back keep it.
func TestElevationSwitchBack_TrimmedWindow(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.vsbApplyDEM(id)
	from, to := rvtStart.Add(600*time.Second), rvtStart.Add(3000*time.Second)
	window := editor.Window{From: &from, To: &to}
	gain, loss := vsbRecordedWindowElevation(e, id, window)

	e.vsbTrim(id, from, to)
	vsbWantEditedElevation(e, id, "after the trim under the model", *gain, *loss)

	e.reprocess(id, "metrics")
	vsbWantEditedElevation(e, id, "after a reprocess under the model", *gain, *loss)

	e.vcResetElevation(id)
	vsbWantEditedElevation(e, id, "after the switch-back", *gain, *loss)
	r, _ := e.row(id, valuecheck.MetricElevation)
	if c := e.cols(id); rvtStr(r.Source) != "file" || !rvtNear(c.GainM, *gain, 1e-6) {
		t.Fatalf("decision %s gain %s, want file %.3f effective", rvtStr(r.Source), rvtF(c.GainM), *gain)
	}
}

// vsbRecordedWindowElevation returns the gain and loss of window over the
// recorded altitude of the activity's parsed original, and checks that the
// elevation model's altitude stored meanwhile gives other values (else the
// test could not tell them apart).
func vsbRecordedWindowElevation(e *rvtEnv, id string, window editor.Window) (gain, loss *float64) {
	e.t.Helper()
	orig, res := e.h.loadSwitchBackOriginal(e.ctx, id)
	if res != nil {
		e.t.Fatalf("load original: %+v", *res)
	}
	gain, loss, ok := activityedit.ElevationTotals(window.Filter(orig.data.Streams))
	if !ok {
		e.t.Fatal("fixture: the recorded window has no altitude")
	}
	stored, err := e.h.DB.GetStreamPoints(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	if demGain, _, demOK := activityedit.ElevationTotals(window.Filter(stored)); demOK && math.Abs(*demGain-*gain) < 1 {
		e.t.Fatalf("fixture: the model's window gain %.3f equals the recorded %.3f", *demGain, *gain)
	}
	return gain, loss
}

// vsbWantEditedElevation checks the elevation file value: origin edited with
// gain and loss.
func vsbWantEditedElevation(e *rvtEnv, id, what string, gain, loss float64) {
	e.t.Helper()
	r, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(r.FileOrigin) != string(model.OriginEdited) || !rvtNear(r.FileValue, gain, 1e-6) || !rvtNear(r.FileLoss, loss, 1e-6) {
		e.t.Fatalf("%s: file %s/%s origin %s, want edited %.3f/%.3f (the recorded altitude)",
			what, rvtF(r.FileValue), rvtF(r.FileLoss), rvtStr(r.FileOrigin), gain, loss)
	}
}

// Without an original there is no recorded altitude: a trim under the
// elevation model keeps the stored file elevation and edits the other
// window values.
func TestTrimUnderElevationModel_OriginalMissing(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, fileID := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.vsbApplyDEM(id)
	before, _ := e.row(id, valuecheck.MetricElevation)
	e.fs.mu.Lock()
	delete(e.fs.blobs, fileID)
	e.fs.mu.Unlock()

	e.vsbTrim(id, rvtStart.Add(600*time.Second), rvtStart.Add(3000*time.Second))
	r, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(r.FileOrigin) != rvtStr(before.FileOrigin) || rvtF(r.FileValue) != rvtF(before.FileValue) || rvtF(r.FileLoss) != rvtF(before.FileLoss) {
		t.Fatalf("file elevation %s/%s origin %s, want the stored %s/%s origin %s",
			rvtF(r.FileValue), rvtF(r.FileLoss), rvtStr(r.FileOrigin), rvtF(before.FileValue), rvtF(before.FileLoss), rvtStr(before.FileOrigin))
	}
	if m, _ := e.row(id, valuecheck.MetricMovingTime); rvtStr(m.FileOrigin) != string(model.OriginEdited) {
		t.Fatalf("moving time origin %s, want edited", rvtStr(m.FileOrigin))
	}
}

// An attempt whose recorded altitude no longer matches the stored state
// (the model was applied, or the original replaced, after it was read)
// writes nothing; recordTrim repeats it with the current state.
func TestTrimUnderElevationModel_StateChangedBetweenLoadAndLock(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.vsbApplyDEM(id)
	from, to := rvtStart.Add(600*time.Second), rvtStart.Add(3000*time.Second)
	gain, loss := vsbRecordedWindowElevation(e, id, editor.Window{From: &from, To: &to})

	if _, err := e.h.recordTrimLocked(e.ctx, id, e.userID, &from, &to, activityedit.TrimNarrow, activityedit.RecordedAltitude{}); !errors.Is(err, activityedit.ErrAltitudeStateChanged) {
		t.Fatalf("attempt read before the model: %v, want activityedit.ErrAltitudeStateChanged", err)
	}
	alt, err := e.h.loadTrimRecordedAltitude(e.ctx, id)
	if err != nil || alt.FileID == "" {
		t.Fatalf("load recorded altitude: %+v, %v", alt, err)
	}
	alt.FileID = uuid.NewString()
	if _, err := e.h.recordTrimLocked(e.ctx, id, e.userID, &from, &to, activityedit.TrimNarrow, alt); !errors.Is(err, activityedit.ErrOriginalReplaced) {
		t.Fatalf("attempt with a replaced original: %v, want activityedit.ErrOriginalReplaced", err)
	}
	var trims int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_edits WHERE activity_id = $1`, id).Scan(&trims); err != nil || trims != 0 {
		t.Fatalf("edit records after the refused attempts: %d, %v; want 0", trims, err)
	}

	e.vsbTrim(id, from, to)
	vsbWantEditedElevation(e, id, "after the trim", *gain, *loss)
}

// vsbTrim trims the activity through TrimActivity's path (recordTrim:
// window, audit row and totals in one transaction under the post-process and
// stream locks), without the edit sidecar.
func (e *rvtEnv) vsbTrim(id string, from, to time.Time) {
	e.t.Helper()
	if _, err := e.h.recordTrim(e.ctx, id, e.userID, &from, &to, activityedit.TrimNarrow); err != nil {
		e.t.Fatalf("trim: %v", err)
	}
}

// A track without recorded altitude gets no altitude back: every row is
// NULL again and the elevation is unknown.
func TestElevationSwitchBack_GPXWithoutElevation(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, _ := e.vsbActivity(vsbGPXWithoutElevation(), "gpx")
	recorded := e.vsbRows(id)
	for _, r := range recorded {
		if r.alt != nil {
			t.Fatal("fixture: the track carries altitude")
		}
	}
	e.vsbApplyDEM(id)

	e.vcResetElevation(id)
	vsbSameRows(t, "after the switch-back", e.vsbRows(id), recorded)
	r, _ := e.row(id, valuecheck.MetricElevation)
	if c := e.cols(id); c.GainM != nil || c.LossM != nil || rvtStr(r.Source) != "file" {
		t.Fatalf("gain %s loss %s decision %s, want unknown elevation with the file decision", rvtF(c.GainM), rvtF(c.LossM), rvtStr(r.Source))
	}
}

// Without its original the switch-back fails with no_original_file and
// leaves the model's altitude and the dem decision.
func TestElevationSwitchBack_OriginalMissing(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, fileID := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.vsbApplyDEM(id)
	demRows := e.vsbRows(id)
	e.fs.mu.Lock()
	delete(e.fs.blobs, fileID)
	e.fs.mu.Unlock()

	if rec := e.postCorrection(id, "reset-elevation"); rec.Code != http.StatusAccepted {
		t.Fatalf("reset-elevation: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	counts := e.vsbRun()
	if counts.Failed != 1 {
		t.Fatalf("job counts %+v, want one failed row", counts)
	}
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.State != database.ValueTransitionFailed || st.FailedCode != valueTransitionCodeNoOriginal {
		t.Fatalf("transition %+v (exists %t), want failed no_original_file", st, ok)
	}
	vsbSameRows(t, "after the failed switch-back", e.vsbRows(id), demRows)
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "dem" {
		t.Fatalf("decision %s, want dem", rvtStr(r.Source))
	}

	// A sidecar original carries no stream points: refused up front.
	e.exec(`UPDATE activities SET original_file_format = 'manual' WHERE id = $1`, id)
	rec := e.postCorrection(id, "reset-elevation")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), valueTransitionCodeNoOriginal) {
		t.Fatalf("reset-elevation with a sidecar original: status %d (%s), want 422 no_original_file", rec.Code, rec.Body.String())
	}
}

// A re-import between loading the original and locking the stream: the
// attempt writes nothing and is retried; the retry restores the altitude
// of the new file.
func TestElevationSwitchBack_FileReplacedBetweenLoadAndLock(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.vsbApplyDEM(id)
	demRows := e.vsbRows(id)

	e.vsbRequest(id, database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile})
	items, err := e.h.DB.ClaimValueTransitions(e.ctx, e.userID, valueTransitionBatch, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("claim = %d items, %v; want 1", len(items), err)
	}
	orig, res := e.h.loadSwitchBackOriginal(e.ctx, id)
	if res != nil {
		t.Fatalf("load original: %+v", *res)
	}
	newFile := e.vsbFile(vsbFIT(t, vsbFITOptions{altOffset: 50}), "synthetic.fit")
	e.exec(`UPDATE activities SET file_id = $2 WHERE id = $1`, id, newFile)
	ud := elevationSwitchBackDecision(items[0].Target)
	if _, _, err := e.h.restoreRecordedAltitude(e.ctx, items[0], ud, orig); !errors.Is(err, activityedit.ErrOriginalReplaced) {
		t.Fatalf("restore with the replaced original: %v, want activityedit.ErrOriginalReplaced", err)
	}
	vsbSameRows(t, "after the refused attempt", e.vsbRows(id), demRows)

	res2 := e.h.runValueTransition(e.ctx, items[0])
	if res2.Err != nil || res2.FailedCode != "" || res2.AltitudeRestore == nil {
		t.Fatalf("retry: %+v, want a restore", res2)
	}
	if _, err := e.h.DB.FinishValueTransition(e.ctx, items[0], res2); err != nil {
		t.Fatal(err)
	}
	if alt := e.firstAltitude(id); alt != 850 {
		t.Fatalf("stored altitude %.2f, want the new file's 850", alt)
	}
}

// A synchronous request that cancels the claimed switch-back (here
// correct-elevation on model altitude) supersedes it: nothing is written.
func TestElevationSwitchBack_CancelledAfterClaim(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	rvtDEMTile(t, e, vsbDEM)
	id, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.vsbApplyDEM(id)
	demRows := e.vsbRows(id)
	rev := e.streamsRev(id)

	if rec := e.postCorrection(id, "reset-elevation"); rec.Code != http.StatusAccepted {
		t.Fatalf("reset-elevation: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	items, err := e.h.DB.ClaimValueTransitions(e.ctx, e.userID, valueTransitionBatch, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("claim = %d items, %v; want 1", len(items), err)
	}
	if rec := e.postCorrectElevation(id); rec.Code != http.StatusOK {
		t.Fatalf("correct-elevation: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	res := e.h.runValueTransition(e.ctx, items[0])
	if !res.Superseded {
		t.Fatalf("result %+v, want superseded", res)
	}
	if _, err := e.h.DB.FinishValueTransition(e.ctx, items[0], res); err != nil {
		t.Fatal(err)
	}
	vsbSameRows(t, "after the cancelled switch-back", e.vsbRows(id), demRows)
	if got := e.streamsRev(id); got != rev {
		t.Fatalf("streams_rev %d → %d", rev, got)
	}
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "dem" {
		t.Fatalf("decision %s, want dem", rvtStr(r.Source))
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok {
		t.Fatal("cancelled transition came back")
	}
}

// reset-elevation while the dem decision only carries the dem_unavailable
// fallback (the stored altitude is the recorded one): the file decision is
// stored at once, 200 with the value check, and a pending transition is
// cancelled.
func TestElevationSwitchBack_ResetWithoutModelAltitude(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	id, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	if err := e.h.DB.RecordDEMFallbackDecision(e.ctx, id); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "dem" {
		t.Fatalf("fixture: decision %s, want the dem fallback", rvtStr(r.Source))
	}
	recorded := e.vsbRows(id)

	rec := e.postCorrection(id, "reset-elevation")
	if rec.Code != http.StatusOK {
		t.Fatalf("reset-elevation: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var vc database.ActivityValueCheck
	if err := json.Unmarshal(rec.Body.Bytes(), &vc); err != nil {
		t.Fatalf("decode value check: %v (%s)", err, rec.Body.String())
	}
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "file" || rvtStr(r.Origin) != "user" {
		t.Fatalf("decision %s/%s, want user file", rvtStr(r.Source), rvtStr(r.Origin))
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok || e.vtrRunningJobs() != 0 {
		t.Fatal("reset-elevation without model altitude queued work")
	}
	vsbSameRows(t, "after the reset", e.vsbRows(id), recorded)
}

// restoreAltitudeFromParsed pairs rows by time and position, the rest per
// timestamp in distance order; same-second rows (sub-second records stored
// at whole seconds) keep their own altitude whatever their stored order.
func TestRestoreAltitudeFromParsed(t *testing.T) {
	t0 := time.Date(2034, 1, 2, 3, 4, 5, 0, time.UTC)
	f := func(v float64) *float64 { return &v }
	pt := func(sec int, lat, lng, alt, dist *float64) model.StreamPoint {
		return model.StreamPoint{Time: t0.Add(time.Duration(sec) * time.Second), Lat: lat, Lng: lng, AltitudeM: alt, DistanceM: dist}
	}
	parsed := []model.StreamPoint{
		pt(0, f(1.0), f(2.0), f(100), f(0)),
		// Three records in one second.
		pt(1, f(1.1), f(2.0), f(101), f(10)),
		pt(1, f(1.2), f(2.0), f(102), f(20)),
		pt(1, f(1.3), f(2.0), f(103), f(30)),
		// Without position.
		pt(2, nil, nil, f(104), nil),
		// Two records in one second, both moved by an editor below.
		pt(3, f(1.4), f(2.0), f(105), f(40)),
		pt(3, f(1.5), f(2.0), f(106), f(50)),
		// Without altitude.
		pt(4, f(1.6), f(2.0), nil, f(60)),
	}
	dem := f(830)
	stored := []model.StreamPoint{
		pt(0, f(1.0), f(2.0), dem, f(0)),
		pt(1, f(1.3), f(2.0), dem, f(30)),
		pt(1, f(1.1), f(2.0), dem, f(10)),
		pt(1, f(1.2), f(2.0), dem, f(20)),
		pt(2, nil, nil, nil, nil),
		pt(3, f(1.55), f(2.0), dem, f(50)),
		pt(3, f(1.45), f(2.0), dem, f(40)),
		pt(4, f(1.6), f(2.0), dem, f(60)),
	}
	want := []*float64{f(100), f(103), f(101), f(102), f(104), f(106), f(105), nil}
	r := restoreAltitudeFromParsed(stored, parsed)
	if r.Unmatched != 0 || r.Considered != len(stored) || !r.exact() {
		t.Fatalf("unmatched %d considered %d exact %t, want 0/%d/true", r.Unmatched, r.Considered, r.exact(), len(stored))
	}
	for i, p := range r.Points {
		if !vsbPtrEq(p.AltitudeM, want[i]) {
			t.Errorf("row %d altitude %s, want %s", i, rvtF(p.AltitudeM), rvtF(want[i]))
		}
		if !vsbPtrEq(p.Lat, stored[i].Lat) || !p.Time.Equal(stored[i].Time) {
			t.Errorf("row %d moved", i)
		}
	}
	if !vsbPtrEq(stored[0].AltitudeM, dem) {
		t.Fatal("the stored rows were modified")
	}

	// A row without a parsed point takes the nearest recorded altitude and
	// counts as unmatched; one of eight is over the limit.
	extra := append(slices.Clip(stored), pt(9, f(1.9), f(2.0), dem, f(90)))
	r = restoreAltitudeFromParsed(extra, parsed)
	if r.Unmatched != 1 || r.exact() {
		t.Fatalf("unmatched %d exact %t, want 1/false", r.Unmatched, r.exact())
	}
	if got := r.Points[len(extra)-1].AltitudeM; !vsbPtrEq(got, f(106)) {
		t.Fatalf("unmatched row altitude %s, want the nearest recorded 106", rvtF(got))
	}
}

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Split of an activity whose altitude is elevation model altitude: the plain
// split is refused, the split in one step restores the recorded altitude,
// splits and applies the model to part 1 again. On the synthetic hike of
// recompute_value_totals_test.go with the tile of rvtDEMTile.

// splitAtOffset is the split point, before the hike's stop.
var splitAtOffset = 1000 * time.Second

// stsShadowFS refuses the edit sidecar writes of a split (best effort in the
// handler); everything else as vcShadowFS.
type stsShadowFS struct{ vcShadowFS }

func (stsShadowFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, errors.New("no edit sidecars in this test")
}

func newSTSEnv(t *testing.T) *rvtEnv {
	t.Helper()
	e, fs := newVCEnv(t)
	e.h.ShadowFS = stsShadowFS{fs}
	e.vtrCleanupJobs()
	e.setSwitch(false)
	return e
}

// stsPostSplit sends POST /split.
func (e *rvtEnv) stsPostSplit(id string, at time.Time, reapply bool) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Post("/api/v1/activities/{id}/split", e.h.SplitActivity)
	body, _ := json.Marshal(map[string]any{"split_at": at.Format(time.RFC3339), "reapply_elevation_model": reapply})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+id+"/split", bytes.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

type stsAccepted struct {
	JobID, Status, ActivityID, NewActivityID, SplitAt string
}

func (e *rvtEnv) stsAccepted(rec *httptest.ResponseRecorder) stsAccepted {
	e.t.Helper()
	if rec.Code != http.StatusAccepted {
		e.t.Fatalf("split: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	var b struct {
		JobID         string `json:"job_id"`
		Status        string `json:"status"`
		ActivityID    string `json:"activity_id"`
		NewActivityID string `json:"new_activity_id"`
		SplitAt       string `json:"split_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || b.JobID == "" || b.Status != "started" || b.NewActivityID == "" {
		e.t.Fatalf("split: body %s, want job_id, status started and new_activity_id", rec.Body.String())
	}
	return stsAccepted{b.JobID, b.Status, b.ActivityID, b.NewActivityID, b.SplitAt}
}

// stsRefused fails unless rec is 422 split_requires_recorded_altitude with
// the given availability of the split in one step.
func (e *rvtEnv) stsRefused(rec *httptest.ResponseRecorder, available bool, reason string) {
	e.t.Helper()
	var b struct {
		Code    string                   `json:"code"`
		OneStep splitOneStepAvailability `json:"reapply_elevation_model"`
	}
	if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &b) != nil ||
		b.Code != splitCodeRequiresRecordedAltitude || b.OneStep.Available != available || b.OneStep.Reason != reason {
		e.t.Fatalf("split: status %d (%s), want 422 %s available %t reason %q",
			rec.Code, rec.Body.String(), splitCodeRequiresRecordedAltitude, available, reason)
	}
}

// stsDEMActivity imports the hike with its original, applies the elevation
// model and returns the activity and its rows with the recorded altitude.
func (e *rvtEnv) stsDEMActivity() (string, []vsbRow) {
	e.t.Helper()
	rvtDEMTile(e.t, e, vsbDEM)
	id, _ := e.vsbActivity(vsbFIT(e.t, vsbFITOptions{noPosEvery: 97}), "fit")
	recorded := e.vsbRows(id)
	e.vsbApplyDEM(id)
	return id, recorded
}

func (e *rvtEnv) stsActivityCount(id string) int {
	return e.vtrCount(`SELECT count(*) FROM activities WHERE id = $1`, id)
}

func (e *rvtEnv) stsSplitRows(id string) int {
	return e.vtrCount(`SELECT count(*) FROM activity_edits WHERE activity_id = $1 AND edit_type = 'split'`, id)
}

// stsClaim returns the user's one pending transition.
func (e *rvtEnv) stsClaim() database.ValueTransition {
	e.t.Helper()
	items, err := e.h.DB.ClaimValueTransitions(e.ctx, e.userID, 10, nil)
	if err != nil || len(items) != 1 {
		e.t.Fatalf("claim = %d items, %v; want one", len(items), err)
	}
	return items[0]
}

// stsAfterOneStep checks the end state of a split in one step: part 1 with
// elevation model altitude and the user's dem decision, part 2 with the
// recorded altitude of its rows and no elevation decision, both queued for
// the derived recompute, the transition done.
func (e *rvtEnv) stsAfterOneStep(id, newID string, recorded []vsbRow, splitAt time.Time) {
	e.t.Helper()
	if alt := e.firstPositionedAltitude(id); alt != vsbDEM {
		e.t.Fatalf("part 1: altitude %.2f, want the model's %.2f", alt, vsbDEM)
	}
	r1, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(r1.Source) != "dem" || rvtStr(r1.Origin) != "user" || rvtStr(r1.Reason) == "dem_unavailable" {
		e.t.Fatalf("part 1: decision %s/%s reason %s, want user dem without fallback", rvtStr(r1.Source), rvtStr(r1.Origin), rvtStr(r1.Reason))
	}
	if c := e.cols(id); rvtStr(c.ElevationSource) != "dem" {
		e.t.Fatalf("part 1: mirror %s, want dem", rvtStr(c.ElevationSource))
	}
	var want []vsbRow
	for _, r := range recorded {
		if !r.t.Before(splitAt) {
			want = append(want, r)
		}
	}
	vsbSameRows(e.t, "part 2", e.vsbRows(newID), want)
	if r2, _ := e.row(newID, valuecheck.MetricElevation); rvtStr(r2.Source) == "dem" {
		e.t.Fatal("part 2 carries a dem decision")
	}
	if c := e.cols(newID); rvtStr(c.ElevationSource) == "dem" {
		e.t.Fatal("part 2: mirror dem")
	}
	if e.vsbQueued(id) != 1 || e.vsbQueued(newID) != 1 {
		e.t.Fatalf("derived recompute queue rows: part 1 %d, part 2 %d; want 1 each", e.vsbQueued(id), e.vsbQueued(newID))
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok {
		e.t.Fatal("the transition is still stored")
	}
	if n := e.stsSplitRows(id); n != 1 {
		e.t.Fatalf("part 1 has %d split audit rows, want 1", n)
	}
	// The job starts by itself or with the next sweep.
	if _, err := e.h.DB.InsertStreamRecomputeJob(e.ctx, e.userID); err != nil {
		e.t.Fatal(err)
	}
	e.srDrain()
	var hasGPS, heatmap bool
	if err := e.pool.QueryRow(e.ctx, `
		SELECT has_gps, EXISTS (SELECT 1 FROM heatmap_lines WHERE activity_id = a.id) FROM activities a WHERE id = $1`, newID).Scan(&hasGPS, &heatmap); err != nil {
		e.t.Fatal(err)
	}
	if !hasGPS || !heatmap {
		e.t.Fatalf("part 2: has_gps=%t, heatmap=%t, want both", hasGPS, heatmap)
	}
}

// While the stored altitude is elevation model altitude the plain split is
// refused and nothing changes; the refusal says the split in one step is
// available. A pending transition to the model is refused the same way.
func TestSplitUnderDEM_PlainSplitRefused(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.stsDEMActivity()
	rev := e.streamsRev(id)
	at := rvtStart.Add(splitAtOffset)

	e.stsRefused(e.stsPostSplit(id, at, false), true, "")
	if e.streamsRev(id) != rev || e.stsSplitRows(id) != 0 {
		t.Fatal("the refused split changed the activity")
	}
	if n := e.vtrCount(`SELECT count(*) FROM activities WHERE user_id = $1`, e.userID); n != 1 {
		t.Fatalf("%d activities, want 1", n)
	}

	// A hike with a pending transition to the model (not applied yet).
	id2, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.vtdRequest(id2)
	e.stsRefused(e.stsPostSplit(id2, at, false), true, "")
	if e.stsSplitRows(id2) != 0 {
		t.Fatal("split with a pending elevation model transition")
	}
}

// The split in one step: 202 with the job and the id of part 2; the
// transition reports the split until the job ran; afterwards part 1 has the
// model altitude and part 2 the recorded altitude. A retried request while
// it is pending keeps the split and its part 2 id; after it ran, the split
// is reported as done.
func TestSplitUnderDEM_OneStep(t *testing.T) {
	e := newSTSEnv(t)
	id, recorded := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)

	acc := e.stsAccepted(e.stsPostSplit(id, at, true))
	if acc.ActivityID != id || acc.SplitAt != at.UTC().Format(time.RFC3339) {
		t.Fatalf("202 body %+v", acc)
	}
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.State != database.ValueTransitionPending || st.Target != valuecheck.SourceDEM || st.Split == nil ||
		st.Split.NewActivityID != acc.NewActivityID || !st.Split.At.Equal(at) {
		t.Fatalf("transition %+v (exists %t), want the pending split", st, ok)
	}
	vc, err := e.h.activityValueCheck(e.ctx, id)
	if err != nil || vc.Elevation.Transition == nil || vc.Elevation.Transition.Split == nil ||
		vc.Elevation.Transition.Split.NewActivityID != acc.NewActivityID {
		t.Fatalf("value_check transition %+v, %v; want the split", vc.Elevation.Transition, err)
	}
	if again := e.stsAccepted(e.stsPostSplit(id, at, true)); again.NewActivityID != acc.NewActivityID {
		t.Fatalf("retried request: part 2 id %s, want %s", again.NewActivityID, acc.NewActivityID)
	}

	counts := e.vsbRun()
	if counts.Failed != 0 || counts.AltitudeRestored != 1 {
		t.Fatalf("job counts %+v, want one restore, no failure", counts)
	}
	e.stsAfterOneStep(id, acc.NewActivityID, recorded, at)

	if rec := e.stsPostSplit(id, at, true); rec.Code != http.StatusOK {
		t.Fatalf("split after it ran: status %d (%s), want 200 already_split", rec.Code, rec.Body.String())
	}
}

// A crash after each step: the resumed run carries out the remaining steps
// once (no second restore, no second split).
func TestSplitUnderDEM_ResumeAfterEachStep(t *testing.T) {
	for _, crashAfter := range []int{1, 2} {
		t.Run([]string{"", "after the restore", "after the split"}[crashAfter], func(t *testing.T) {
			e := newSTSEnv(t)
			id, recorded := e.stsDEMActivity()
			at := rvtStart.Add(splitAtOffset)
			acc := e.stsAccepted(e.stsPostSplit(id, at, true))
			e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)

			item := e.stsClaim()
			if _, res := e.h.restoreAltitudeForSplit(e.ctx, item); res != nil {
				t.Fatalf("restore step: %+v", res)
			}
			fb, _ := e.row(id, valuecheck.MetricElevation)
			if rvtStr(fb.Source) != "dem" || rvtStr(fb.Reason) != "dem_unavailable" {
				t.Fatalf("after the restore: decision %s reason %s, want the dem fallback", rvtStr(fb.Source), rvtStr(fb.Reason))
			}
			if alt := e.firstPositionedAltitude(id); alt == vsbDEM {
				t.Fatal("after the restore: altitude is still the model's")
			}
			if crashAfter == 2 {
				if res := e.h.splitForTransition(e.ctx, item); res != nil {
					t.Fatalf("split step: %+v", res)
				}
				if e.stsActivityCount(acc.NewActivityID) != 1 {
					t.Fatal("split step: part 2 not created")
				}
				// Stopped before the follow-up steps.
				e.exec(`DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`, e.userID, database.JobTypeStreamRecompute)
			}

			counts := e.vsbRun()
			if counts.Failed != 0 || counts.AltitudeRestored != 0 {
				t.Fatalf("resumed job counts %+v, want no restore and no failure", counts)
			}
			e.stsAfterOneStep(id, acc.NewActivityID, recorded, at)
		})
	}
}

// When the model cannot be applied to part 1 any more, part 1 keeps the
// recorded altitude with the dem fallback and the transition fails with the
// model's code; part 2 exists with the recorded altitude.
func TestSplitUnderDEM_LastStepFails(t *testing.T) {
	e := newSTSEnv(t)
	id, recorded := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	acc := e.stsAccepted(e.stsPostSplit(id, at, true))
	e.exec(`DELETE FROM dem.raster_tiles WHERE source LIKE 'lidar_rvt_%'`)
	capabilities.InvalidateCache()

	counts := e.vsbRun()
	if counts.Failed != 1 {
		t.Fatalf("job counts %+v, want one failed row", counts)
	}
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.State != database.ValueTransitionFailed ||
		(st.FailedCode != valueTransitionCodeCoverage && st.FailedCode != valueTransitionCodeCapability) {
		t.Fatalf("transition %+v (exists %t), want failed coverage_partial or capability_unavailable", st, ok)
	}
	if alt := e.firstPositionedAltitude(id); alt == vsbDEM {
		t.Fatal("part 1 has model altitude")
	}
	fb, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(fb.Source) != "dem" || rvtStr(fb.Reason) != "dem_unavailable" || rvtStr(fb.Review) != "open" {
		t.Fatalf("part 1: decision %s reason %s review %s, want the open dem fallback", rvtStr(fb.Source), rvtStr(fb.Reason), rvtStr(fb.Review))
	}
	if c := e.cols(id); rvtStr(c.ElevationSource) == "dem" {
		t.Fatal("part 1: mirror dem over the recorded altitude")
	}
	var want []vsbRow
	for _, r := range recorded {
		if !r.t.Before(at) {
			want = append(want, r)
		}
	}
	vsbSameRows(t, "part 2", e.vsbRows(acc.NewActivityID), want)
	// Failed after the split: no longer in progress; with the tiles back,
	// PUT elevation dem re-applies the model to part 1 (the retry).
	e.stsSplitPending(id, false)
	rvtDEMTile(t, e, vsbDEM)
	capabilities.InvalidateCache()
	if rec := e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"}); rec.Code != http.StatusAccepted {
		t.Fatalf("PUT elevation dem after the failed split: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
}

// A split that fails before the split step (the split point is no longer
// inside the stored stream: split_invalid) no longer blocks elevation
// requests: PUT elevation file is answered on its own merits, not with
// split_in_progress.
func TestSplitUnderDEM_FailedBeforeSplitDoesNotBlock(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	acc := e.stsAccepted(e.stsPostSplit(id, at, true))
	e.exec(`DELETE FROM activity_streams WHERE activity_id = $1 AND time >= $2`, id, at)

	if counts := e.vsbRun(); counts.Failed != 1 {
		t.Fatalf("job counts %+v, want one failed row", counts)
	}
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.State != database.ValueTransitionFailed || st.Split == nil || st.FailedCode != "split_invalid" {
		t.Fatalf("transition %+v (exists %t), want the split failed with split_invalid", st, ok)
	}
	if e.stsSplitRows(id) != 0 || e.stsActivityCount(acc.NewActivityID) != 0 {
		t.Fatal("the failed split split the activity")
	}
	e.stsSplitPending(id, false)
	rec := e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "file"})
	if rec.Code == http.StatusConflict || bytes.Contains(rec.Body.Bytes(), []byte(valueCodeSplitInProgress)) {
		t.Fatalf("PUT elevation file after the failed split: status %d (%s), want no split_in_progress", rec.Code, rec.Body.String())
	}
}

// stsInProgress fails unless rec is 409 split_in_progress with the pending
// split (split_at, new_activity_id).
func (e *rvtEnv) stsInProgress(what string, rec *httptest.ResponseRecorder, at time.Time, newID string) {
	e.t.Helper()
	var b struct {
		Code  string `json:"code"`
		Split struct {
			SplitAt       time.Time `json:"split_at"`
			NewActivityID string    `json:"new_activity_id"`
		} `json:"split"`
	}
	if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &b) != nil || b.Code != valueCodeSplitInProgress ||
		!b.Split.SplitAt.Equal(at) || b.Split.NewActivityID != newID {
		e.t.Fatalf("%s: status %d (%s), want 409 %s with split %s/%s",
			what, rec.Code, rec.Body.String(), valueCodeSplitInProgress, at.Format(time.RFC3339), newID)
	}
}

// stsElevationRequests sends every elevation request path and a split at
// another point; each must be refused with 409 split_in_progress.
func (e *rvtEnv) stsElevationRequests(id string, at time.Time, newID string) {
	e.t.Helper()
	for _, src := range []string{"dem", "file", "recording"} {
		e.stsInProgress("PUT elevation "+src, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": src}), at, newID)
	}
	e.stsInProgress("PUT elevation file with a stale If-Match",
		e.putDecision(id, valuecheck.MetricElevation, `"99"`, map[string]string{"source": "file"}), at, newID)
	e.stsInProgress("DELETE elevation", e.deleteDecision(id, valuecheck.MetricElevation, ""), at, newID)
	e.stsInProgress("correct-elevation", e.postCorrectElevation(id), at, newID)
	e.stsInProgress("reset-elevation", e.postCorrection(id, "reset-elevation"), at, newID)
	e.stsInProgress("split at another point", e.stsPostSplit(id, at.Add(time.Minute), true), at, newID)
}

// stsSplitKept fails unless the elevation transition is still the pending
// split as requested (split_at, part 2 id, requested_at).
func (e *rvtEnv) stsSplitKept(id, newID string, at, requestedAt time.Time) {
	e.t.Helper()
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.Split == nil || st.Split.NewActivityID != newID || !st.Split.At.Equal(at) ||
		!st.RequestedAt.Equal(requestedAt) || st.State != database.ValueTransitionPending {
		e.t.Fatalf("transition after the refused requests %+v (exists %t), want the untouched split", st, ok)
	}
}

// stsSplitPending fails unless value_check.elevation carries split_pending
// as want (and distance never).
func (e *rvtEnv) stsSplitPending(id string, want bool) {
	e.t.Helper()
	vc, err := e.h.activityValueCheck(e.ctx, id)
	if err != nil || vc.Elevation.SplitPending != want || vc.Distance.SplitPending || vc.MovingTime.SplitPending {
		e.t.Fatalf("value_check split_pending: elevation %t, distance %t, %v; want %t",
			vc.Elevation.SplitPending, vc.Distance.SplitPending, err, want)
	}
	raw, _ := json.Marshal(vc.Elevation)
	if wantJSON := fmt.Sprintf(`"split_pending":%t`, want); !bytes.Contains(raw, []byte(wantJSON)) {
		e.t.Fatalf("elevation JSON %s, want %s", raw, wantJSON)
	}
}

// While the split in one step is pending or running, every elevation
// request (value decision PUT/DELETE, correct-elevation, reset-elevation)
// and a split at another point are refused with 409 split_in_progress and
// the transition stays untouched; distance requests still run. The interim
// dem_unavailable fallback after the restore step carries split_pending.
// The split then completes normally and the marker is false again.
func TestSplitUnderDEM_LaterRequestRefusedWhileSplitPending(t *testing.T) {
	e := newSTSEnv(t)
	id, recorded := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	acc := e.stsAccepted(e.stsPostSplit(id, at, true))
	before, _ := e.vtrState(id, valuecheck.MetricElevation)
	e.stsSplitPending(id, true)

	e.stsElevationRequests(id, at, acc.NewActivityID)
	// The same split point without the flag gets the refusal that asks for
	// the flag; with it, the retry keeps the split (TestSplitUnderDEM_OneStep).
	e.stsRefused(e.stsPostSplit(id, at, false), true, "")
	e.stsSplitKept(id, acc.NewActivityID, at, before.RequestedAt)

	// After the restore step: the dem_unavailable fallback is the split's
	// interim state; requests are still refused.
	item := e.stsClaim()
	if _, res := e.h.restoreAltitudeForSplit(e.ctx, item); res != nil {
		t.Fatalf("restore step: %+v", res)
	}
	vc, err := e.h.activityValueCheck(e.ctx, id)
	if err != nil || !vc.Elevation.Fallback || rvtStr(vc.Elevation.ReasonCode) != "dem_unavailable" {
		t.Fatalf("after the restore: fallback %t reason %s, %v; want the dem_unavailable fallback",
			vc.Elevation.Fallback, rvtStr(vc.Elevation.ReasonCode), err)
	}
	e.stsSplitPending(id, true)
	e.stsElevationRequests(id, at, acc.NewActivityID)
	if rec := e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "gps"}); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("PUT distance gps during the split: status %d (%s), want 200 or 202", rec.Code, rec.Body.String())
	}
	e.stsSplitKept(id, acc.NewActivityID, at, before.RequestedAt)

	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
	counts := e.vsbRun()
	if counts.Failed != 0 {
		t.Fatalf("job counts %+v, want no failure", counts)
	}
	e.stsAfterOneStep(id, acc.NewActivityID, recorded, at)
	e.stsSplitPending(id, false)
}

// Without an original with stream points the recorded altitude cannot come
// back: both the plain split and the split in one step are refused with the
// reason. Without model altitude (indoor, no GPS) the flag changes nothing:
// the plain split runs.
func TestSplitUnderDEM_NoOriginalAndIndoor(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	e.exec(`UPDATE activities SET original_file_format = 'manual' WHERE id = $1`, id)
	e.stsRefused(e.stsPostSplit(id, at, false), false, valueTransitionCodeNoOriginal)
	e.stsRefused(e.stsPostSplit(id, at, true), false, valueTransitionCodeNoOriginal)
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok || e.stsSplitRows(id) != 0 {
		t.Fatal("the refused split in one step left a transition or a split")
	}

	indoor, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.exec(`UPDATE activity_streams SET lat = NULL, lng = NULL WHERE activity_id = $1`, indoor)
	e.exec(`UPDATE activities SET is_indoor = true WHERE id = $1`, indoor)
	rec := e.stsPostSplit(indoor, at, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("indoor split with the flag: status %d (%s), want 201", rec.Code, rec.Body.String())
	}
	if _, ok := e.vtrState(indoor, valuecheck.MetricElevation); ok {
		t.Fatal("indoor split queued a transition")
	}
}

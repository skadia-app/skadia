package handler

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// vtdMigrate turns the activity's distance decision into a correction
// carried over from before value decisions (gps, file value unknown).
func (e *rvtEnv) vtdMigrate(id string, total float64) {
	e.t.Helper()
	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)
	e.exec(`UPDATE activities SET distance_m = $2, distance_source = 'computed' WHERE id = $1`, id, total)
	e.exec(`
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin,
			applied_value, reason_code, algorithm_version, review_state, acknowledged_at)
		VALUES ($1, $2, 'distance', 'gps', 'user', $3, 'migrated', 1, 'acknowledged', now())`,
		id, e.userID, total)
}

// A file decision through the decision API on a migrated distance (file
// value unknown) answers 202; the job re-parses the file and stores the
// decision. Clearing the decision takes the same path.
func TestDistanceTransition_PutAndDeleteOnMigratedRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		send func(e *rvtEnv, id string, version int) int
		want string
	}{
		{"put file", func(e *rvtEnv, id string, version int) int {
			return e.putDecision(id, valuecheck.MetricDistance, `"`+itoa(version)+`"`, map[string]string{"source": "file"}).Code
		}, "file"},
		{"delete", func(e *rvtEnv, id string, version int) int {
			return e.deleteDecision(id, valuecheck.MetricDistance, `"`+itoa(version)+`"`).Code
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := newVCEnv(t)
			e.vtrCleanupJobs()
			e.setSwitch(false)
			_, total := rvtTrack()
			fileDist := rvtRound(total * 0.5)
			id, _ := e.activity(rvtFIT(t, fileDist))
			e.vtdMigrate(id, total)
			rev := e.streamsRev(id)
			version := 1

			if code := tc.send(e, id, version); code != http.StatusAccepted {
				t.Fatalf("status %d, want 202", code)
			}
			if st, ok := e.vtrState(id, valuecheck.MetricDistance); !ok || st.State != database.ValueTransitionPending || string(st.Target) != tc.want {
				t.Fatalf("transition %+v (exists %t), want pending %q", st, ok, tc.want)
			}
			if _, err := e.vtrRun(vtrTTL); err != nil {
				t.Fatalf("run: %v", err)
			}
			if got := e.streamsRev(id); got == rev {
				t.Fatal("the job did not re-parse the file")
			}
			r, _ := e.row(id, valuecheck.MetricDistance)
			if !rvtNear(r.FileValue, fileDist, 0.01) || rvtStr(r.FileOrigin) != "device_session" {
				t.Fatalf("file value %s origin %s, want %.2f device_session", rvtF(r.FileValue), rvtStr(r.FileOrigin), fileDist)
			}
			if tc.want == "file" {
				if rvtStr(r.Source) != "file" || rvtStr(r.Origin) != "user" {
					t.Fatalf("decision %s/%s, want user file", rvtStr(r.Source), rvtStr(r.Origin))
				}
			} else if rvtStr(r.Origin) == "user" {
				t.Fatalf("decision %s/%s after clear, want no user decision", rvtStr(r.Source), rvtStr(r.Origin))
			}
			if c := e.cols(id); !rvtNear(c.DistanceM, fileDist, 0.01) {
				t.Fatalf("distance %s, want file %.2f", rvtF(c.DistanceM), fileDist)
			}
			if _, ok := e.vtrState(id, valuecheck.MetricDistance); ok {
				t.Fatal("finished transition kept its row")
			}
		})
	}
}

// A synchronous decision after the claim supersedes the transition: the
// job re-checks it before the re-parse, so nothing is written.
func TestDistanceTransition_SupersededByDecisionAfterClaim(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	e.vtdMigrate(id, total)
	rev := e.streamsRev(id)

	if rec := e.postCorrection(id, "reset-distance"); rec.Code != http.StatusAccepted {
		t.Fatalf("reset-distance: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	items, err := e.h.DB.ClaimValueTransitions(e.ctx, e.userID, valueTransitionBatch, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("claim = %d items, %v; want 1", len(items), err)
	}
	if rec := e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "gps"}); rec.Code != http.StatusOK {
		t.Fatalf("put gps: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	res := e.h.runValueTransition(e.ctx, items[0])
	if !res.Superseded {
		t.Fatalf("result %+v, want superseded", res)
	}
	if _, err := e.h.DB.FinishValueTransition(e.ctx, items[0], res); err != nil {
		t.Fatal(err)
	}
	if got := e.streamsRev(id); got != rev {
		t.Fatalf("a superseded transition re-parsed the file (streams_rev %d → %d)", rev, got)
	}
	if r, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "user" {
		t.Fatalf("decision %s/%s, want user gps", rvtStr(r.Source), rvtStr(r.Origin))
	}
	if _, ok := e.vtrState(id, valuecheck.MetricDistance); ok {
		t.Fatal("superseded transition kept its row")
	}
}

// A job that stops before its item finished leaves the row pending; the
// next job completes it.
func TestDistanceTransition_RestartResumes(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))

	if rec := e.postCorrection(id, "correct-distance"); rec.Code != http.StatusAccepted {
		t.Fatalf("correct-distance: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	// The first process claims the job and dies without running anything.
	if job := e.vtrClaim("dead-worker", vtrTTL); job == nil {
		t.Fatal("no job to claim")
	}
	if st, ok := e.vtrState(id, valuecheck.MetricDistance); !ok || st.State != database.ValueTransitionPending {
		t.Fatalf("transition %+v (exists %t), want pending", st, ok)
	}
	e.exec(`UPDATE background_jobs SET lease_until = now() - interval '1 minute' WHERE user_id = $1`, e.userID)
	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	if r, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "user" {
		t.Fatalf("decision %s/%s, want user gps", rvtStr(r.Source), rvtStr(r.Origin))
	}
}

// An unreadable original fails the migrated reset's transition with
// no_original_file when it vanishes after the request.
func TestDistanceTransition_OriginalMissingFailsPermanently(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, fileID := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	e.vtdMigrate(id, total)

	if rec := e.postCorrection(id, "reset-distance"); rec.Code != http.StatusAccepted {
		t.Fatalf("reset-distance: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	e.fs.mu.Lock()
	delete(e.fs.blobs, fileID)
	e.fs.mu.Unlock()
	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	st, ok := e.vtrState(id, valuecheck.MetricDistance)
	if !ok || st.State != database.ValueTransitionFailed || st.FailedCode != valueTransitionCodeNoOriginal {
		t.Fatalf("transition %+v (exists %t), want failed no_original_file", st, ok)
	}
	if r, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r.Source) != "gps" {
		t.Fatalf("decision %s, want unchanged gps", rvtStr(r.Source))
	}
}

// Value decision paths start no request-bound goroutine: their jobs are
// rows drained by the lease worker.
func TestValueDecisionPathsStartNoGoroutines(t *testing.T) {
	for _, f := range []string{"corrections.go", "value_decisions.go", "elevation.go", "helpers.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "shutdown.Go") || strings.Contains(string(b), "GoManaged") || strings.Contains(string(b), "startResetJob") {
			t.Errorf("%s still starts a request-bound job", f)
		}
	}
}

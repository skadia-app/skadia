package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func (f sportFlowFixture) timedRecording(t *testing.T, sport string) string {
	t.Helper()
	id := f.activity(t, buildReprocessSportTestGPX(sport), sportFlowActivity{sportType: sport, parsedSportType: sport})
	f.reprocess(t, id, "streams", "metrics")
	return id
}

func TestSportChangeMovingTimeAfterEdit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source valuecheck.Source
	}{
		{"file", valuecheck.SourceFile},
		{"recording", valuecheck.SourceRecording},
		{"gap fill", valuecheck.SourceFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newSportFlowFixture(t)
			db := f.h.DB
			id := f.timedRecording(t, "walking")
			if _, err := db.ApplyActivityTotals(ctx, id, database.TotalsOptions{UserDecision: &database.UserDecision{
				Metric: valuecheck.MetricMovingTime, Source: tc.source,
			}}); err != nil {
				t.Fatal(err)
			}
			want := 600
			if tc.source == valuecheck.SourceRecording {
				// The separate recording estimate counts time outside stops.
				want = f.windowState(t, id).moving
			}
			if tc.name == "gap fill" {
				// The additional data supplies a sport, not a replacement recording.
				if _, err := f.pool.Exec(ctx, `UPDATE activities SET sport_type='generic',file_id=NULL
					WHERE user_id=$1 AND id=$2`, f.userID, id); err != nil {
					t.Fatal(err)
				}
				if _, err := db.EnrichImportedActivity(ctx, f.userID, id, &model.ActivityData{SportType: "running", MovingTimeS: 123}, false); err != nil {
					t.Fatal(err)
				}
			} else if _, err := db.UpdateActivity(ctx, id, f.userID, &model.ActivityUpdate{SportType: new("running")}); err != nil {
				t.Fatal(err)
			}
			job, err := db.GetLatestBackgroundJobByType(ctx, f.userID, database.JobTypeSportChanges)
			if err != nil {
				t.Fatal(err)
			}
			if job != nil {
				runSportChanges(t, f.h, f.userID)
			}
			var moving, file int
			var chosen, pending bool
			err = f.pool.QueryRow(ctx, `SELECT a.moving_time_s, d.file_value::int,
				d.origin='user' AND d.source=$3, EXISTS(SELECT FROM activity_sport_changes WHERE activity_id=a.id)
				FROM activities a JOIN activity_value_decisions d ON d.activity_id=a.id
				WHERE a.user_id=$1 AND a.id=$2 AND a.sport_type='running' AND d.metric='moving_time'`,
				f.userID, id, tc.source).Scan(&moving, &file, &chosen, &pending)
			if err != nil || moving != want || file != 600 || !chosen || pending || job == nil {
				t.Fatalf("moving=%d want %d, file=%d want 600, selected=%v pending=%v job=%v: %v", moving, want, file, chosen, pending, job != nil, err)
			}
		})
	}
}

func TestSportChangeBulkRuleThresholds(t *testing.T) {
	ctx := t.Context()
	f := newSportFlowFixture(t)
	walk, hike, ride := f.timedRecording(t, "walking"), f.timedRecording(t, "hiking"), f.timedRecording(t, "cycling")
	rule := ruleSafetyRule(t, f.pool, f.userID, true, nil, `[{"action":"set_sport_type","params":{"sport_type":"running"}}]`)
	if _, err := f.pool.Exec(ctx, `UPDATE automation_rules SET apply_retroactively=true WHERE user_id=$1 AND id=$2`, f.userID, rule); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	f.h.ApplyRules(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/apply", f.userID, "", ""))
	var result struct {
		JobID string `json:"job_id"`
	}
	if rr.Code != http.StatusAccepted || json.Unmarshal(rr.Body.Bytes(), &result) != nil || waitForJobEnd(t, f.pool, result.JobID) != "completed" {
		t.Fatalf("bulk rule: %d %s", rr.Code, rr.Body)
	}
	var changed, queued int
	err := f.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE a.sport_type='running'),
		count(*) FILTER (WHERE c.moving_time AND a.id<>$2)
		FROM activities a LEFT JOIN activity_sport_changes c ON c.activity_id=a.id
		WHERE a.user_id=$1`, f.userID, ride).Scan(&changed, &queued)
	n, countErr := f.h.DB.CountSportChanges(ctx, f.userID)
	if err != nil || countErr != nil || changed != 3 || queued != 2 || n != 2 {
		t.Fatalf("running=%d queued walking and hiking=%d total due=%d: %v %v", changed, queued, n, err, countErr)
	}
	runSportChanges(t, f.h, f.userID)
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM activity_sport_changes q
		JOIN activities a ON a.id=q.activity_id WHERE a.user_id=$1`, f.userID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("remaining requests=%d: %v", queued, err)
	}
	for _, id := range []string{walk, hike} {
		if got := f.windowState(t, id).moving; got != 600 {
			t.Fatalf("moving=%d want 600", got)
		}
	}
}

func TestSportChangeImportSuppliesTime(t *testing.T) {
	ctx := t.Context()
	f := newSportFlowFixture(t)
	db := f.h.DB
	id := f.timedRecording(t, "walking")
	if changed, err := db.ApplyRuleChange(ctx, f.userID, id, "sport_type", "cycling"); err != nil || !changed {
		t.Fatalf("rule changed=%t: %v", changed, err)
	}
	var file string
	if err := f.pool.QueryRow(ctx, `UPDATE activities SET timer_time_s=400 WHERE user_id=$1 AND id=$2 RETURNING file_id::text`, f.userID, id).Scan(&file); err != nil {
		t.Fatal(err)
	}
	f.fs.mu.Lock()
	delete(f.fs.blobs, file)
	f.fs.mu.Unlock()
	// The importer still has the parsed original. Falling back to the stored
	// points and their shorter timer would overwrite its 600 seconds with 400.
	correction := &database.SportCorrection{SportType: "running", Recording: parseReprocessSportTestGPX(t, "walking")}
	if ok, err := db.SettleReportedSport(ctx, f.userID, id, nil, correction); err != nil || !ok {
		t.Fatalf("correction applied=%t: %v", ok, err)
	}
	if got := f.windowState(t, id).moving; got != 600 {
		t.Fatalf("after correction: %d", got)
	}
	runSportChanges(t, f.h, f.userID)
	if got := f.windowState(t, id).moving; got != 600 {
		t.Fatalf("after refresh: %d want 600", got)
	}
}

// The second lap has a total but no points, so only the file supplies the
// whole time. No original is linked that the refresh could read again.
func TestSportChangeKeepsReplacementTime(t *testing.T) {
	ctx := t.Context()
	f := newSportFlowFixture(t)
	db := f.h.DB
	raw := bytes.Replace(buildReprocessSportTestTCX(), []byte(`Sport="Other"`), []byte(`Sport="Running"`), 1)
	raw = bytes.Replace(raw, []byte(`</Lap></Activity>`), []byte(`</Lap><Lap StartTime="2021-06-13T07:20:00Z"><TotalTimeSeconds>300</TotalTimeSeconds><DistanceMeters>500</DistanceMeters></Lap></Activity>`), 1)
	data, err := tcximport.ParseTCX(bytes.NewReader(raw), "synthetic.tcx")
	if err != nil {
		t.Fatal(err)
	}
	data.FileHash = "synthetic-replacement"
	existing := *data
	existing.SportType = "walking"
	act, err := db.InsertActivity(ctx, f.userID, &existing)
	if err != nil {
		t.Fatal(err)
	}
	svc := importer.NewService(db, nil, nil)
	defer svc.Close()
	reported := &importer.PlatformSport{Source: "strava", Reported: importer.SportSnapshot{Sport: "running"}, Corrects: true}
	reported.Apply(data)
	result, err := svc.ProcessActivity(ctx, f.userID, data, nil, importer.ImportMetadata{
		SourcePlatform: "strava", ConflictStrategy: importer.StrategyReplaceAll, PreserveExistingSport: true, PlatformSport: reported,
	})
	if err != nil || !result.ShouldPostProcess() || result.ActivityID != act.ID {
		t.Fatalf("replace: %+v %v", result, err)
	}
	if err := svc.PostProcess(ctx, f.userID, act.ID, data, "", "tcx", "synthetic.tcx", result.Origin()); err != nil {
		t.Fatal(err)
	}
	// The change of sport still needs its remaining refresh.
	if n, err := db.CountSportChanges(ctx, f.userID); err != nil || n != 1 {
		t.Fatalf("requests=%d: %v", n, err)
	}
	runSportChanges(t, f.h, f.userID)
	if got := f.windowState(t, act.ID); got.moving != 900 {
		t.Fatalf("moving=%d want 900", got.moving)
	}
}

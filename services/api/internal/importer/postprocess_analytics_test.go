package importer

import (
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
)

// A normal indoor run exercises both calculations on the stream loaded by the
// import, without using a weather service or any external recording.
func TestPostProcessComputesRunningFormAndBestEfforts(t *testing.T) {
	e := newIVEnv(t)
	e.svc.BestEfforts = &bestefforts.Service{Store: e.db}
	data := indoorData("running", "synthetic-running-form", false)
	for i := range data.Streams {
		data.Streams[i].GroundContactTimeMs = new(int16(250))
		data.Streams[i].Cadence = new(int16(180))
	}

	id, _ := e.importNew(data, StrategySkip)
	var tier int
	var duty float64
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT COALESCE(running_form_tier, 0), COALESCE(running_form_duty_factor, -1) FROM activities WHERE id = $1`, id).Scan(&tier, &duty); err != nil {
		t.Fatal(err)
	}
	if tier != 1 || math.Abs(duty-0.75) > 1e-5 {
		t.Fatalf("running form tier=%d duty=%g, want tier 1 and duty 0.75", tier, duty)
	}
	if n := e.count(`SELECT count(*) FROM best_efforts WHERE activity_id = $1 AND sport_group = 'running_indoor' AND category = 'dist_1km'`, id); n != 1 {
		t.Fatalf("expected one 1 km best effort for the imported run, got %d", n)
	}
}

func TestPostProcessClearsRunningFormForNonRunningActivity(t *testing.T) {
	e := newIVEnv(t)
	data := indoorData("cycling", "synthetic-non-running-form", false)
	res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "webui", ConflictStrategy: StrategySkip})
	if err != nil || !res.ShouldPostProcess() {
		t.Fatalf("create: %+v %v", res, err)
	}
	// Model a previously computed summary left on a record after its sport has
	// changed, before the next import refreshes it.
	e.exec(`UPDATE activities SET running_form_duty_factor = 0.75,
		running_form_vertical_ratio = 0.08, running_form_gct_asymmetry_pct = 1,
		running_form_fatigue_duty = 2, running_form_fatigue_vr = 3, running_form_tier = 3
		WHERE id = $1`, res.ActivityID)
	if err := e.svc.PostProcess(e.ctx, e.user, res.ActivityID, data, "", "fit", "synthetic.fit", res.Origin()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM activities WHERE id = $1
		AND running_form_duty_factor IS NULL AND running_form_vertical_ratio IS NULL
		AND running_form_gct_asymmetry_pct IS NULL AND running_form_fatigue_duty IS NULL
		AND running_form_fatigue_vr IS NULL AND running_form_tier IS NULL`, res.ActivityID); n != 1 {
		t.Fatal("postprocess did not clear the stale running-form metrics")
	}
}

package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type fusionWeatherProbe struct {
	locationWeatherProbe
	cancel context.CancelFunc
}

func (p *fusionWeatherProbe) FetchReadings(ctx context.Context, reqs []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	if p.cancel != nil {
		p.cancel()
	}
	return p.locationWeatherProbe.FetchReadings(ctx, reqs)
}

func TestFusionEnrichmentRules(t *testing.T) {
	for _, variant := range []string{"success", "weather failure", "cancelled"} {
		t.Run(variant, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h, db, owner, _ := systemSyncHandlerEnv(t)
			probe := &fusionWeatherProbe{}
			switch variant {
			case "weather failure":
				probe.err = errors.New("weather unavailable")
			case "cancelled":
				probe.cancel = cancel
			}
			h.Stage1Deps = &enrichment.Stage1Deps{Weather: probe, Geocoder: offlineImport{}}
			start := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
			gear := pipelineGear(t, db, owner, "Fusion", false)
			field := `{"field":"weather_temp_min_c","op":"eq","value":12}`
			if variant == "weather failure" {
				field = `{"field":"sport_type","op":"eq","value":"cycling"}`
			}
			actions := `[{"action":"notify","params":{"template":"No delivery"}},{"action":"set_gear","params":{"gear_id":"` + gear + `"}}]`
			if _, err := db.Pool.Exec(ctx, `INSERT INTO automation_rules(user_id,name,trigger_event,conditions,actions)
				VALUES($1,'Fusion test','on_enrichment_complete',$2::jsonb,$3::jsonb)`, owner, "["+field+"]", actions); err != nil {
				t.Fatal(err)
			}
			var id string
			if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at,ended_at,has_gps)
				VALUES($1,'cycling',$2,$3,true) RETURNING id`, owner, start, start.Add(time.Hour)).Scan(&id); err != nil {
				t.Fatal(err)
			}
			unlock, err := db.AcquireActivityPostProcessLock(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			data := &model.ActivityData{SportType: "cycling", HasGPS: true, StartLat: 21, StartLng: 22,
				StartedAt: start, EndedAt: start.Add(time.Hour), ElapsedTimeS: 3600}
			err = h.runFusionEnrichment(ctx, owner, id, data, nil)
			if (variant == "success") != (err == nil) || probe.calls != 1 {
				t.Fatalf("weather calls=%d err=%v", probe.calls, err)
			}
			var valid bool
			if err := db.Pool.QueryRow(t.Context(), `SELECT ('weather'=ANY(rule_unavailable_sources))=$3
				AND cardinality(rule_pending_gear_ids)=0 AND NOT ('processing'=ANY(rule_unavailable_sources))
				FROM activities WHERE id=$1 AND user_id=$2`, id, owner, variant != "success").Scan(&valid); err != nil || !valid {
				t.Fatalf("unexpected weather or pending state: %v", err)
			}
			if variant != "cancelled" {
				checkPipelineGear(t, db, owner, id, gear, "rule", 0)
			}
		})
	}
}

func TestFusionEnrichmentClaimRetriesAfterWeatherMarkerFailure(t *testing.T) {
	ctx := t.Context()
	h, db, owner, _ := systemSyncHandlerEnv(t)
	probe := &fusionWeatherProbe{}
	h.Stage1Deps = &enrichment.Stage1Deps{Weather: probe, Geocoder: offlineImport{}}
	id := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activities
		(id,user_id,sport_type,started_at,ended_at,has_gps,location_lat,location_lng,rule_unavailable_sources)
		VALUES($1,$2,'cycling','2026-03-10 10:00Z','2026-03-10 11:00Z',true,21,22,ARRAY['light'])`, id, owner); err != nil {
		t.Fatal(err)
	}
	params := fusionFinalizeParams{userID: owner, merged: &model.Activity{ID: id}}
	func() {
		fn := "fail_fusion_weather_" + id[:8]
		if _, err := db.Pool.Exec(ctx, `
			CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'weather marker rejected'; END $$;
			CREATE TRIGGER `+fn+` BEFORE UPDATE OF rule_unavailable_sources ON activities FOR EACH ROW
			WHEN (NEW.id='`+id+`'::uuid AND 'weather'=ANY(NEW.rule_unavailable_sources)) EXECUTE FUNCTION `+fn+`();`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Pool.Exec(context.Background(), `DROP TRIGGER `+fn+` ON activities; DROP FUNCTION `+fn+`();`); err != nil {
				t.Error(err)
			}
		}()
		h.postCommitFusionCleanup(ctx, params)
	}()
	var retryable bool
	if err := db.Pool.QueryRow(ctx, `SELECT enrichment_status='pending' AND rule_unavailable_sources=ARRAY['light']
		FROM activities WHERE id=$1 AND user_id=$2`, id, owner).Scan(&retryable); err != nil || !retryable || probe.calls != 0 {
		t.Fatalf("retryable=%t weather calls=%d err=%v", retryable, probe.calls, err)
	}
	h.postCommitFusionCleanup(ctx, params)
	if probe.calls != 1 {
		t.Fatalf("weather calls on retry=%d, want 1", probe.calls)
	}
}

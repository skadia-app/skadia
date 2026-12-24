package database

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The parser metrics UPDATE leaves the governed totals to
// ApplyActivityTotalsTx.
func TestBuildActivityMetricsUpdateSQL_NoGovernedTotals(t *testing.T) {
	data := &model.ActivityData{
		StartedAt: time.Date(2034, 1, 2, 3, 4, 5, 0, time.UTC), DistanceM: 1000, ElevationGainM: 10,
		ElevationLossM: 10, MovingTimeS: 600, AvgSpeedMS: 1.5, MaxSpeedMS: 3, MaxElevationM: 120,
	}
	for _, withSport := range []bool{false, true} {
		q, _ := buildActivityMetricsUpdateSQL("a", data, withSport)
		for _, col := range []string{"distance_m", "elevation_gain_m", "elevation_loss_m", "moving_time_s",
			"avg_speed_ms", "max_speed_ms", "distance_source", "elevation_source"} {
			if regexp.MustCompile(`\b` + col + ` =`).MatchString(q) {
				t.Errorf("sport %t: UPDATE sets %s", withSport, col)
			}
		}
		if !strings.Contains(q, "max_elevation_m =") || !strings.Contains(q, "elapsed_time_s =") {
			t.Errorf("sport %t: non-governed metrics missing from %s", withSport, q)
		}
	}
}

func TestFileTotalsFromData(t *testing.T) {
	ft := FileTotalsFromData(&model.ActivityData{
		DistanceM: 1000, MovingTimeS: 600, MaxSpeedMS: 3,
		TotalsOrigins: model.TotalsOrigins{Distance: model.OriginDeviceSession},
	})
	if !vtNear(ft.DistanceM, 1000) || !vtNear(ft.MovingTimeS, 600) || !vtNear(ft.MaxSpeedMS, 3) ||
		ft.ElevationGainM != nil || ft.ElevationLossM != nil || ft.AvgSpeedMS != nil ||
		ft.Origins.Distance != model.OriginDeviceSession {
		t.Fatalf("FileTotalsFromData = %+v", ft)
	}
	// The values of an edit window count also when they are 0.
	edited := model.TotalsOrigins{Distance: model.OriginEdited}
	if ft := FileTotalsFromData(&model.ActivityData{TotalsOrigins: edited}); !vtNear(ft.DistanceM, 0) ||
		!vtNear(ft.AvgSpeedMS, 0) || !vtNear(ft.MaxSpeedMS, 0) {
		t.Fatalf("window without movement: %+v", ft)
	}
	if ft := FileTotalsFromData(&model.ActivityData{DistanceM: 500, AvgSpeedMS: 2, TotalsOrigins: edited}); !vtNear(ft.DistanceM, 500) ||
		!vtNear(ft.AvgSpeedMS, 2) || ft.MaxSpeedMS != nil {
		t.Fatalf("window without recorded speed: %+v", ft)
	}
}

// altitudeIsDEM follows the caller's stream rewrite, else the stored
// dem_unavailable fallback.
func TestTotalsStateAltitudeIsDEM(t *testing.T) {
	dem := &valueDecision{Source: valuecheck.SourceDEM, Origin: valuecheck.OriginUser}
	for _, c := range []struct {
		name     string
		decision *valueDecision
		reason   string
		stream   DEMStreamState
		user     *UserDecision
		want     bool
	}{
		{name: "no decision", want: false},
		{name: "dem stored", decision: dem, want: true},
		{name: "dem stored, fallback", decision: dem, reason: valueReasonDEMUnavailable, want: false},
		{name: "dem stored, other fallback", decision: dem, reason: valueReasonSourceUnavailable, want: true},
		{name: "rewrite applied over fallback", decision: dem, reason: valueReasonDEMUnavailable, stream: DEMStreamApplied, want: true},
		{name: "rewrite uncorrected", decision: dem, stream: DEMStreamUncorrected, want: false},
		{name: "rewrite state without dem decision", stream: DEMStreamApplied, want: false},
		{name: "dem stored, altitude restored", decision: dem, stream: DEMStreamRestored, want: false},
		{name: "user sets dem without rewrite", user: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM}, want: false},
		{name: "user sets dem with rewrite", user: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM}, stream: DEMStreamApplied, want: true},
		{name: "user sets dem, fallback", user: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM}, stream: DEMStreamUncorrected, want: false},
	} {
		st := totalsState{
			Rows:      map[valuecheck.Metric]valueRow{valuecheck.MetricElevation: {Exists: c.decision != nil, Decision: c.decision, ReasonCode: c.reason}},
			Decisions: map[valuecheck.Metric]*valueDecision{},
			DEMStream: c.stream, UserDecision: c.user,
		}
		if c.decision != nil {
			st.Decisions[valuecheck.MetricElevation] = c.decision
		}
		if got := st.altitudeIsDEM(); got != c.want {
			t.Errorf("%s: altitudeIsDEM = %t, want %t", c.name, got, c.want)
		}
	}
}

// A dem decision whose altitude is the recorded one falls back to the file
// value with reason dem_unavailable; without a check the stored fallback
// stands with its reason.
func TestPlanActivityTotals_DEMUnavailableFallback(t *testing.T) {
	dem := valuecheck.SourceDEM
	decision := &valueDecision{Source: dem, Origin: valuecheck.OriginUser}
	st := totalsState{
		Rows: map[valuecheck.Metric]valueRow{
			valuecheck.MetricElevation: {Exists: true, Decision: decision, FileValue: new(300.0), FileLossValue: new(290.0),
				FileOrigin: model.OriginDeviceSession, AppliedValue: new(250.0), AppliedLossValue: new(240.0),
				ReviewState: valueReviewAcknowledged, Version: 2},
		},
		Decisions: map[valuecheck.Metric]*valueDecision{valuecheck.MetricElevation: decision},
		File:      totalsFile{Elevation: fileMetric{Value: new(300.0), Loss: new(290.0), Origin: model.OriginDeviceSession}},
		Columns:   totalsColumns{ElevationGainM: new(250.0), ElevationLossM: new(240.0), ElevationSource: "dem"},
		DEMStream: DEMStreamUncorrected,
	}
	// The check over recorded altitude offers recording, not dem.
	res := &valuecheck.Result{Elevation: valuecheck.MetricResult{
		Metric: valuecheck.MetricElevation, Verdict: valuecheck.VerdictPlausible,
		Eligibility: valuecheck.MetricEligibility{Status: valuecheck.EligibilityChecked},
		Candidates: []valuecheck.Candidate{{Source: valuecheck.SourceRecording, Value: 280, LossValue: new(270.0),
			Quality: valuecheck.Quality{Tier: valuecheck.TierGood}}},
	}}
	p, err := planActivityTotals(st, res, nil, totalsSettings{AutoCorrection: true})
	if err != nil {
		t.Fatal(err)
	}
	e := p.Metrics[valuecheck.MetricElevation]
	if !e.Fallback || e.Decision == nil || e.Decision.Source != dem || e.ReasonCode != valueReasonDEMUnavailable || e.Review != valueReviewOpen {
		t.Fatalf("plan %+v", e)
	}
	if !vtNear(p.Columns.ElevationGainM, 300) || !vtNear(p.Columns.ElevationLossM, 290) || p.Columns.ElevationSource != "device" {
		t.Fatalf("columns %+v", p.Columns)
	}

	// Stored fallback, no check: it stands, reason kept, acknowledged review kept.
	row := st.Rows[valuecheck.MetricElevation]
	row.ReasonCode, row.ReviewState, row.AppliedValue, row.AppliedLossValue = valueReasonDEMUnavailable, valueReviewAcknowledged, new(300.0), new(290.0)
	st.Rows[valuecheck.MetricElevation] = row
	st.DEMStream = DEMStreamUnchanged
	p, err = planActivityTotals(st, nil, nil, totalsSettings{AutoCorrection: true})
	if err != nil {
		t.Fatal(err)
	}
	e = p.Metrics[valuecheck.MetricElevation]
	if !e.Fallback || e.ReasonCode != valueReasonDEMUnavailable || e.Review != valueReviewAcknowledged || !vtNear(p.Columns.ElevationGainM, 300) {
		t.Fatalf("no-check plan %+v columns %+v", e, p.Columns)
	}
}

func TestApplyActivityTotals_DEMStreamNeedsCheck(t *testing.T) {
	db := &DB{}
	_, err := db.ApplyActivityTotalsTx(context.Background(), nil, "a", TotalsOptions{SkipCheck: true, DEMStream: DEMStreamApplied})
	if err == nil || !strings.Contains(err.Error(), "DEMStream needs the check") {
		t.Fatalf("err = %v", err)
	}
	if errors.Is(err, ErrInvalidValueDecision) {
		t.Fatalf("not a decision error: %v", err)
	}
}

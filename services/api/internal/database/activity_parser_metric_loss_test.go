package database

import (
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestParserMetricNullColumnsUsesReplayValidity(t *testing.T) {
	data := &model.ActivityData{
		TotalCalories: 0, TotalCaloriesValid: true,
		AerobicTrainingEffect: 0, AerobicTrainingEffectValid: true,
		AnaerobicTrainingEffect: 1.7, AnaerobicTrainingEffectValid: true,
		AvgStepLengthMm: new(0.0),
	}
	columns, session := parserMetricProjection(data, parserMetricsOptions{keepFusionOrigin: true}, []string{"total_calories", "avg_step_length_mm"})
	if len(session) != 2 || *session["total_calories"].(*int) != 0 || *session["avg_step_length_mm"].(*float64) != 0 {
		t.Fatalf("recorded zeros were not selected: %v", session)
	}
	if slices.Contains(columns, "source") || slices.Contains(columns, "source_device") {
		t.Fatal("fusion replay projects donor lineage")
	}
	for _, column := range []string{"total_calories", "aerobic_training_effect", "anaerobic_training_effect", "avg_step_length_mm"} {
		if slices.Contains(columns, column) {
			t.Errorf("valid recorded metric %s treated as absent", column)
		}
	}
	// Cover every writer group, including untyped NULLs, nil pointers and
	// nil slices, and a scalar whose existing replay policy treats zero as NULL.
	for _, column := range []string{"training_load_peak", "total_work_j", "avg_power_position_w", "avg_depth_m", "vo2max_ml_kg_min", "gps_accuracy_m"} {
		if !slices.Contains(columns, column) {
			t.Errorf("missing replay NULL column %s", column)
		}
	}
	// Only added when missing, so a replay cannot lose them.
	if slices.Contains(columns, "workout_feel") || slices.Contains(columns, "workout_rpe") {
		t.Error("replay clears the feel or effort")
	}
	if slices.Contains(columns, "is_indoor") {
		t.Fatal("false boolean treated as NULL")
	}

	data.TotalCaloriesValid = false
	data.AerobicTrainingEffectValid = false
	data.AnaerobicTrainingEffect, data.AnaerobicTrainingEffectValid = 0, false
	data.AvgStepLengthMm = nil
	columns, _ = parserMetricProjection(data, parserMetricsOptions{}, nil)
	for _, column := range []string{"total_calories", "aerobic_training_effect", "anaerobic_training_effect", "avg_step_length_mm"} {
		if !slices.Contains(columns, column) {
			t.Errorf("absent metric %s not found in replay NULLs", column)
		}
	}
}

func TestParserMetricsSQLPreservesOnlyAuditedFusionOrigin(t *testing.T) {
	data := &model.ActivityData{Source: "Donor", SourceDevice: "Recorder"}
	ordinary, _ := buildParserMetricsSQL("id", data, parserMetricsOptions{})
	fused, _ := buildParserMetricsSQL("id", data, parserMetricsOptions{keepFusionOrigin: true})
	assigned := func(query, column string) bool {
		return strings.Contains(query, " SET "+column+" = ") || strings.Contains(query, ", "+column+" = ")
	}
	for _, column := range []string{"source", "source_device"} {
		if !assigned(ordinary, column) || assigned(fused, column) {
			t.Errorf("assignment for %s: ordinary=%t fusion=%t", column, assigned(ordinary, column), assigned(fused, column))
		}
	}
}

package database

import (
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestWorkoutContentHashV1Golden(t *testing.T) {
	workout := model.WorkoutRecord{
		ID: "ignored", Name: new("Pool <test>"), Description: new("Tést"), Sport: new(int16(0)), SubSport: new(int16(1)),
		Capabilities: new(int64(32)), NumValidSteps: new(int16(3)), PoolLengthM: new(25.1), PoolLengthUnit: new("m"),
		SourceHash: "ignored", ActivityCount: new(4),
	}
	steps := []model.WorkoutStepRecord{
		{MessageIndex: 2, StepName: new("second")},
		{MessageIndex: 0, StepName: new("warmup"), Notes: new("&"), DurationType: new(int16(0)), DurationValue: new(int32(42)),
			TargetType: new(int16(1)), TargetValue: new(int32(2)), CustomTargetLow: new(int32(3)), CustomTargetHigh: new(int32(4)),
			Intensity: new(int16(5)), ExerciseCategory: new(int16(6)), ExerciseName: new(int16(7)), ExerciseWeightKg: new(0.1),
			WeightDisplayUnit: new(int16(8)), Equipment: new(int16(9)), SecondaryTargetType: new(int16(10)),
			SecondaryTargetValue: new(int32(11)), SecondaryCustomTargetLow: new(int32(12)), SecondaryCustomTargetHigh: new(int32(13))},
		{MessageIndex: 2, StepName: new("third")},
	}
	want := `{"Workout":{"name":"Pool \u003ctest\u003e","description":"Tést","sport":0,"sub_sport":1,"num_valid_steps":3,"pool_length_m":25.100000381469727,"pool_length_unit":"m","source_hash":""},"Steps":[{"message_index":0,"step_name":"warmup","notes":"\u0026","duration_type":0,"duration_value":42,"target_type":1,"target_value":2,"custom_target_low":3,"custom_target_high":4,"intensity":5,"exercise_category":6,"exercise_name":7,"exercise_weight_kg":0.10000000149011612,"weight_display_unit":8,"equipment":9,"secondary_target_type":10,"secondary_target_value":11,"secondary_custom_target_low":12,"secondary_custom_target_high":13},{"message_index":2,"step_name":"second"},{"message_index":2,"step_name":"third"}]}`
	encoded, err := workoutContentJSONV1(workout, steps)
	if err != nil || string(encoded) != want {
		t.Fatalf("V1 JSON = %s, %v; want %s", encoded, err, want)
	}
	got, err := workoutContentHash(workout, steps)
	if expected := fmt.Sprintf("%x", sha256.Sum256([]byte(want))); err != nil || got != expected {
		t.Fatalf("content hash = %q, %v; want %q", got, err, expected)
	}
	if steps[0].MessageIndex != 2 || *steps[1].ExerciseWeightKg != 0.1 {
		t.Fatal("encoding changed caller-owned steps")
	}
}

func TestWorkoutContentHashV1EmptyAndStoredHashes(t *testing.T) {
	empty := `{"Workout":{"source_hash":""},"Steps":[]}`
	for _, steps := range [][]model.WorkoutStepRecord{nil, {}} {
		encoded, err := workoutContentJSONV1(model.WorkoutRecord{}, steps)
		if err != nil || string(encoded) != empty {
			t.Errorf("empty V1 JSON = %s, %v; want %s", encoded, err, empty)
		}
		got, err := workoutContentHash(model.WorkoutRecord{}, steps)
		if want := fmt.Sprintf("%x", sha256.Sum256([]byte(empty))); err != nil || got != want {
			t.Errorf("empty content hash = %q, %v; want %q", got, err, want)
		}
	}
	workout := model.WorkoutRecord{Name: new("Strength"), Sport: new(int16(10)), NumValidSteps: new(int16(2)), PoolLengthM: new(33.33)}
	steps := []model.WorkoutStepRecord{{MessageIndex: 0, TargetValue: new(int32(12)), ExerciseWeightKg: new(22.7)}, {MessageIndex: 1, Notes: new("Slow")}}
	const stored = "0516e17f015c98bb59806d7dd2a40888a553c2da4abd6d11530d684e167d3dac"
	if got, err := workoutContentHash(workout, steps); err != nil || got != stored {
		t.Fatalf("established hash = %q, %v; want %q", got, err, stored)
	}
}

func TestInsertWorkoutStepsSkipsEmptyBatch(t *testing.T) {
	// No transaction is needed for an empty list.
	if err := insertWorkoutSteps(t.Context(), nil, "unused", nil); err != nil {
		t.Fatal(err)
	}
}

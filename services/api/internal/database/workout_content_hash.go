package database

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The V1 content projection preserves the bytes of stored workout identities,
// independently of the API records. Field names, order and omission rules
// are part of this encoding; adding new identity fields needs a deliberate
// compatibility decision. The empty SourceHash is retained for existing hashes.
type workoutHeaderV1 struct {
	Name           *string  `json:"name,omitempty"`
	Description    *string  `json:"description,omitempty"`
	Sport          *int16   `json:"sport,omitempty"`
	SubSport       *int16   `json:"sub_sport,omitempty"`
	NumValidSteps  *int16   `json:"num_valid_steps,omitempty"`
	PoolLengthM    *float64 `json:"pool_length_m,omitempty"`
	PoolLengthUnit *string  `json:"pool_length_unit,omitempty"`
	SourceHash     string   `json:"source_hash"`
}

type workoutStepV1 struct {
	MessageIndex              int16    `json:"message_index"`
	StepName                  *string  `json:"step_name,omitempty"`
	Notes                     *string  `json:"notes,omitempty"`
	DurationType              *int16   `json:"duration_type,omitempty"`
	DurationValue             *int32   `json:"duration_value,omitempty"`
	TargetType                *int16   `json:"target_type,omitempty"`
	TargetValue               *int32   `json:"target_value,omitempty"`
	CustomTargetLow           *int32   `json:"custom_target_low,omitempty"`
	CustomTargetHigh          *int32   `json:"custom_target_high,omitempty"`
	Intensity                 *int16   `json:"intensity,omitempty"`
	ExerciseCategory          *int16   `json:"exercise_category,omitempty"`
	ExerciseName              *int16   `json:"exercise_name,omitempty"`
	ExerciseWeightKg          *float64 `json:"exercise_weight_kg,omitempty"`
	WeightDisplayUnit         *int16   `json:"weight_display_unit,omitempty"`
	Equipment                 *int16   `json:"equipment,omitempty"`
	SecondaryTargetType       *int16   `json:"secondary_target_type,omitempty"`
	SecondaryTargetValue      *int32   `json:"secondary_target_value,omitempty"`
	SecondaryCustomTargetLow  *int32   `json:"secondary_custom_target_low,omitempty"`
	SecondaryCustomTargetHigh *int32   `json:"secondary_custom_target_high,omitempty"`
}

// workoutContentHash identifies a workout by everything the user can change
// in it. Weights and lengths use the precision they are stored in.
func workoutContentHash(workout model.WorkoutRecord, steps []model.WorkoutStepRecord) (string, error) {
	encoded, err := workoutContentJSONV1(workout, steps)
	if err != nil {
		return "", fmt.Errorf("encode workout: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
}

func workoutContentJSONV1(workout model.WorkoutRecord, steps []model.WorkoutStepRecord) ([]byte, error) {
	stored := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		return new(float64(float32(*v)))
	}
	content := struct {
		Workout workoutHeaderV1
		Steps   []workoutStepV1
	}{
		Workout: workoutHeaderV1{
			Name: workout.Name, Description: workout.Description,
			Sport: workout.Sport, SubSport: workout.SubSport, NumValidSteps: workout.NumValidSteps,
			PoolLengthM: stored(workout.PoolLengthM), PoolLengthUnit: workout.PoolLengthUnit,
		},
		Steps: make([]workoutStepV1, len(steps)),
	}
	for i, s := range steps {
		content.Steps[i] = workoutStepV1{
			MessageIndex: s.MessageIndex, StepName: s.StepName, Notes: s.Notes,
			DurationType: s.DurationType, DurationValue: s.DurationValue, TargetType: s.TargetType, TargetValue: s.TargetValue,
			CustomTargetLow: s.CustomTargetLow, CustomTargetHigh: s.CustomTargetHigh,
			Intensity: s.Intensity, ExerciseCategory: s.ExerciseCategory, ExerciseName: s.ExerciseName,
			ExerciseWeightKg: stored(s.ExerciseWeightKg), WeightDisplayUnit: s.WeightDisplayUnit, Equipment: s.Equipment,
			SecondaryTargetType: s.SecondaryTargetType, SecondaryTargetValue: s.SecondaryTargetValue,
			SecondaryCustomTargetLow: s.SecondaryCustomTargetLow, SecondaryCustomTargetHigh: s.SecondaryCustomTargetHigh,
		}
	}
	slices.SortStableFunc(content.Steps, func(a, b workoutStepV1) int { return cmp.Compare(a.MessageIndex, b.MessageIndex) })
	return json.Marshal(content)
}

package fitimport

import (
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func ExtractSets(sets []*mesgdef.Set) []model.SetRecord {
	var result []model.SetRecord

	for _, s := range sets {
		rec := model.SetRecord{
			MessageIndex: int16(s.MessageIndex),
		}

		// Timestamp
		if !s.Timestamp.IsZero() {
			ts := s.Timestamp
			rec.Timestamp = &ts
		}

		// StartTime
		if !s.StartTime.IsZero() {
			ts := s.StartTime
			rec.StartTime = &ts
		}

		// Duration (Scale: 1000 → seconds)
		if s.Duration != basetype.Uint32Invalid {
			v := float64(s.Duration) / 1000.0
			rec.DurationS = &v
		}

		// SetType
		if s.SetType != typedef.SetTypeInvalid {
			v := int16(s.SetType)
			rec.SetType = &v
		}

		// Repetitions
		if s.Repetitions != basetype.Uint16Invalid {
			v := int32(s.Repetitions)
			rec.Repetitions = &v
		}

		// Weight (Scale: 16 → kg)
		if s.Weight != basetype.Uint16Invalid {
			v := float64(s.Weight) / 16.0
			rec.WeightKg = &v
		}

		rec.WeightDisplayUnit = detailInt[int16](s.WeightDisplayUnit, typedef.FitBaseUnitInvalid)
		rec.ExerciseCategories = widenInts[int16](s.Category)
		rec.ExerciseSubtypes = widenInts[int16](s.CategorySubtype)
		rec.WktStepIndex = detailInt[int16](s.WktStepIndex, typedef.MessageIndexInvalid)
		result = append(result, rec)
	}

	return result
}

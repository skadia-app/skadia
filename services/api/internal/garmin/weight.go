package garmin

import (
	"errors"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Weight converts a weight from the list of the platform. loc is the zone of the
// account, state the one of the request, see model.ExportStateAt. The result is
// recognized as the same measurement as the one in an archive.
//
// The result is nil for an entry without a weight.
func Weight(userID string, w garminapi.DateWeight, state string, loc *time.Location) (*model.HealthWeightEntry, error) {
	if w.Weight == nil || *w.Weight <= 0 {
		return nil, nil
	}
	if *w.Weight > math.MaxInt32 {
		return nil, errors.New("weight too large")
	}
	if w.TimestampGMT == nil || *w.TimestampGMT <= 0 {
		return nil, errors.New("weight without a time")
	}
	at := time.UnixMilli(int64(*w.TimestampGMT)).UTC()
	var bmi, bodyFat float64
	if w.Bmi != nil {
		bmi = *w.Bmi
	}
	if w.BodyFat != nil {
		bodyFat = *w.BodyFat
	}
	return weightEntry(userID, state, weightMeasurement(at, loc), *w.Weight, bmi, bodyFat), nil
}

// weightEntry builds the record of a weight in grams, also for an archive. BMI
// and body fat are left out unless they are positive.
func weightEntry(userID, state string, m exportMeasurement, grams, bmi, bodyFat float64) *model.HealthWeightEntry {
	return &model.HealthWeightEntry{
		Origin:        model.HealthOrigin{ExportState: state, MeasurementKey: m.key, LegacyKey: m.legacyKey, LegacyAt: m.legacy},
		UserID:        userID,
		MeasuredAtUTC: m.instant,
		WeightG:       int(grams),
		BMI:           positive(&bmi),
		BodyFatPct:    positive(&bodyFat),
		SourceType:    "garmin",
	}
}

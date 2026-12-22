package garmin

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// parsedWeightData holds the pure decode output of a weight FIT file.
type parsedWeightData struct {
	Entries []*model.HealthWeightEntry
	FileTS  time.Time // earliest valid message timestamp, used for ShadowFS naming
}

// decodeWeight decodes a raw weight FIT payload into typed entries without any I/O.
func decodeWeight(raw []byte, userID string) (parsedWeightData, error) {
	dec := decoder.New(bytes.NewReader(raw), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		return parsedWeightData{}, fmt.Errorf("decode weight FIT: %w", err)
	}

	// Derive file timestamp from first valid message timestamp for ShadowFS tags.
	fileTS := time.Now().UTC()
	for i := range fit.Messages {
		rawTS := fit.Messages[i].FieldValueByNum(253) // field 253 = timestamp
		if rawTS.Valid(basetype.Uint32) {
			ts := datetime.ToTime(rawTS.Uint32())
			if !ts.IsZero() && !ts.Before(minSaneTimestamp) {
				fileTS = ts
				break
			}
		}
	}

	var entries []*model.HealthWeightEntry
	for i := range fit.Messages {
		msg := &fit.Messages[i]

		switch msg.Num {
		case typedef.MesgNumWeightScale: // 30
			ws := mesgdef.NewWeightScale(msg)
			if ws.Timestamp.IsZero() || ws.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			if ws.Weight == typedef.WeightInvalid {
				continue
			}

			// Weight: uint16 /100 → kg, *1000 → grams
			entry := &model.HealthWeightEntry{
				UserID:        userID,
				MeasuredAtUTC: ws.Timestamp,
				WeightG:       int(float64(ws.Weight) / 100.0 * 1000.0),
				SourceType:    "garmin_fit",
			}

			// PercentFat: field 1, uint16 /100
			if ws.PercentFat != basetype.Uint16Invalid {
				v := float64(ws.PercentFat) / 100.0
				entry.BodyFatPct = &v
			}
			// PercentHydration: field 2, uint16 /100
			if ws.PercentHydration != basetype.Uint16Invalid {
				v := float64(ws.PercentHydration) / 100.0
				entry.PercentHydration = &v
			}
			// VisceralFatMass: field 3, uint16 /100 (kg) → grams
			if ws.VisceralFatMass != basetype.Uint16Invalid {
				v := int32(float64(ws.VisceralFatMass) / 100.0 * 1000.0)
				entry.VisceralFatMassG = &v
			}
			// BoneMass: field 4, uint16 /100 (kg) → grams
			if ws.BoneMass != basetype.Uint16Invalid {
				v := int(float64(ws.BoneMass) / 100.0 * 1000.0)
				entry.BoneMassG = &v
			}
			// MuscleMass: field 5, uint16 /100 (kg) → grams
			if ws.MuscleMass != basetype.Uint16Invalid {
				v := int(float64(ws.MuscleMass) / 100.0 * 1000.0)
				entry.MuscleMassG = &v
			}
			// BasalMet: field 7, uint16 /4 (kcal/day)
			if ws.BasalMet != basetype.Uint16Invalid {
				v := float64(ws.BasalMet) / 4.0
				entry.BasalMet = &v
			}
			// PhysiqueRating: field 8, uint8 raw
			if ws.PhysiqueRating != basetype.Uint8Invalid {
				v := int16(ws.PhysiqueRating)
				entry.PhysiqueRating = &v
			}
			// ActiveMet: field 9, uint16 /4 (kcal/day)
			if ws.ActiveMet != basetype.Uint16Invalid {
				v := float64(ws.ActiveMet) / 4.0
				entry.ActiveMet = &v
			}
			// MetabolicAge: field 10, uint8 raw (years)
			if ws.MetabolicAge != basetype.Uint8Invalid {
				v := int16(ws.MetabolicAge)
				entry.MetabolicAge = &v
			}
			// VisceralFatRating: field 11, uint8 raw
			if ws.VisceralFatRating != basetype.Uint8Invalid {
				v := int16(ws.VisceralFatRating)
				entry.VisceralFatRating = &v
			}
			// BMI: field 13, uint16 /10
			if ws.Bmi != basetype.Uint16Invalid {
				v := float64(ws.Bmi) / 10.0
				entry.BMI = &v
			}

			entries = append(entries, entry)
		}
	}

	return parsedWeightData{Entries: entries, FileTS: fileTS}, nil
}

// processWeightFIT parses a Garmin weight-scale FIT file (type 9) and upserts
// body-composition entries into health_weight_entries.
//
// Message 30 (WeightScale) carries up to 12 body-composition fields.
// All numeric fields use Garmin fixed-point encoding; scale factors are applied
// here to convert to SI units stored in the database.
func processWeightFIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) error {
	parsed, err := decodeWeight(data, userID)
	if err != nil {
		return err
	}

	if err := storeHealthFIT(ctx, db, fs, data, userID, "weight",
		fmt.Sprintf("weight_%s.fit", parsed.FileTS.Format("20060102_150405")), parsed.FileTS); err != nil {
		return err
	}

	var writes fitWrites
	count := 0
	for i, entry := range parsed.Entries {
		if upsertErr := db.UpsertHealthWeightEntry(ctx, entry); upsertErr != nil {
			slog.Warn("processWeightFIT: upsert failed", "record", i+1, "reason", importutil.LogReason(upsertErr))
			writes.record(upsertErr)
			continue
		}
		count++
	}

	if count > 0 {
		slog.Info("processWeightFIT: upserted entries", "user_id", userID, "count", count)
	}
	return writes.err
}

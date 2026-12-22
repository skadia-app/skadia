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

// parsedSpo2Data holds the pure decode output of a SpO2 FIT file.
type parsedSpo2Data struct {
	Snapshots []model.HealthSpO2Snapshot
	FileTS    time.Time // earliest valid message timestamp, used for ShadowFS naming
}

// decodeSpO2 decodes a raw SpO2 FIT payload into typed snapshots without any I/O.
// Returns an error only for malformed FIT; missing or blank readings are silently skipped.
func decodeSpO2(raw []byte, userID string) (parsedSpo2Data, error) {
	dec := decoder.New(bytes.NewReader(raw), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		return parsedSpo2Data{}, fmt.Errorf("decode spo2 FIT: %w", err)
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

	var snapshots []model.HealthSpO2Snapshot
	for i := range fit.Messages {
		msg := &fit.Messages[i]
		switch msg.Num {

		case typedef.MesgNumSpo2Data: // 269 — single point-in-time measurement
			s := mesgdef.NewSpo2Data(msg)
			if s.Timestamp.IsZero() || s.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			// Skip invalid / blank readings (0 or basetype.Uint8Invalid = 0xFF).
			if s.ReadingSpo2 == 0 || s.ReadingSpo2 == basetype.Uint8Invalid {
				continue
			}
			spo2Val := float64(s.ReadingSpo2)
			var conf *int16
			if s.ReadingConfidence != basetype.Uint8Invalid {
				c := int16(s.ReadingConfidence)
				conf = &c
			}
			snapshots = append(snapshots, model.HealthSpO2Snapshot{
				UserID:        userID,
				MeasuredAtUTC: s.Timestamp,
				SpO2Pct:       &spo2Val,
				Confidence:    conf,
				SourceType:    "garmin_fit",
			})

		case typedef.MesgNumHsaSpo2Data: // 305 — HSA array with processing_interval
			h := mesgdef.NewHsaSpo2Data(msg)
			if h.Timestamp.IsZero() || h.Timestamp.Before(minSaneTimestamp) || len(h.ReadingSpo2) == 0 {
				continue
			}
			interval := time.Duration(0)
			if h.ProcessingInterval != basetype.Uint16Invalid && h.ProcessingInterval > 0 {
				interval = time.Duration(h.ProcessingInterval) * time.Second
			}
			for j, raw := range h.ReadingSpo2 {
				// Blank value 240 means "no reading at this slot" — skip.
				if raw == 240 || raw == basetype.Uint8Invalid {
					continue
				}
				slotTS := h.Timestamp.Add(time.Duration(j) * interval)
				spo2Val := float64(raw)
				var conf *int16
				if j < len(h.Confidence) && h.Confidence[j] != basetype.Uint8Invalid {
					c := int16(h.Confidence[j])
					conf = &c
				}
				snapshots = append(snapshots, model.HealthSpO2Snapshot{
					UserID:        userID,
					MeasuredAtUTC: slotTS,
					SpO2Pct:       &spo2Val,
					Confidence:    conf,
					SourceType:    "garmin_fit",
				})
			}
			// msg 318 (proprietary) and all other unknown messages are silently skipped.
		}
	}

	return parsedSpo2Data{Snapshots: snapshots, FileTS: fileTS}, nil
}

// processSpO2FIT parses a Garmin SpO2 FIT file (type 58) and upserts blood-oxygen
// snapshots into health_spo2_snapshots.
//
// Strategy: opportunistic — only SDK-standard messages 269 (Spo2Data) and 305
// (HsaSpo2Data) are processed. Proprietary msg 318 is silently skipped.
// If neither standard message is found, the function returns nil without error.
func processSpO2FIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) error {
	parsed, err := decodeSpO2(data, userID)
	if err != nil {
		return err
	}

	if err := storeHealthFIT(ctx, db, fs, data, userID, "spo2", fmt.Sprintf("spo2_%s.fit", parsed.FileTS.Format("20060102_150405")), parsed.FileTS); err != nil {
		return err
	}

	var writes fitWrites
	count := 0
	for i := range parsed.Snapshots {
		if upsertErr := db.UpsertHealthSpO2Snapshot(ctx, &parsed.Snapshots[i]); upsertErr != nil {
			slog.Warn("processSpO2FIT: upsert snapshot failed", "record", i+1, "reason", importutil.LogReason(upsertErr))
			writes.record(upsertErr)
			continue
		}
		count++
	}

	if count > 0 {
		slog.Info("processSpO2FIT: upserted snapshots", "user_id", userID, "count", count)
	}
	return writes.err
}

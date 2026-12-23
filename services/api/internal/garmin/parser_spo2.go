package garmin

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/muktihari/fit/decoder"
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

	offsets := collectFITOffsets(fit.Messages)
	var snapshots []model.HealthSpO2Snapshot
	for i := range fit.Messages {
		msg := &fit.Messages[i]
		switch msg.Num {

		case typedef.MesgNumSpo2Data: // 269 — single point-in-time measurement
			s := mesgdef.NewSpo2Data(msg)
			if s.Timestamp.IsZero() || s.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			pct, conf := oxygenReading(s.ReadingSpo2, s.ReadingConfidence)
			if pct == nil {
				continue
			}
			snapshots = append(snapshots, model.HealthSpO2Snapshot{
				Origin:        model.HealthOrigin{FITOffsetSeconds: offsets.seconds(s.Timestamp)},
				UserID:        userID,
				MeasuredAtUTC: s.Timestamp,
				SpO2Pct:       new(float64(*pct)),
				Confidence:    conf,
				SourceType:    "garmin_fit",
			})

		case typedef.MesgNumHsaSpo2Data: // 305 — HSA array with processing_interval
			h := mesgdef.NewHsaSpo2Data(msg)
			if h.Timestamp.IsZero() || h.Timestamp.Before(minSaneTimestamp) || len(h.ReadingSpo2) == 0 {
				continue
			}
			interval := hsaInterval(h.ProcessingInterval)
			for j, raw := range h.ReadingSpo2 {
				pct, conf := oxygenReading(raw, confidenceAt(h.Confidence, j))
				if pct == nil {
					continue
				}
				slotTS := h.Timestamp.Add(time.Duration(j) * interval)
				snapshots = append(snapshots, model.HealthSpO2Snapshot{
					Origin:        model.HealthOrigin{FITOffsetSeconds: offsets.seconds(slotTS)},
					UserID:        userID,
					MeasuredAtUTC: slotTS,
					SpO2Pct:       new(float64(*pct)),
					Confidence:    conf,
					SourceType:    "garmin_fit",
				})
			}
			// msg 318 (proprietary) and all other unknown messages are silently skipped.
		}
	}

	return parsedSpo2Data{Snapshots: snapshots, FileTS: firstFITTimestamp(fit.Messages)}, nil
}

// processSpO2FIT parses a Garmin SpO2 FIT file (type 58) and upserts blood-oxygen
// snapshots into health_spo2_snapshots.
//
// Strategy: opportunistic — only SDK-standard messages 269 (Spo2Data) and 305
// (HsaSpo2Data) are processed. Proprietary msg 318 is silently skipped.
// If neither standard message is found, the file counts as skipped.
func processSpO2FIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) (skipped string, err error) {
	parsed, err := decodeSpO2(data, userID)
	if err != nil {
		return "", err
	}

	if err := storeHealthFIT(ctx, fs, data, userID, "spo2", fmt.Sprintf("spo2_%s.fit", parsed.FileTS.Format("20060102_150405")), parsed.FileTS); err != nil {
		return "", err
	}

	var writes fitWrites
	count := 0
	for i := range parsed.Snapshots {
		if upsertErr := db.UpsertHealthSpO2Snapshot(ctx, &parsed.Snapshots[i]); upsertErr != nil {
			slog.Warn("processSpO2FIT: upsert snapshot failed", "record", i+1, "reason", importutil.LogReason(upsertErr))
			writes.record(upsertErr)
			continue
		}
		writes.record(nil)
		count++
	}

	if count > 0 {
		slog.Info("processSpO2FIT: upserted snapshots", "user_id", userID, "count", count)
	}
	return writes.result()
}

package database

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TrimOriginal holds the values a trim replaces. The first trim stores them
// in its audit row and later trims pass them on, so discarding the trims does
// not depend on the original file. The timer transitions are not part of it:
// a trim keeps all of them.
type TrimOriginal struct {
	// Recording is the file the values belong to (recordingKey). They do not
	// describe a file that replaced it.
	Recording string `json:"recording"`

	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	ElapsedS  *int       `json:"elapsed_time_s"`
	TimerS    *int       `json:"timer_time_s"`

	AvgHR *float64 `json:"avg_heart_rate"`
	MaxHR *int     `json:"max_heart_rate"`
	AvgPW *float64 `json:"avg_power_w"`
	MaxPW *int     `json:"max_power_w"`
	// NormalizedPW is also nil in earlier trims, which did not record it. In
	// both cases the points provide the value when the trim is discarded.
	NormalizedPW *float64 `json:"normalized_power_w,omitempty"`
	AvgCad       *float64 `json:"avg_cadence"`
	AvgTemp      *float64 `json:"avg_temperature_c"`

	StartLat *float64 `json:"start_lat"`
	StartLng *float64 `json:"start_lng"`
	EndLat   *float64 `json:"end_lat"`
	EndLng   *float64 `json:"end_lng"`

	DistanceM         *float64           `json:"distance_m"`
	ElevationGainM    *float64           `json:"elevation_gain_m"`
	ElevationLossM    *float64           `json:"elevation_loss_m"`
	MovingTimeS       *float64           `json:"moving_time_s"`
	AvgSpeedMS        *float64           `json:"avg_speed_ms"`
	MaxSpeedMS        *float64           `json:"max_speed_ms"`
	DistanceOrigin    model.TotalsOrigin `json:"distance_origin"`
	ElevationOrigin   model.TotalsOrigin `json:"elevation_origin"`
	MovingOrigin      model.TotalsOrigin `json:"moving_time_origin"`
	MovingFromElapsed bool               `json:"moving_time_is_elapsed,omitempty"`

	// Listed is set by an import that trims a new activity. The part then has
	// the values the service lists for it. A trim by hand keeps those of the
	// recording, so there is nothing to bring back. Only discarding every trim
	// and split does that. Another part keeps the listed values, as nothing
	// tells its own.
	Listed *ListedOriginal `json:"listed,omitempty"`
}

// ListedOriginal holds the values of the whole recording that the points do not
// provide but a service can list for a part (activityedit.ApplyReported).
type ListedOriginal struct {
	Calories      *int     `json:"total_calories"`
	TSS           *float64 `json:"tss"`
	MaxElevationM *float64 `json:"max_elevation_m"`
	MinElevationM *float64 `json:"min_elevation_m"`
}

// TrimAuditData returns the audit data of a trim to [start, end].
func TrimAuditData(start, end time.Time, original *TrimOriginal) ([]byte, error) {
	data := map[string]any{
		"trim_start": start.Format(time.RFC3339Nano),
		"trim_end":   end.Format(time.RFC3339Nano),
	}
	if original != nil {
		data["original"] = original
	}
	return json.Marshal(data)
}

// recordingKey identifies the file an activity's values come from: its content
// hash, which a backup restore keeps, or the file ID of an old row without
// one. It is empty for an activity without a file.
func (o ReprocessOriginal) recordingKey() string {
	return cmp.Or(o.FileHash, o.ParentFileHash, o.FileID, o.ParentFileID)
}

// StoredTrimOriginal returns the values stored with the oldest trim in edits,
// or nil. Trims recorded before the values were stored have none, and values
// of a file that was replaced since do not apply.
func StoredTrimOriginal(edits []editor.AuditEdit, recording ReprocessOriginal) (*TrimOriginal, error) {
	for _, e := range edits {
		if e.Type != editor.AuditEditTrim {
			continue
		}
		var d struct {
			Original *TrimOriginal `json:"original"`
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return nil, fmt.Errorf("%w: decode trim original: %v", editor.ErrInvalidEditWindow, err)
		}
		if d.Original != nil && d.Original.Recording == recording.recordingKey() {
			return d.Original, nil
		}
		return nil, nil
	}
	return nil, nil
}

// Window returns the recording window before the trim.
func (o *TrimOriginal) Window() activitytime.Window {
	w, _ := activitytime.Stored(o.StartedAt, o.EndedAt, o.ElapsedS, o.TimerS)
	return w
}

// LoadTrimOriginalTx reads the current values of an activity that no trim
// changed yet. The caller holds the stream lock and the row locks of
// LockReprocessInfoTx.
func LoadTrimOriginalTx(ctx context.Context, tx pgx.Tx, id string, recording ReprocessOriginal) (*TrimOriginal, error) {
	o := &TrimOriginal{Recording: recording.recordingKey()}
	if err := tx.QueryRow(ctx, `
		SELECT started_at, ended_at, elapsed_time_s, timer_time_s,
		       avg_heart_rate, max_heart_rate, avg_power_w, max_power_w, normalized_power_w, avg_cadence, avg_temperature_c,
		       ST_Y(start_location::geometry), ST_X(start_location::geometry),
		       ST_Y(end_location::geometry), ST_X(end_location::geometry)
		FROM activities WHERE id = $1`, id).Scan(
		&o.StartedAt, &o.EndedAt, &o.ElapsedS, &o.TimerS,
		&o.AvgHR, &o.MaxHR, &o.AvgPW, &o.MaxPW, &o.NormalizedPW, &o.AvgCad, &o.AvgTemp,
		&o.StartLat, &o.StartLng, &o.EndLat, &o.EndLng); err != nil {
		return nil, fmt.Errorf("load values before trim: %w", err)
	}
	rows, err := loadValueRows(ctx, tx, id, false)
	if err != nil {
		return nil, err
	}
	act, err := loadTotalsActivity(ctx, tx, id, false)
	if err != nil {
		return nil, err
	}
	f := newTotalsState(rows, act).File
	o.DistanceM, o.DistanceOrigin = f.Distance.Value, f.Distance.Origin
	o.ElevationGainM, o.ElevationLossM, o.ElevationOrigin = f.Elevation.Value, f.Elevation.Loss, f.Elevation.Origin
	o.MovingTimeS, o.MovingOrigin, o.MovingFromElapsed = f.MovingTime.Value, f.MovingTime.Origin, f.MovingTimeIsElapsedFallback
	o.AvgSpeedMS, o.MaxSpeedMS = f.AvgSpeedMS, f.MaxSpeedMS
	return o, nil
}

// NewTrimOriginal returns the values an activity would have after the import of
// the whole recording, for an activity that is trimmed when it is created.
func NewTrimOriginal(recording *model.ActivityData) *TrimOriginal {
	o := &TrimOriginal{
		Recording: ReprocessOriginal{FileHash: recording.FileHash}.recordingKey(),
		StartedAt: recording.StartedAt, EndedAt: nilIfZeroTime(recording.EndedAt),
		ElapsedS: nilIfZeroInt(recording.ElapsedTimeS), TimerS: recording.TimerTimeS,
		AvgHR: nilIfZeroF64(recording.AvgHeartRate), MaxHR: nilIfZeroInt(recording.MaxHeartRate),
		AvgPW: nilIfZeroF64(recording.AvgPowerW), MaxPW: nilIfZeroInt(recording.MaxPowerW),
		NormalizedPW: nilIfZeroF64(recording.NormalizedPowerW),
		AvgCad:       nilIfZeroF64(recording.AvgCadence), AvgTemp: nilIfZeroF64(recording.AvgTemperatureC),
		Listed: &ListedOriginal{
			Calories: nilIfZeroInt(recording.TotalCalories), TSS: nilIfZeroF64(recording.TSS),
			MaxElevationM: nilIfZeroF64(recording.MaxElevationM), MinElevationM: nilIfZeroF64(recording.MinElevationM),
		},
	}
	if recording.StartLat != 0 || recording.StartLng != 0 {
		o.StartLat, o.StartLng = &recording.StartLat, &recording.StartLng
	}
	if recording.EndLat != 0 || recording.EndLng != 0 {
		o.EndLat, o.EndLng = &recording.EndLat, &recording.EndLng
	}
	f := FileTotalsFromData(recording).finite()
	o.DistanceM, o.DistanceOrigin = f.DistanceM, f.Origins.Distance
	o.ElevationGainM, o.ElevationLossM, o.ElevationOrigin = f.ElevationGainM, f.ElevationLossM, f.Origins.Elevation
	o.MovingTimeS, o.MovingOrigin, o.MovingFromElapsed = f.MovingTimeS, f.Origins.MovingTime, f.Origins.MovingTimeIsElapsedFallback
	o.AvgSpeedMS, o.MaxSpeedMS = f.AvgSpeedMS, f.MaxSpeedMS
	return o
}

// RestoreTrimOriginalTx writes the values back. The caller holds the stream
// lock, has removed the trims and passes the change to AfterTotalsChange.
func (db *DB) RestoreTrimOriginalTx(ctx context.Context, tx pgx.Tx, id string, o *TrimOriginal) (TotalsChange, error) {
	if _, err := tx.Exec(ctx, `
		UPDATE activities SET
			started_at = $2, ended_at = $3, elapsed_time_s = $4, timer_time_s = $5,
			avg_heart_rate = $6, max_heart_rate = $7, avg_power_w = $8, max_power_w = $9,
			avg_cadence = $10, avg_temperature_c = $11,
			normalized_power_w = COALESCE($16, normalized_power_w),
			start_location = CASE WHEN $12::float8 IS NULL THEN NULL
			                      ELSE ST_SetSRID(ST_MakePoint($13::float8, $12::float8), 4326) END,
			end_location   = CASE WHEN $14::float8 IS NULL THEN NULL
			                      ELSE ST_SetSRID(ST_MakePoint($15::float8, $14::float8), 4326) END
		WHERE id = $1`, id, o.StartedAt, o.EndedAt, o.ElapsedS, o.TimerS,
		o.AvgHR, o.MaxHR, o.AvgPW, o.MaxPW, o.AvgCad, o.AvgTemp,
		o.StartLat, o.StartLng, o.EndLat, o.EndLng, o.NormalizedPW); err != nil {
		return TotalsChange{}, fmt.Errorf("restore values before trim: %w", err)
	}
	if l := o.Listed; l != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE activities SET total_calories = $2, tss = $3, max_elevation_m = $4, min_elevation_m = $5
			WHERE id = $1`, id, l.Calories, l.TSS, l.MaxElevationM, l.MinElevationM); err != nil {
			return TotalsChange{}, fmt.Errorf("restore listed values before trim: %w", err)
		}
	}
	ch, err := db.ApplyActivityTotalsTx(ctx, tx, id, TotalsOptions{File: &FileTotals{
		DistanceM: o.DistanceM, ElevationGainM: o.ElevationGainM, ElevationLossM: o.ElevationLossM,
		MovingTimeS: o.MovingTimeS, AvgSpeedMS: o.AvgSpeedMS, MaxSpeedMS: o.MaxSpeedMS,
		Origins: model.TotalsOrigins{
			Distance: o.DistanceOrigin, Elevation: o.ElevationOrigin, MovingTime: o.MovingOrigin,
			MovingTimeIsElapsedFallback: o.MovingFromElapsed,
		},
	}})
	if err != nil {
		return ch, err
	}
	return QueueWindowChangeTx(ctx, tx, ch)
}

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var recordHealthMetricInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "override": {"type":"boolean","description":"Only when the user explicitly requests replacement of an existing measurement."},
    "metric_kind": {"type": "string", "enum": ["hrv_rmssd", "sleep_hours", "weight_kg"]},
    "recorded_at_iso": {"type": "string"},
    "date_iso": {"type": "string"},
    "value_ms": {"type": "number", "exclusiveMinimum": 0},
    "total_minutes": {"type": "integer", "exclusiveMinimum": 0},
    "deep_minutes": {"type": "integer", "minimum": 0},
    "rem_minutes": {"type": "integer", "minimum": 0},
    "kg": {"type": "number", "exclusiveMinimum": 0},
    "body_fat_pct": {"type": "number", "minimum": 0, "maximum": 100}
  },
  "required": ["metric_kind"],
  "additionalProperties": false
}`)

type recordHealthMetricArgs struct {
	Override      bool     `json:"override"`
	MetricKind    string   `json:"metric_kind"`
	RecordedAtISO string   `json:"recorded_at_iso"`
	DateISO       string   `json:"date_iso"`
	ValueMS       *float64 `json:"value_ms"`
	TotalMinutes  *int     `json:"total_minutes"`
	DeepMinutes   *int     `json:"deep_minutes"`
	RemMinutes    *int     `json:"rem_minutes"`
	KG            *float64 `json:"kg"`
	BodyFatPct    *float64 `json:"body_fat_pct"`
}

func RecordHealthMetricTool() *Tool {
	return &Tool{
		Name:                 "record_health_metric",
		Description:          "Record a manual health metric after user confirmation.",
		InputSchema:          recordHealthMetricInputSchema,
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeRecordHealthMetric,
		SummaryParams:        []string{"date", "metric", "value"},
		ExecuteWrite:         executeRecordHealthMetric,
	}
}

func executeRecordHealthMetric(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	if err := validateArgs("record_health_metric", recordHealthMetricInputSchema, raw); err != nil {
		return nil, err
	}
	var args recordHealthMetricArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	source := model.ManualSource(args.Override)
	switch args.MetricKind {
	case "hrv_rmssd":
		if args.ValueMS == nil || *args.ValueMS <= 0 {
			return nil, fmt.Errorf("INVALID_VALUE")
		}
		measuredAt, err := time.Parse(time.RFC3339, args.RecordedAtISO)
		if err != nil || !model.ValidMeasurementTime(measuredAt) {
			return nil, fmt.Errorf("INVALID_RECORDED_AT")
		}
		title := "Manueller HRV-Eintrag"
		entry := &model.HealthHRVSnapshot{
			UserID:        userID,
			MeasuredAtUTC: measuredAt.UTC(),
			RmssdMS:       args.ValueMS,
			Title:         &title,
			SourceType:    source,
		}
		if err := deps.DB.UpsertHealthHRVSnapshotTx(ctx, deps.Tx, entry); err != nil {
			return nil, err
		}
		result := map[string]any{"affected_id": measuredAt.UTC().Format(time.RFC3339), "metric_kind": args.MetricKind, "status": "ok", "rmssd_ms": entry.RmssdMS}
		zone, err := database.ReadAccountTimeZone(ctx, deps.Tx, userID)
		if err != nil {
			return nil, err
		}
		counts, err := database.IsHRVDayValue(ctx, deps.Tx, userID, zone, entry.MeasuredAtUTC)
		if err != nil {
			return nil, err
		}
		result["is_day_value"] = counts
		if !counts {
			result["note"] = "Saved as a single reading. Another reading, usually the mean of the night, remains the HRV value of that day."
		}
		return result, nil
	case "sleep_hours":
		if args.TotalMinutes == nil || *args.TotalMinutes <= 0 {
			return nil, fmt.Errorf("INVALID_VALUE")
		}
		if day, err := time.Parse(time.DateOnly, args.DateISO); err != nil || !model.ValidMeasurementDay(day) {
			return nil, fmt.Errorf("INVALID_DATE")
		}
		deepSeconds := optionalMinutesToSeconds(args.DeepMinutes)
		remSeconds := optionalMinutesToSeconds(args.RemMinutes)
		// Keep omitted stages under the same row lock as the patch. Only
		// explicitly supplied stages should acquire override priority.
		var deep, rem int
		err := deps.Tx.QueryRow(ctx, `SELECT COALESCE(deep_seconds,0),COALESCE(rem_seconds,0)
         FROM health_sleep WHERE user_id=$1 AND calendar_date=$2 FOR UPDATE`, userID, args.DateISO).Scan(&deep, &rem)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, database.ErrIncompleteSleep
		}
		if err != nil {
			return nil, err
		}
		if deepSeconds != nil {
			deep = *deepSeconds
		}
		if remSeconds != nil {
			rem = *remSeconds
		}
		light := *args.TotalMinutes*60 - deep - rem
		if light < 0 {
			return nil, fmt.Errorf("INVALID_SLEEP_STAGES")
		}
		entry := &model.HealthSleep{
			UserID:       userID,
			CalendarDate: args.DateISO,
			DeepSeconds:  deepSeconds,
			LightSeconds: &light,
			RemSeconds:   remSeconds,
			SourceType:   source,
		}
		if err := deps.DB.UpsertHealthSleepTx(ctx, deps.Tx, entry); err != nil {
			return nil, err
		}
		return map[string]any{"affected_id": args.DateISO, "metric_kind": args.MetricKind, "status": "ok", "deep_seconds": entry.DeepSeconds, "rem_seconds": entry.RemSeconds, "light_seconds": entry.LightSeconds}, nil
	case "weight_kg":
		if args.KG == nil || *args.KG <= 0 {
			return nil, fmt.Errorf("INVALID_VALUE")
		}
		day, err := time.Parse(time.DateOnly, args.DateISO)
		if err != nil || !model.ValidMeasurementDay(day) {
			return nil, fmt.Errorf("INVALID_DATE")
		}
		// Keep the same key as existing date-only manual entries.
		measuredAt := day.Add(12 * time.Hour)
		entry := &model.HealthWeightEntry{
			UserID:        userID,
			MeasuredAtUTC: measuredAt,
			Origin:        model.HealthOrigin{DateOnly: true},
			WeightG:       int(math.Round(*args.KG * 1000)),
			BodyFatPct:    args.BodyFatPct,
			SourceType:    source,
		}
		if err := deps.DB.UpsertHealthWeightEntryTx(ctx, deps.Tx, entry); err != nil {
			return nil, err
		}
		return map[string]any{"affected_id": args.DateISO, "metric_kind": args.MetricKind, "status": "ok", "weight_g": entry.WeightG, "body_fat_pct": entry.BodyFatPct}, nil
	default:
		return nil, fmt.Errorf("INVALID_METRIC_KIND")
	}
}

func summarizeRecordHealthMetric(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (WriteSummary, error) {
	var args recordHealthMetricArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return WriteSummary{}, err
	}
	date := args.DateISO
	value := ""
	switch args.MetricKind {
	case "hrv_rmssd":
		date = args.RecordedAtISO
		if args.ValueMS != nil {
			value = fmt.Sprintf("%.1f ms", *args.ValueMS)
		}
	case "sleep_hours":
		if args.TotalMinutes != nil {
			value = fmt.Sprintf("%d min", *args.TotalMinutes)
		}
	case "weight_kg":
		if args.KG != nil {
			value = fmt.Sprintf("%.2f kg", *args.KG)
		}
	}
	if args.Override {
		return WriteSummary{Text: fmt.Sprintf("Override %s with %s for %s", args.MetricKind, value, date), Params: map[string]any{"metric": args.MetricKind + "_override", "value": value, "date": date}}, nil
	}
	return WriteSummary{
		Text:   fmt.Sprintf("Record %s = %s for %s", args.MetricKind, value, date),
		Params: map[string]any{"metric": args.MetricKind, "value": value, "date": date},
	}, nil
}

func optionalMinutesToSeconds(minutes *int) *int {
	if minutes == nil {
		return nil
	}
	return new(*minutes * 60)
}

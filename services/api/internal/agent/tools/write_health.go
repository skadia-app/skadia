package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var recordHealthMetricInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "override": {"type":"boolean","description":"Only when the user explicitly requests replacement of an existing measurement."},
    "metric_kind": {"type": "string", "enum": ["hrv_rmssd", "sleep_hours", "weight_kg"]},
    "recorded_at_iso": {"type": "string", "description":"HRV only. RFC 3339 timestamp with time zone."},
    "date_iso": {"type": "string","description":"YYYY-MM-DD for weight or an existing night of sleep."},
    "value_ms": {"type": "number", "exclusiveMinimum": 0},
    "total_minutes": {"type": "integer", "maximum":35791394, "exclusiveMinimum": 0},
    "deep_minutes": {"type": "integer", "maximum":35791394, "minimum": 0},
    "rem_minutes": {"type": "integer", "maximum":35791394, "minimum": 0},
    "kg": {"type": "number", "exclusiveMinimum": 0},
    "body_fat_pct": {"type": "number", "minimum": 0, "maximum": 100}
  },
  "required": ["metric_kind"],
  "additionalProperties": false
}`)

type recordHealthMetricArgs struct {
	Override      bool        `json:"override,omitempty"`
	MetricKind    string      `json:"metric_kind,omitempty"`
	RecordedAtISO string      `json:"recorded_at_iso,omitempty"`
	DateISO       string      `json:"date_iso,omitempty"`
	ValueMS       *float64    `json:"value_ms,omitempty"`
	TotalMinutes  *int        `json:"total_minutes,omitempty"`
	DeepMinutes   *int        `json:"deep_minutes,omitempty"`
	RemMinutes    *int        `json:"rem_minutes,omitempty"`
	KG            json.Number `json:"kg,omitempty"`
	BodyFatPct    *float64    `json:"body_fat_pct,omitempty"`
	at            time.Time
	grams         int
	lightSeconds  int
}

func RecordHealthMetricTool() *Tool {
	return &Tool{
		Name:                 "record_health_metric",
		Description:          "Record one health measurement. For sleep_hours use date_iso of an existing night and total_minutes, optionally deep_minutes and rem_minutes (whole minutes). For weight_kg use date_iso and kg rounded to grams, optionally body_fat_pct (0–100%). For hrv_rmssd use recorded_at_iso with time zone and value_ms in milliseconds. Use override only on an explicit request to replace a value.",
		InputSchema:          recordHealthMetricInputSchema,
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeRecordHealthMetric,
		SummaryParams:        []string{"date", "metric", "value"},
		PrepareWrite:         prepareRecordHealthMetric,
		ExecuteWrite:         executeRecordHealthMetric,
	}
}

// time.Parse also accepts comma fractions and out-of-range zone offsets.
var healthTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]+)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

const invalidSleepTotal = agent.ToolInputError("total_minutes must cover all sleep stages")

// Check presence separately from the value: an empty timestamp or a zero
// stage still counts as a supplied field. The schema limits names and kinds.
func checkHealthFields(kind string, raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return agent.ToolInputError("arguments must contain valid measurements")
	}
	sleep, weight, hrv := kind == "sleep_hours", kind == "weight_kg", kind == "hrv_rmssd"
	for _, field := range []struct {
		name              string
		allowed, required bool
	}{
		{"date_iso", sleep || weight, true},
		{"recorded_at_iso", hrv, true},
		{"value_ms", hrv, true},
		{"kg", weight, true},
		{"body_fat_pct", weight, false},
		{"total_minutes", sleep, true},
		{"deep_minutes", sleep, false},
		{"rem_minutes", sleep, false},
	} {
		_, present := fields[field.name]
		if present && !field.allowed {
			return agent.ToolInputError(field.name + " is not allowed for this metric")
		}
		if !present && field.allowed && field.required {
			return agent.ToolInputError(field.name + " is required for " + kind)
		}
	}
	return nil
}

// parseHealthMetric takes schema-checked input, including the bounds on
// minutes that make conversion to seconds safe.
func parseHealthMetric(raw json.RawMessage) (recordHealthMetricArgs, error) {
	var a recordHealthMetricArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		if invalid, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && invalid.Field != "" {
			switch invalid.Field {
			case "total_minutes", "deep_minutes", "rem_minutes":
				return a, agent.ToolInputError(invalid.Field + " must be written as a whole number")
			}
			return a, agent.ToolInputError(invalid.Field + " must be a finite number of the requested type")
		}
		return a, agent.ToolInputError("arguments must contain valid measurements")
	}
	if err := checkHealthFields(a.MetricKind, raw); err != nil {
		return a, err
	}
	if a.MetricKind == "hrv_rmssd" {
		err := a.normalizeHRV()
		return a, err
	}
	day, err := time.Parse(time.DateOnly, a.DateISO)
	if err != nil || !model.ValidMeasurementDay(day) {
		return a, agent.ToolInputError("date_iso must be a valid measurement day in YYYY-MM-DD format (1900 through today)")
	}
	if a.MetricKind == "weight_kg" {
		err := a.normalizeWeight(day)
		return a, err
	}
	if a.TotalMinutes == nil {
		return a, invalidSleepTotal
	}
	var deep, rem int
	if a.DeepMinutes != nil {
		deep = *a.DeepMinutes * 60
	}
	if a.RemMinutes != nil {
		rem = *a.RemMinutes * 60
	}
	a.lightSeconds, err = database.LightSleepSeconds(*a.TotalMinutes*60, deep, rem)
	if err != nil {
		return a, invalidSleepTotal
	}
	return a, nil
}

func (a *recordHealthMetricArgs) normalizeHRV() error {
	at, err := time.Parse(time.RFC3339, a.RecordedAtISO)
	if err != nil || !healthTimestamp.MatchString(a.RecordedAtISO) || !model.ValidMeasurementTime(at) {
		return agent.ToolInputError("recorded_at_iso must be a valid RFC 3339 measurement time with a time zone")
	}
	if a.ValueMS == nil || *a.ValueMS <= 0 {
		return agent.ToolInputError("value_ms must be positive")
	}
	a.at = at.UTC().Truncate(time.Microsecond)
	return nil
}

// Keep the decimal spelling until rounding is complete, including at a half gram.
func (a *recordHealthMetricArgs) normalizeWeight(day time.Time) error {
	kg, ok := new(big.Rat).SetString(a.KG.String())
	if !ok {
		return agent.ToolInputError("kg is required")
	}
	grams, err := strconv.Atoi(kg.Mul(kg, big.NewRat(1000, 1)).FloatString(0))
	if err != nil || grams < 1 || grams > math.MaxInt32 {
		return agent.ToolInputError("kg must round to between 1 and 2147483647 grams")
	}
	a.grams = grams
	a.KG = json.Number(strconv.FormatFloat(float64(grams)/1000, 'f', -1, 64))
	a.at = day.Add(12 * time.Hour)
	return nil
}

// The same input builds a fresh partial record for each check and each
// write attempt. writeHealth replaces the record with the full stored row.
func (a recordHealthMetricArgs) apply(ctx context.Context, tx pgx.Tx, userID string, writer *database.DB) error {
	source := model.ManualSource(a.Override)
	switch a.MetricKind {
	case "sleep_hours":
		entry := &model.HealthSleep{UserID: userID, CalendarDate: a.DateISO, DeepSeconds: optionalMinutesToSeconds(a.DeepMinutes), RemSeconds: optionalMinutesToSeconds(a.RemMinutes), SourceType: source}
		if writer == nil {
			return database.CheckHealthSleepDuration(ctx, tx, entry, *a.TotalMinutes*60)
		}
		return writer.UpsertHealthSleepDurationTx(ctx, tx, entry, *a.TotalMinutes*60)
	case "weight_kg":
		entry := &model.HealthWeightEntry{UserID: userID, MeasuredAtUTC: a.at, Origin: model.HealthOrigin{DateOnly: true}, WeightG: a.grams, BodyFatPct: a.BodyFatPct, SourceType: source}
		if writer == nil {
			return database.CheckHealthWeightEntry(ctx, tx, entry)
		}
		return writer.UpsertHealthWeightEntryTx(ctx, tx, entry)
	case "hrv_rmssd":
		entry := &model.HealthHRVSnapshot{UserID: userID, MeasuredAtUTC: a.at, RmssdMS: a.ValueMS, Title: new("Manueller HRV-Eintrag"), SourceType: source}
		if writer == nil {
			return database.CheckHealthHRVSnapshot(ctx, tx, entry)
		}
		return writer.UpsertHealthHRVSnapshotTx(ctx, tx, entry)
	default:
		return agent.ToolInputError("metric_kind must be a listed value")
	}
}

func healthMetricError(kind string, err error) error {
	switch {
	case err == nil, errors.Is(err, agent.ReaderUnavailableError{}), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, database.ErrHealthConflict):
		return agent.ToolInputError(kind + " requires an explicit request to replace a higher priority measurement")
	case errors.Is(err, database.ErrIncompleteSleep):
		return agent.ToolInputError("date_iso must refer to an existing night of sleep")
	case errors.Is(err, database.ErrInvalidSleepStages):
		return invalidSleepTotal
	default:
		// Database diagnostics may quote a stored value.
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
			slog.Error("health measurement failed", "metric_kind", kind, "sqlstate", pgErr.Code)
		} else {
			slog.Error("health measurement failed", "metric_kind", kind, "error_type", fmt.Sprintf("%T", err))
		}
		return errors.New("health measurement could not be processed")
	}
}

func checkedHealthMetric(raw json.RawMessage) (recordHealthMetricArgs, error) {
	if err := validateArgs("record_health_metric", recordHealthMetricInputSchema, raw); err != nil {
		return recordHealthMetricArgs{}, err
	}
	return parseHealthMetric(raw)
}

func prepareRecordHealthMetric(_ context.Context, deps *Deps, userID string, raw json.RawMessage) (*PreparedWrite, error) {
	a, err := checkedHealthMetric(raw)
	if err != nil {
		return nil, err
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	args, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	summary := a.summary()
	return &PreparedWrite{
		Args: args, RequireManualConfirm: a.Override, Summary: summary.Text, SummaryParams: summary.Params,
		checkPending: func(ctx context.Context) (func(context.Context) error, func(), error) {
			// Each statement of the check reads what is committed when it runs.
			tx, err := beginReadonlyPoolUserTx(ctx, pool, userID, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
			if err != nil {
				return nil, nil, healthMetricError(a.MetricKind, err)
			}
			return func(ctx context.Context) error { return healthMetricError(a.MetricKind, a.apply(ctx, tx, userID, nil)) },
				func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }, nil
		},
	}, nil
}

func executeRecordHealthMetric(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	a, err := checkedHealthMetric(raw)
	if err != nil {
		return nil, err
	}
	if deps == nil || deps.DB == nil || deps.Tx == nil {
		return nil, errors.New("health writer is not configured")
	}
	result := a.publicResult()
	if err := a.apply(ctx, deps.Tx, userID, deps.DB); err != nil {
		return nil, healthMetricError(a.MetricKind, err)
	}
	if a.MetricKind == "hrv_rmssd" {
		zone, err := database.ReadAccountTimeZone(ctx, deps.Tx, userID)
		if err != nil {
			return nil, healthMetricError(a.MetricKind, err)
		}
		counts, err := database.IsHRVDayValue(ctx, deps.Tx, userID, zone, a.at)
		if err != nil {
			return nil, healthMetricError(a.MetricKind, err)
		}
		result["is_day_value"] = counts
		if !counts {
			result["note"] = "Saved as a single reading. Another reading, usually the mean of the night, remains the HRV value of that day."
		}
	}
	kind := map[string]string{"sleep_hours": "sleep", "hrv_rmssd": "hrv", "weight_kg": "weight"}[a.MetricKind]
	if run := deps.DB.HealthAnalyticsInvalidation(userID, kind, false); run != nil {
		if err := appendAfterCommit(deps, run); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// Build the result solely from the confirmed input, before the merge.
func (a recordHealthMetricArgs) publicResult() map[string]any {
	result := map[string]any{"affected_id": a.DateISO, "metric_kind": a.MetricKind, "status": "ok"}
	switch a.MetricKind {
	case "hrv_rmssd":
		result["affected_id"] = a.at.Format("2006-01-02T15:04:05.000000Z")
		result["rmssd_ms"] = *a.ValueMS
	case "weight_kg":
		result["weight_g"] = a.grams
		if a.BodyFatPct != nil {
			result["body_fat_pct"] = *a.BodyFatPct
		}
	case "sleep_hours":
		result["total_minutes"] = *a.TotalMinutes
		if a.DeepMinutes != nil {
			result["deep_seconds"] = *a.DeepMinutes * 60
		}
		if a.RemMinutes != nil {
			result["rem_seconds"] = *a.RemMinutes * 60
		}
		if a.DeepMinutes != nil && a.RemMinutes != nil {
			result["light_seconds"] = a.lightSeconds
		}
	}
	return result
}

func summarizeRecordHealthMetric(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (WriteSummary, error) {
	a, err := checkedHealthMetric(raw)
	if err != nil {
		return WriteSummary{}, err
	}
	return a.summary(), nil
}

func (a recordHealthMetricArgs) summary() WriteSummary {
	metric, date := a.MetricKind, a.DateISO
	var name, value, details string
	switch metric {
	case "hrv_rmssd":
		name, date, value = "HRV (RMSSD)", a.RecordedAtISO, fmt.Sprintf("%g ms", *a.ValueMS)
	case "sleep_hours":
		name, value = "sleep duration", fmt.Sprintf("%d min", *a.TotalMinutes)
		if a.DeepMinutes != nil {
			details += fmt.Sprintf(", deep sleep %d min", *a.DeepMinutes)
		}
		if a.RemMinutes != nil {
			details += fmt.Sprintf(", REM sleep %d min", *a.RemMinutes)
		}
	case "weight_kg":
		name, value = "weight", a.KG.String()+" kg"
		if a.BodyFatPct != nil {
			details += fmt.Sprintf(", body fat %g%%", *a.BodyFatPct)
		}
	}
	text := fmt.Sprintf("Record %s of %s%s for %s.", name, value, details, date)
	if a.Override {
		metric += "_override"
		text += " Your entry takes priority and may replace an existing value."
	}
	return WriteSummary{Text: text, Params: map[string]any{"metric": metric, "value": value, "date": date}}
}

func optionalMinutesToSeconds(minutes *int) *int {
	if minutes == nil {
		return nil
	}
	return new(*minutes * 60)
}

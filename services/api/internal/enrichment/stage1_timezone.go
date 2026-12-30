package enrichment

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ringsaturn/tzf"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

var (
	tzFinder     tzf.F
	tzFinderOnce sync.Once
)

func getTimezoneFinderInstance() tzf.F {
	tzFinderOnce.Do(func() {
		var err error
		tzFinder, err = tzf.NewDefaultFinder()
		if err != nil {
			slog.Error("failed to init timezone finder", "error", err)
		}
	})
	return tzFinder
}

// DetermineTimezone returns the IANA timezone string for given coordinates.
// Note: tzf expects longitude first, then latitude.
func DetermineTimezone(lat, lng float64) string {
	finder := getTimezoneFinderInstance()
	if finder == nil {
		return ""
	}
	return finder.GetTimezoneName(lng, lat)
}

// StartTimezone returns the time zone at the start position. It is empty without
// one, for a virtual activity, whose positions are simulated, and for a zone the
// database does not know.
func StartTimezone(ctx context.Context, q interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}, activityID string, data *model.ActivityData) (string, error) {
	if !hasStartPosition(data) || data.IsVirtual {
		return "", nil
	}
	tz := DetermineTimezone(data.StartLat, data.StartLng)
	if tz == "" {
		return "", nil
	}
	known, err := database.KnowsTimeZone(ctx, q, tz)
	if err != nil {
		return "", err
	}
	if !known {
		slog.Warn("the database does not know the time zone", "activity_id", activityID, "timezone", tz)
		return "", nil
	}
	return tz, nil
}

func stage1FallbackTimezone(data *model.ActivityData) string {
	// The two FIT Activity clocks describe the same instant, yielding
	// a fixed offset rather than a timezone with daylight saving rules.
	if !data.LocalTimestamp.IsZero() && !data.LocalTimestampUTC.IsZero() {
		offset := data.LocalTimestamp.Sub(data.LocalTimestampUTC)
		if offset >= -14*time.Hour && offset <= 14*time.Hour {
			return formatStage1TimezoneOffset(int(offset.Minutes()))
		}
	}

	// DeviceSettings supplies a fallback in quarter-hour increments.
	// The device can report one that no zone has.
	if data.DeviceTzOffsetQuarters != 0 {
		offset := formatStage1TimezoneOffset(int(data.DeviceTzOffsetQuarters) * 15)
		if _, err := timezone.LoadRecorded(offset); err == nil {
			return offset
		}
	}
	return ""
}

// formatStage1TimezoneOffset returns the stored offset as signed HH:MM.
func formatStage1TimezoneOffset(minutes int) string {
	sign := "+"
	if minutes < 0 {
		sign = "-"
		minutes = -minutes
	}
	return fmt.Sprintf("%s%02d:%02d", sign, minutes/60, minutes%60)
}

func addStage1Timezone(ctx context.Context, db *database.DB, activityID string, data *model.ActivityData, fields map[string]any) error {
	tz, err := StartTimezone(ctx, db.Pool, activityID, data)
	if err != nil {
		slog.Warn("stage1: could not check the time zone", "activity_id", activityID, "error", err)
	}
	if tz == "" {
		tz = stage1FallbackTimezone(data)
	}
	if tz != "" {
		fields["timezone"] = tz
	}
	return err
}

package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// activityRow holds the stored totals the check compares and the labels the
// report groups by. The check input itself comes from
// database.LoadValueCheckInputTx.
type activityRow struct {
	ID, Sport       string
	MovingS         *int32
	DistanceM       *float64
	GainM, LossM    *float64
	Format          string
	PlatformLinked  bool
	ElevationSource string
	// DeviceName, DeviceManufacturer and DeviceProductID describe the
	// linked recording device; SourceDevice is the recorder name stored on
	// the activity itself.
	DeviceName         string
	DeviceManufacturer string
	DeviceProductID    *int32
	SourceDevice       string
}

func loadActivityRow(ctx context.Context, tx pgx.Tx, id string) (activityRow, error) {
	var r activityRow
	var format, elevSrc, devName, devMfr, srcDev *string
	err := tx.QueryRow(ctx, `
		SELECT a.id::text, a.sport_type, a.moving_time_s,
		       a.distance_m, a.elevation_gain_m, a.elevation_loss_m,
		       a.original_file_format,
		       (a.strava_activity_id IS NOT NULL OR a.komoot_tour_id IS NOT NULL),
		       a.elevation_source,
		       d.product_name, d.manufacturer, d.product_id, a.source_device
		FROM activities a
		LEFT JOIN devices d ON d.id = a.recording_device_id
		WHERE a.id = $1`, id).Scan(
		&r.ID, &r.Sport, &r.MovingS,
		&r.DistanceM, &r.GainM, &r.LossM,
		&format, &r.PlatformLinked,
		&elevSrc, &devName, &devMfr, &r.DeviceProductID, &srcDev)
	if err != nil {
		return r, fmt.Errorf("activity row: %w", err)
	}
	r.Format = deref(format)
	r.ElevationSource = deref(elevSrc)
	r.DeviceName = deref(devName)
	r.DeviceManufacturer = deref(devMfr)
	r.SourceDevice = deref(srcDev)
	return r, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// fileValues returns the stored totals as the file values to check, with
// the origin flags the default origins of the activity's file format imply
// (model.TotalsOrigins.OrDefault, as the totals write path applies them).
func (r activityRow) fileValues() valuecheck.FileValues {
	o := model.TotalsOrigins{}.OrDefault(r.Format, r.PlatformLinked && r.Format == "")
	fv := valuecheck.FileValues{
		DistanceM:         r.DistanceM,
		ElevationGainM:    r.GainM,
		ElevationLossM:    r.LossM,
		MovingTimeDerived: o.MovingTime == model.OriginParserDerived || o.MovingTime == model.OriginPlatform,
		ElevationPlatform: o.Elevation == model.OriginPlatform,
	}
	if r.MovingS != nil {
		x := float64(*r.MovingS)
		fv.MovingTimeS = &x
	}
	return fv
}

// record labels a check result with the activity's source class, device
// product, recorder name and sport.
func (r activityRow) record(res valuecheck.Result) record {
	rec := newRecord(classifySource(r.Format, r.PlatformLinked), deviceLabel(r.DeviceName, r.DeviceManufacturer, r.DeviceProductID), res)
	rec.SourceDevice = r.SourceDevice
	if rec.SourceDevice == "" {
		rec.SourceDevice = noDeviceLabel
	}
	rec.Sport = r.Sport
	return rec
}

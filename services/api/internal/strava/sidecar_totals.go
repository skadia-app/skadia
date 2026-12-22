package strava

import (
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

// RecoverSidecarTotalsFromSourceFields fills totals that an older CSV-import
// sidecar did not store from the raw row it kept in SourceFields. Only
// headers that occur once in the export are used; Distance and Max Heart Rate
// appear twice and were merged when the row was stored, so they are skipped.
// Values already present in the sidecar are never changed.
func RecoverSidecarTotalsFromSourceFields(mf *sidecar.ManualActivityFile) {
	if mf == nil || mf.FileFormat != importutil.SidecarFormatStravaCSV || len(mf.SourceFields) == 0 {
		return
	}
	num := func(header string) float64 {
		v, _ := parseNumber(mf.SourceFields[header])
		if v < 0 {
			return 0
		}
		return v
	}
	if mf.MovingTimeS == 0 {
		mf.MovingTimeS = num("Bewegungszeit")
	}
	if mf.ElevationLossM == 0 {
		mf.ElevationLossM = num("Höhenunterschied")
	}
	if mf.AvgSpeedMS == 0 {
		mf.AvgSpeedMS = num("Durchschnittliche Geschwindigkeit")
	}
	if mf.MaxSpeedMS == 0 {
		mf.MaxSpeedMS = num("Höchstgeschw.")
	}
	if mf.MaxElevationM == 0 {
		mf.MaxElevationM = num("Max. Höhe")
	}
	if mf.MinElevationM == 0 {
		mf.MinElevationM = num("Min. Höhe")
	}
	if mf.AvgHeartRate == 0 {
		mf.AvgHeartRate = num("Durchschnittliche Herzfrequenz")
	}
	if mf.AvgCadence == 0 {
		mf.AvgCadence = num("Durchschnittliche Trittfrequenz")
	}
	if mf.TotalCalories == 0 {
		mf.TotalCalories = int(num("Kalorien"))
	}
	if mf.AvgTempC == 0 {
		mf.AvgTempC = num("Durchschnittliche Temperatur")
	}
}

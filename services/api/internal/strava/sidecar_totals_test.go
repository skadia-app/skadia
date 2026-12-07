package strava

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func TestRecoverSidecarTotalsFromSourceFields(t *testing.T) {
	mf := &sidecar.ManualActivityFile{
		FileFormat:   "strava_csv",
		DistanceM:    1000,
		AvgHeartRate: 111,
		SourceFields: map[string]string{
			"Bewegungszeit": "3500", "Durchschnittliche Herzfrequenz": "140", "Kalorien": "640",
			"Durchschnittliche Geschwindigkeit": "3,5", "Höhenunterschied": "300,5",
			"Max. Herzfrequenz": "190", "Distanz": "99999",
		},
	}
	RecoverSidecarTotalsFromSourceFields(mf)
	if mf.MovingTimeS != 3500 || mf.TotalCalories != 640 || mf.AvgSpeedMS != 3.5 || mf.ElevationLossM != 300.5 {
		t.Fatalf("not recovered: %+v", mf)
	}
	if mf.AvgHeartRate != 111 || mf.DistanceM != 1000 || mf.MaxHeartRate != 0 {
		t.Fatalf("existing or ambiguous values touched: %+v", mf)
	}
	manual := &sidecar.ManualActivityFile{FileFormat: "manual", SourceFields: map[string]string{"Bewegungszeit": "5"}}
	RecoverSidecarTotalsFromSourceFields(manual)
	if manual.MovingTimeS != 0 {
		t.Fatal("recovery applied to a non-CSV sidecar")
	}
}

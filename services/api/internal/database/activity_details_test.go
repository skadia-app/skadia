package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestLapColumnAlignment checks that the column lists of laps and segment laps
// match the lists of values and destinations. A lap insert with more values
// than columns once failed with SQLSTATE 42601 on every recompute. That each
// inserted value belongs to its column is covered by the round trips in
// lap_columns_test.go.
func TestLapColumnAlignment(t *testing.T) {
	columns := sqlColumnNames(lapColumnsSQL)
	if values := lapInsertValues(&model.LapRecord{}); len(values) != len(columns) {
		t.Errorf("%d insert values for %d lap columns", len(values), len(columns))
	}
	var lap model.LapResponse
	checkColumnDests(t, &lap, columns, lapScanDest(&lap))

	var segmentLap model.SegmentLapRecord
	checkColumnDests(t, &segmentLap, sqlColumnNames(segmentLapColumnsSQL), segmentLapFields(&segmentLap))
}

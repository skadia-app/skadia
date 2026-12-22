package fitimport

import (
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
)

func powerRecords(watts ...uint16) []*mesgdef.Record {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	records := make([]*mesgdef.Record, len(watts))
	for i, w := range watts {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = start.Add(time.Duration(i) * time.Second)
		rec.Power = w
		records[i] = rec
	}
	return records
}

func TestExtractStreams_KeepsZeroPower(t *testing.T) {
	streams := ExtractStreams(powerRecords(200, 0, 0xFFFF, 40000), nil)
	if len(streams) != 4 {
		t.Fatalf("got %d points, want 4", len(streams))
	}
	if streams[1].PowerW == nil || *streams[1].PowerW != 0 {
		t.Errorf("freewheeling sample = %v, want 0 W", streams[1].PowerW)
	}
	for _, p := range streams[2:] {
		if p.PowerW != nil {
			t.Errorf("invalid sample = %d W, want none", *p.PowerW)
		}
	}
}

func TestExtractStreams_OnlyZerosIsNoPowerMeasurement(t *testing.T) {
	for i, p := range ExtractStreams(powerRecords(0, 0, 0), nil) {
		if p.PowerW != nil {
			t.Errorf("point %d carries %d W, want none", i, *p.PowerW)
		}
	}
}

// Some devices write a second row for a second with 0 W in it.
func TestExtractStreams_PositivePowerWinsAtSameTime(t *testing.T) {
	for _, watts := range [][]uint16{{200, 180, 0}, {200, 0, 180}} {
		records := powerRecords(watts...)
		records[2].Timestamp = records[1].Timestamp
		streams := ExtractStreams(records, nil)
		if len(streams) != 2 || streams[1].PowerW == nil || *streams[1].PowerW != 180 {
			t.Errorf("watts %v: got %d points, second = %v, want 180 W", watts, len(streams), streams[len(streams)-1].PowerW)
		}
	}
}

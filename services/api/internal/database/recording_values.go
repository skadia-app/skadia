package database

import (
	"math"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Keep valid numbering. A duplicate or missing index makes it unreliable
// for the entire group, so use recording order on a copy. Zones already
// refer to their parents by UUID.
func uniqueRecordingIndexes[T any, I int | int16](rows []T, index func(*T) *I, maxIndex int) []T {
	seen := make(map[int]bool, len(rows))
	for i := range rows {
		n := int(*index(&rows[i]))
		if seen[n] || n < 0 || n > maxIndex || n == math.MaxUint16 {
			out := slices.Clone(rows)
			for j := range out {
				*index(&out[j]) = I(j)
			}
			return out
		}
		seen[n] = true
	}
	return rows
}

func normalizedRecording(d *model.ActivityData) *model.ActivityData {
	out := *d
	out.Laps = uniqueRecordingIndexes(d.Laps, func(l *model.LapRecord) *int { return &l.MessageIndex }, math.MaxInt32)
	out.SegmentLaps = uniqueRecordingIndexes(d.SegmentLaps, func(l *model.SegmentLapRecord) *int16 { return &l.MessageIndex }, math.MaxInt16)
	out.Sets = uniqueRecordingIndexes(d.Sets, func(s *model.SetRecord) *int16 { return &s.MessageIndex }, math.MaxInt16)
	out.Lengths = uniqueRecordingIndexes(d.Lengths, func(l *model.LengthRecord) *int { return &l.MessageIndex }, math.MaxInt32)
	out.Splits = uniqueRecordingIndexes(d.Splits, func(s *model.SplitRecord) *int { return &s.MessageIndex }, math.MaxInt32)
	out.SplitSummaries = uniqueRecordingIndexes(d.SplitSummaries, func(s *model.SplitSummaryRecord) *int { return &s.MessageIndex }, math.MaxInt32)
	out.DiveGases = uniqueRecordingIndexes(d.DiveGases, func(g *model.DiveGas) *int { return &g.GasIndex }, math.MaxInt16)
	return &out
}

// Unsigned recording fields can exceed the signed storage width.
func recordingSmallInt(n *int) *int {
	if n == nil || *n < 0 || *n > math.MaxInt16 {
		return nil
	}
	return n
}

func recordingCount(n int) *int {
	if n < 0 || n > math.MaxInt32 {
		return nil
	}
	return nilIfZeroInt(n)
}

func recordingVoltage(v float64) *float64 {
	// The column stores two digits before the decimal point and three after.
	if v < 0 || math.Round(v*1000) >= 100000 {
		return nil
	}
	return nilIfZeroF64(v)
}

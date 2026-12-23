package activityutil

// MeanCadence averages cadence over a window of a recording. Unlike MeanPower it
// leaves out zeros: the value says how fast someone pedalled or stepped, not how
// often they stood still or coasted. ok is false when the window has no cadence.
// The frontend averages a selected range the same way
// (ComparisonSummaryTable.tsx), and so does the SQL for the totals of merged
// activities (cadence > 0).
func MeanCadence[T any, N sampleValue](window []T, cadence func(*T) *N) (mean float64, ok bool) {
	var sum float64
	var count int
	for i := range window {
		if v := cadence(&window[i]); v != nil && *v > 0 {
			sum += float64(*v)
			count++
		}
	}
	if count == 0 {
		return 0, false
	}
	return sum / float64(count), true
}

// ClearIdleCadence removes the cadence of a recording that never rises above 0:
// it had no working sensor. Parsed files lose it already
// (ConsolidateParsedStreams), earlier GPX and TCX imports stored it.
func ClearIdleCadence[T any](points []T, cadence func(*T) **int16) {
	for i := range points {
		if v := *cadence(&points[i]); v != nil && *v > 0 {
			return
		}
	}
	for i := range points {
		*cadence(&points[i]) = nil
	}
}

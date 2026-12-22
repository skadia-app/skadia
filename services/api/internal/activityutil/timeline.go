package activityutil

import (
	"iter"
	"math"
	"time"
)

type sampleValue interface {
	~int | ~int16 | ~uint16 | ~float64
}

// Sample is the value of a channel at one point in time. Points First..End-1 of
// the stream share that time; some devices write several rows per second and
// fill a channel in only one of them.
type Sample struct {
	First, End int
	Time       time.Time
	// Value is the highest value of these rows, 0 when Missing.
	Value float64
	// Missing is true when none of the rows has a valid value. A negative value
	// is invalid, and so is one beyond the stored range: 65535 is a placeholder
	// for "no value".
	Missing bool
}

// Samples yields one channel of a time-ordered stream, one sample per distinct
// time. value returns the time and the value of a point.
func Samples[T any, N sampleValue](points []T, value func(*T) (time.Time, *N)) iter.Seq[Sample] {
	return func(yield func(Sample) bool) {
		for i := 0; i < len(points); {
			at, _ := value(&points[i])
			s := Sample{First: i, Time: at, Missing: true}
			for ; i < len(points); i++ {
				t, v := value(&points[i])
				if !t.Equal(at) {
					break
				}
				if v != nil && *v >= 0 && float64(*v) <= math.MaxInt16 {
					s.Value, s.Missing = max(s.Value, float64(*v)), false
				}
			}
			s.End = i
			if !yield(s) {
				return
			}
		}
	}
}

// SampleHold is the longest time a sample stands for: until the next sample,
// but not across a pause. Recordings with variable intervals store a sample at
// least every few seconds; sparser recordings have gaps.
const SampleHold = 10 * time.Second

// TimelineSegment is a stretch of constant value, [StartMs, EndMs) after the
// start of the recording.
type TimelineSegment struct {
	StartMs, EndMs int64
	Value          float64
	// Gap is true for a pause or a longer dropout; Value is 0.
	Gap bool
	// Index is the stream index of the first point of the sample the segment
	// follows.
	Index int
}

// Timeline is one channel of a recording over time, without holes between the
// segments.
type Timeline []TimelineSegment

// NewTimeline builds the timeline of a time-ordered stream. A sample holds
// until the next one, at most SampleHold; after that the timeline has a gap. The
// last sample holds 1 s. A point without a value continues the sample before it.
// The timeline is empty when no point has a value. Power has to be filled
// (FillPower).
func NewTimeline[T any, N sampleValue](points []T, value func(*T) (time.Time, *N)) Timeline {
	if len(points) == 0 {
		return nil
	}
	line := make(Timeline, 0, len(points))
	start, _ := value(&points[0])
	var from, holdEnd int64
	var held float64
	empty := true
	for s := range Samples(points, value) {
		to := from + 1000
		if s.End < len(points) {
			next, _ := value(&points[s.End])
			to = max(from, next.Sub(start).Milliseconds())
		}
		if !s.Missing {
			empty = false
			held, holdEnd = s.Value, from+SampleHold.Milliseconds()
		}
		split := min(max(holdEnd, from), to)
		if from < split {
			line = append(line, TimelineSegment{StartMs: from, EndMs: split, Value: held, Index: s.First})
		}
		if split < to {
			line = append(line, TimelineSegment{StartMs: split, EndMs: to, Gap: true, Index: s.First})
		}
		from = to
	}
	if empty {
		return nil
	}
	return line
}

// Covered is the time with a value, without gaps.
func (line Timeline) Covered() time.Duration {
	var ms int64
	for _, seg := range line {
		if !seg.Gap {
			ms += seg.EndMs - seg.StartMs
		}
	}
	return time.Duration(ms) * time.Millisecond
}

// Seconds yields the value at each full second after the start of the
// recording. Seconds inside a gap are left out.
func (line Timeline) Seconds() iter.Seq2[int, float64] {
	return func(yield func(int, float64) bool) {
		for _, seg := range line {
			if seg.Gap {
				continue
			}
			for s := (seg.StartMs + 999) / 1000; s*1000 < seg.EndMs; s++ {
				if !yield(int(s), seg.Value) {
					return
				}
			}
		}
	}
}

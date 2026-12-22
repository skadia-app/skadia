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

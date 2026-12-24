package fitimport

import (
	"math"

	"github.com/muktihari/fit/profile/basetype"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
)

// fitInteger covers the integer and enum types of raw FIT fields.
type fitInteger interface {
	~int8 | ~int16 | ~int32 | ~uint8 | ~uint16 | ~uint32
}

// intPtr converts a raw value to the integer type of a model field. It returns
// nil for the invalid marker of the raw type. Zero is a value: fields where
// zero means missing check that themselves.
func intPtr[To int16 | int32, From fitInteger](raw, invalid From) *To {
	if raw == invalid {
		return nil
	}
	return new(To(raw))
}

// scaledPtr takes a converted value that is NaN if the raw value was the
// invalid marker, as Scaled accessors and semicircles.ToDegrees return it, and
// returns nil in that case.
func scaledPtr(scaled float64) *float64 {
	return activityutil.FinitePtr(&scaled)
}

// float32Ptr converts a raw float32 value. Only the invalid marker is missing;
// other NaN values are kept.
func float32Ptr(raw float32) *float64 {
	if math.Float32bits(raw) == basetype.Float32Invalid {
		return nil
	}
	return new(float64(raw))
}

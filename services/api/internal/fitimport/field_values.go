package fitimport

import (
	"fmt"
	"math"
	"strings"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/typedef"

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

// detailInt omits unsigned values that would wrap in a signed detail column.
func detailInt[To int16 | int32, From fitInteger](raw, invalid From) *To {
	if int64(To(raw)) != int64(raw) {
		return nil
	}
	return intPtr[To](raw, invalid)
}

// scaledPtr takes a converted value that is NaN if the raw value was the
// invalid marker, as Scaled accessors and semicircles.ToDegrees return it, and
// returns nil in that case.
func scaledPtr(scaled float64) *float64 {
	return activityutil.FinitePtr(&scaled)
}

// preferScaled returns the first converted value, or the fallback if the first
// is NaN because its raw value was the invalid marker.
func preferScaled(scaled, fallback float64) float64 {
	if math.IsNaN(scaled) {
		return fallback
	}
	return scaled
}

// float32Ptr converts a raw float32 value. Only the invalid marker is missing;
// other NaN values are kept.
func float32Ptr(raw float32) *float64 {
	if math.Float32bits(raw) == basetype.Float32Invalid {
		return nil
	}
	return new(float64(raw))
}

// uint8Float converts an unscaled raw value to a float that is NaN for the
// invalid marker, like the result of a Scaled accessor.
func uint8Float(raw uint8) float64 {
	if raw == basetype.Uint8Invalid {
		return math.NaN()
	}
	return float64(raw)
}

// intValue is intPtr for model fields that hold zero when a value is missing.
func intValue[From fitInteger](raw, invalid From) int {
	if raw == invalid {
		return 0
	}
	return int(raw)
}

// scaledValue is scaledPtr for model fields that hold zero when a value is
// missing.
func scaledValue(scaled float64) float64 {
	return activityutil.FiniteValue(scaled)
}

// enumName returns the lower-case name of an enum value, or "" for the invalid
// marker.
func enumName[T interface {
	comparable
	fmt.Stringer
}](value, invalid T) string {
	if value == invalid {
		return ""
	}
	return strings.ToLower(value.String())
}

// Preserve positions in parallel arrays. Use the unknown marker for an
// element that cannot fit in the destination type.
// A missing array stays nil, an empty one stays empty.
func widenInts[To int16 | int32, From ~uint8 | ~uint16](raw []From) []To {
	if raw == nil {
		return nil
	}
	out := make([]To, len(raw))
	for i, v := range raw {
		if int64(To(v)) != int64(v) {
			out[i] = -1
			continue
		}
		out[i] = To(v)
	}
	return out
}

// scaleInts divides an array of raw values by the scale of their field.
// Elements are not checked for the invalid marker. A missing array stays nil.
func scaleInts(raw []uint16, scale float64) []float64 {
	if raw == nil {
		return nil
	}
	out := make([]float64, len(raw))
	for i, v := range raw {
		out[i] = float64(v) / scale
	}
	return out
}

// avgPowerPhase returns start and end of the average power phase of a lap or
// segment lap in degrees, nil if the array is too short. The angles are not
// checked for the invalid marker.
func avgPowerPhase(raw []uint8) (start, end *float64) {
	const scale = 0.7111111
	if len(raw) < 2 {
		return nil, nil
	}
	return new(float64(raw[0]) / scale), new(float64(raw[1]) / scale)
}

// balancePct returns the left/right balance of a lap or segment lap in percent
// without the bit that marks the side.
func balancePct(raw typedef.LeftRightBalance100) *float64 {
	if raw == typedef.LeftRightBalance100Invalid {
		return nil
	}
	return new(float64(raw&typedef.LeftRightBalance100Mask) / 100.0)
}

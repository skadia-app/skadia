package activityutil

import (
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// FillPower replaces the stored power of a recording by the values it stands
// for, so that every reader sees the same:
//
//   - A recording that never rises above 0 W had no working power measurement
//     and gets no power at all.
//   - Earlier FIT imports dropped zeros. In a recording with power but without a
//     single zero, a missing sample therefore becomes 0 W. Next to recorded zeros
//     it is a dropout and stays empty.
//   - Rows of one time are one sample: all of them get its value (Samples).
//   - A recording can hold a second power channel, the developer field
//     model.DeveloperPowerField, typically of a foot pod. One of the two channels
//     applies to the whole recording (developerPowerApplies); they are never
//     mixed.
//
// The stream of a merged activity (kind.Merged) holds the points of all its
// recordings, so a point without power usually belongs to a device without a
// power meter and never becomes 0 W.
//
// The effective stream loads of package database return filled power. Whoever
// reads stored or parsed points calls FillPower first, on all points the
// activity covers. Of a trimmed or split recording only these decide, so that
// every reader comes to the same result (editor.Window.FillPower). One case
// differs: if they never rise above 0 W, the totals are 0 W, because the whole
// recording shows a power meter, but the stream loads show no power. The rule
// cannot tell an earlier import from another source that never reached 0 W, nor
// from a trimmed recording whose only zeros were cut off; there it reads
// dropouts as 0 W.
//
// The ML service reads stored streams itself and has the same rule in
// services/ml/analytics/feature_store.py (fill_power): change both together.
//
// power returns the time and the power field of a point, developer its developer
// power; nil stands for points without developer fields. The values that fields
// point to stay unchanged.
func FillPower[T any, N sampleValue](points []T, kind model.RecordingKind, power func(*T) (time.Time, **N), developer func(*T) *float64) {
	setPower(points, choosePower(points, kind, power, developer), power, developer)
}

// powerRule says how to read the stored power of a recording (FillPower).
type powerRule struct {
	// measured: the device has a power measurement.
	measured bool
	// missingIsZero: a missing sample of the device is 0 W.
	missingIsZero bool
	// developer: the developer channel applies instead of the device.
	developer bool
}

// choosePower finds the rule for a recording.
func choosePower[T any, N sampleValue](points []T, kind model.RecordingKind, power func(*T) (time.Time, **N), developer func(*T) *float64) powerRule {
	device := deviceChannel(power)
	measured, zero := measuredPower(points, device)
	rule := powerRule{measured: measured, missingIsZero: measured && !zero && !kind.Merged}
	if developer != nil {
		second := developerChannel(power, developer)
		if works, _ := measuredPower(points, second); works {
			rule.developer = !measured || developerPowerApplies(points, kind, device, second)
		}
	}
	return rule
}

// setPower replaces the power of points by the values rule chooses.
func setPower[T any, N sampleValue](points []T, rule powerRule, power func(*T) (time.Time, **N), developer func(*T) *float64) {
	if rule.developer {
		// No import dropped zeros of this field: a missing value is a dropout.
		setChannel(points, power, developerChannel(power, developer), func(s Sample) bool { return s.Missing })
		return
	}
	setChannel(points, power, deviceChannel(power), func(s Sample) bool {
		return !rule.measured || s.Missing && !rule.missingIsZero
	})
}

func deviceChannel[T any, N sampleValue](power func(*T) (time.Time, **N)) func(*T) (time.Time, *N) {
	return func(p *T) (time.Time, *N) {
		at, watts := power(p)
		return at, *watts
	}
}

func developerChannel[T any, N sampleValue](power func(*T) (time.Time, **N), developer func(*T) *float64) func(*T) (time.Time, *float64) {
	return func(p *T) (time.Time, *float64) {
		at, _ := power(p)
		return at, developer(p)
	}
}

// measuredPower reports whether a channel rises above 0 W and whether it has a
// zero.
func measuredPower[T any, N sampleValue](points []T, channel func(*T) (time.Time, *N)) (measured, zero bool) {
	for s := range Samples(points, channel) {
		measured = measured || s.Value > 0
		zero = zero || !s.Missing && s.Value == 0
	}
	return measured, zero
}

// developerPowerApplies chooses between two measured power channels. On foot
// the developer channel applies: a foot pod measures more precisely than the
// watch estimates. In other sports the power of the device applies. A channel
// that covers less than half of the recording gives way if the other one covers
// more: a sensor that failed early says nothing about the rest. Only recorded
// samples count, not the 0 W that stand for missing ones.
func developerPowerApplies[T any, N sampleValue](points []T, kind model.RecordingKind, device func(*T) (time.Time, *N), developer func(*T) (time.Time, *float64)) bool {
	recorded := NewTimeline(points, func(p *T) (time.Time, *int16) {
		at, _ := device(p)
		return at, new(int16(0))
	}).Covered()
	deviceS, developerS := NewTimeline(points, device).Covered(), NewTimeline(points, developer).Covered()
	if kind.OnFoot {
		return 2*developerS >= recorded || developerS >= deviceS
	}
	return 2*deviceS < recorded && deviceS < developerS
}

// setChannel gives all rows of a sample the value of channel, or none where empty
// says so.
func setChannel[T any, N, C sampleValue](points []T, power func(*T) (time.Time, **N), channel func(*T) (time.Time, *C), empty func(Sample) bool) {
	for s := range Samples(points, channel) {
		none, value := empty(s), N(math.Round(s.Value))
		var filled *N
		for i := s.First; i < s.End; i++ {
			_, watts := power(&points[i])
			switch {
			case none:
				*watts = nil
			case *watts == nil || **watts != value:
				if filled == nil {
					filled = new(value)
				}
				*watts = filled
			}
		}
	}
}

// FillStreamPower is FillPower for stream points.
func FillStreamPower(points []model.StreamPoint, kind model.RecordingKind) {
	FillStreamPowerAs(points, points, kind)
}

// FillStreamPowerAs fills the power of points by the rule that basis, a part of
// the same recording, stands for. A part that never rises above 0 W, such as a
// descent, cannot tell whether there was a power meter: all points decide then.
func FillStreamPowerAs(points, basis []model.StreamPoint, kind model.RecordingKind) {
	rule := choosePower(basis, kind, streamPower, streamDeveloperPower)
	if !rule.measured && !rule.developer {
		rule = choosePower(points, kind, streamPower, streamDeveloperPower)
	}
	setPower(points, rule, streamPower, streamDeveloperPower)
}

func streamPower(p *model.StreamPoint) (time.Time, **int16) { return p.Time, &p.PowerW }

func streamDeveloperPower(p *model.StreamPoint) *float64 { return DeveloperPower(p.DeveloperFields) }

// DeveloperPower returns the power among the developer fields of a point.
func DeveloperPower(fields map[string]any) *float64 {
	if watts, ok := DeveloperFieldNumber(fields[model.DeveloperPowerField]); ok {
		return &watts
	}
	return nil
}

// DeveloperFieldNumber returns the number in a developer field. A parsed file
// holds the type of the field definition, a stored recording always float64.
// ok is false for other values, NaN and infinity.
func DeveloperFieldNumber(value any) (number float64, ok bool) {
	switch v := value.(type) {
	case float64:
		number = v
	case float32:
		number = float64(v)
	case int8:
		number = float64(v)
	case int16:
		number = float64(v)
	case int32:
		number = float64(v)
	case int64:
		number = float64(v)
	case int:
		number = float64(v)
	case uint8:
		number = float64(v)
	case uint16:
		number = float64(v)
	case uint32:
		number = float64(v)
	case uint64:
		number = float64(v)
	default:
		return 0, false
	}
	return number, !math.IsNaN(number) && !math.IsInf(number, 0)
}

// SetDeveloperPower sets the developer power of a point that was loaded without
// its developer fields.
func SetDeveloperPower(p *model.StreamPoint, watts *float64) {
	if watts != nil {
		p.DeveloperFields = map[string]any{model.DeveloperPowerField: *watts}
	}
}

// HasDeveloperPower reports whether a recording has a working second power
// channel (FillPower). The totals a device stores do not know about it.
func HasDeveloperPower(points []model.StreamPoint) bool {
	measured, _ := measuredPower(points, func(p *model.StreamPoint) (time.Time, *float64) {
		return p.Time, DeveloperPower(p.DeveloperFields)
	})
	return measured
}

// MeanPower averages filled power (FillPower) over a window of a recording.
// Zeros count: freewheeling is part of the average. ok is false when the window
// has no power.
func MeanPower[T any, N sampleValue](window []T, power func(*T) (time.Time, *N)) (mean float64, ok bool) {
	var sum float64
	var count int
	for s := range Samples(window, power) {
		if !s.Missing {
			sum += s.Value
			count++
		}
	}
	if count == 0 {
		return 0, false
	}
	return sum / float64(count), true
}

// StreamPointPower returns time and power of a stream point.
func StreamPointPower(p *model.StreamPoint) (time.Time, *int16) { return p.Time, p.PowerW }

// cleanParsedZeros prepares a channel of a parsed file, power or cadence, for the
// consolidation of its rows. A recording that contains nothing but zeros had no
// working sensor and loses them, so it is not taken for a recording with that
// channel. Where rows share a timestamp, a zero gives way to a positive sample:
// some devices fill the additional row with 0.
func cleanParsedZeros(points []model.StreamPoint, channel func(*model.StreamPoint) **int16) {
	positiveAt := make(map[time.Time]struct{})
	for i := range points {
		if v := *channel(&points[i]); v != nil && *v > 0 {
			positiveAt[canonicalTimeKey(points[i].Time)] = struct{}{}
		}
	}
	for i := range points {
		v := channel(&points[i])
		if *v == nil || **v > 0 {
			continue
		}
		if _, superseded := positiveAt[canonicalTimeKey(points[i].Time)]; superseded || len(positiveAt) == 0 {
			*v = nil
		}
	}
}

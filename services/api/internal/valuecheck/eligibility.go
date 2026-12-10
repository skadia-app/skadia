package valuecheck

// EligibilityStatus says whether a metric is checked.
type EligibilityStatus string

// Eligibility statuses.
const (
	// EligibilityChecked: rules run and verdicts may lead to corrections.
	EligibilityChecked EligibilityStatus = "checked"
	// EligibilityHintOnly: rules run, but the verdict is never
	// "impossible" and never leads to an automatic correction.
	EligibilityHintOnly EligibilityStatus = "hint_only"
	// EligibilityUnknown: the metric cannot be checked; verdict "unknown".
	EligibilityUnknown EligibilityStatus = "unknown"
)

// Eligibility reason codes.
const (
	EligReasonNoStreams        = "no_streams"
	EligReasonManual           = "manual"
	EligReasonMultisportParent = "multisport_parent"
	EligReasonWaterNoGPS       = "water_no_gps"
	EligReasonOpenWater        = "open_water"
	EligReasonVirtualOrIndoor  = "virtual_or_indoor"
	EligReasonNoGPS            = "no_gps"
	EligReasonNoAltitude       = "no_altitude"
	EligReasonDistanceSensor   = "distance_sensor"
)

// EligibilityInput holds the facts eligibility depends on. All of them are
// plain values so the decision stays pure.
type EligibilityInput struct {
	HasStreams bool
	IsManual   bool
	// IsVirtual and IsIndoor carry model.Activity.IsVirtual and IsIndoor.
	IsVirtual, IsIndoor bool
	// GPSCoverage is GPSQuality.Coverage.
	GPSCoverage float64
	// HasAltitude: at least two usable samples carry an altitude.
	HasAltitude bool
	// HasDeviceSpeed: a usable sample carries a device speed.
	HasDeviceSpeed bool
	// WaterSport and OpenWater are sport-category flags: WaterSport for
	// swimming (and other water sports), OpenWater for open-water swimming.
	WaterSport, OpenWater bool
	// MultisportParent: the activity aggregates child activities.
	MultisportParent bool
	// DistanceFromSensor: the file distance comes from a foot pod, wheel
	// sensor or track mode rather than from GPS.
	DistanceFromSensor bool
}

// MetricEligibility is the eligibility of one metric.
type MetricEligibility struct {
	Status EligibilityStatus `json:"status"`
	Reason string            `json:"reason,omitempty"`
}

// Eligibility holds the eligibility of the three metrics.
type Eligibility struct {
	Distance   MetricEligibility `json:"distance"`
	Elevation  MetricEligibility `json:"elevation"`
	MovingTime MetricEligibility `json:"moving_time"`
}

// Eligible decides per metric whether it is checked. The rows are applied
// in order; the first that matches decides:
//
//  1. no stream or manual activity: all unknown;
//  2. multisport parent: all unknown (aggregated from the children);
//  3. water sport without GPS (water_no_gps; a pool swim, or open water
//     with the receiver under water): all unknown;
//  4. open-water swim: distance and moving time hint-only, elevation
//     unknown;
//  5. virtual or indoor: distance and elevation unknown, moving time
//     checked only with device speed;
//  6. no GPS (coverage below minGPSCoverage): distance and moving time
//     unknown, elevation checked when altitude is present;
//  7. otherwise all checked, with distance hint-only when it comes from a
//     sensor and elevation unknown without altitude.
func Eligible(e EligibilityInput) Eligibility {
	all := func(s EligibilityStatus, reason string) Eligibility {
		m := MetricEligibility{Status: s, Reason: reason}
		return Eligibility{Distance: m, Elevation: m, MovingTime: m}
	}
	unknown := func(reason string) MetricEligibility {
		return MetricEligibility{Status: EligibilityUnknown, Reason: reason}
	}
	checked := MetricEligibility{Status: EligibilityChecked}
	noGPS := e.GPSCoverage < minGPSCoverage
	elevation := checked
	if !e.HasAltitude {
		elevation = unknown(EligReasonNoAltitude)
	}

	switch {
	case !e.HasStreams:
		return all(EligibilityUnknown, EligReasonNoStreams)
	case e.IsManual:
		return all(EligibilityUnknown, EligReasonManual)
	case e.MultisportParent:
		return all(EligibilityUnknown, EligReasonMultisportParent)
	case e.WaterSport && noGPS:
		return all(EligibilityUnknown, EligReasonWaterNoGPS)
	case e.OpenWater:
		hint := MetricEligibility{Status: EligibilityHintOnly, Reason: EligReasonOpenWater}
		return Eligibility{Distance: hint, Elevation: unknown(EligReasonOpenWater), MovingTime: hint}
	case e.IsVirtual || e.IsIndoor:
		moving := checked
		if !e.HasDeviceSpeed {
			moving = unknown(EligReasonVirtualOrIndoor)
		}
		return Eligibility{
			Distance:   unknown(EligReasonVirtualOrIndoor),
			Elevation:  unknown(EligReasonVirtualOrIndoor),
			MovingTime: moving,
		}
	case noGPS:
		return Eligibility{Distance: unknown(EligReasonNoGPS), Elevation: elevation, MovingTime: unknown(EligReasonNoGPS)}
	}
	distance := checked
	if e.DistanceFromSensor {
		distance = MetricEligibility{Status: EligibilityHintOnly, Reason: EligReasonDistanceSensor}
	}
	return Eligibility{Distance: distance, Elevation: elevation, MovingTime: checked}
}

package valuecheck

import "time"

// AlgorithmVersion identifies the derivation algorithm and its thresholds.
// It stays 1 until the first release that persists check results or
// decisions: before that nothing stored depends on it. From that release on,
// every change of a constant in this file or of the semantics of a
// derivation or rule bumps it, so stored results computed with an older
// version can be refreshed.
const AlgorithmVersion = 1

// Track structure.
const (
	// gapThreshold: consecutive GPS fixes further apart than this form a gap.
	// The cleaned distance bridges a gap with its straight-line distance;
	// filters and the lower bound never reach across one.
	gapThreshold = 5 * time.Minute
)

// Stored timestamps.
const (
	// timestampResolution: records sharing a stored timestamp are spread
	// over at most this span (see spreadTimes). Stored stream times have
	// whole-second resolution.
	timestampResolution = time.Second
)

// Cleaned GPS distance, step 1: spike and excursion rejection.
const (
	// spikeMedianWindow is the half width of the window for the local median
	// speed around a point.
	spikeMedianWindow = 30 * time.Second
	// spikeMedianFactor and spikeMedianOffsetMS form the spike threshold
	// max(spikeMedianFactor × median, median + spikeMedianOffsetMS).
	spikeMedianFactor   = 3.0
	spikeMedianOffsetMS = 10.0
	// excursionMaxPoints is the longest run of points that can be rejected
	// as one excursion.
	excursionMaxPoints = 10
)

// Per-point speed: isolated peaks (see rejectSpeedPeaks). A step whose
// point-to-point speed exceeds the spike threshold of the median of up to
// peakNeighbourSteps contiguous steps on each side (one side at a segment
// end or next to a gap) counts with that median. Fewer than
// peakMinNeighbours neighbours leave the step as it is. Ten neighbours keep
// the median at the surrounding speed when two or three noisy fixes sit
// next to each other, and at the start of a segment, where the first step
// enters the window twice (the first timestamp uses the next step).
const (
	peakNeighbourSteps = 5
	peakMinNeighbours  = 3
)

// Cleaned GPS distance, step 2: endpoint outliers.
const (
	// endpointTestPoints: the first and last endpointTestPoints accepted
	// points of a piece are each tested against the next endpointTestPoints.
	endpointTestPoints = 5
	// endpointMinVotes: a tested point is rejected when its implied speed to
	// at least this many reference points exceeds the spike threshold.
	endpointMinVotes = 3
)

// Stationarity (cleaned GPS distance step 3, and moving time). One
// classification serves both (see stopWindows): a stop starts when every
// accepted fix stays within stopDisplacement of the first one for
// stopWindow and, with barometric altitude, the altitude trend of those
// fixes stays below stopVerticalM. It lasts while the fixes stay within
// stopDisplacement of the stop's fixed centre (and the trailing altitude
// trend stays below stopVerticalM). Everything else is movement.
const (
	stopWindow       = 60 * time.Second
	stopDisplacement = 15.0 // metres; 0.25 m/s over stopWindow
	// stopVerticalM: 0.05 m/s over stopWindow, measured as the altitude
	// trend (least-squares slope × span) of the window. Barometric noise
	// and weather drift at rest stay well below it; steep slow climbing and
	// descending, whose horizontal speed can fall under the horizontal
	// threshold, exceed it.
	stopVerticalM = 3.0
)

// Displacement gate inside a stop. The reported accuracy of a fix is
// roughly the one-sigma radius of its horizontal error. Two fixes of a
// receiver standing still therefore lie within about twice that distance
// of each other in most cases, while walking around at the stop moves
// further. Very small reported accuracies understate the slow wander of a
// standing receiver, hence the floor; without a reported accuracy the gate
// assumes the noiseRadiusDefaultM of a typical receiver.
const (
	stopGateAccuracyFactor = 2.0
	stopGateMinM           = 3.0
	stopGateDefaultM       = stopGateAccuracyFactor * noiseRadiusDefaultM
)

// Noise radius of a fix: the base tolerance of the excursion test.
const (
	noiseRadiusMinM     = 3.0 // floor applied to a reported accuracy
	noiseRadiusDefaultM = 5.0 // without a reported accuracy
)

// Lower bound.
const (
	lowerBoundSimplifyM = 50.0
)

// Per-point grade.
const (
	gradeMinWindowM = 20.0
	gradeClampPct   = 100.0
)

// GPS quality.
const (
	// coverageFixRadius: a second of the activity window counts as covered
	// when a valid fix lies within this distance in time.
	coverageFixRadius = 10 * time.Second

	goodMinCoverage     = 0.90
	goodMaxGap          = 10 * time.Minute
	goodMaxRejectedRate = 0.02

	// A track is poor below poorMinCoverage or at/above poorMaxRejectedRate.
	poorMinCoverage     = 0.50
	poorMaxRejectedRate = 0.10

	// stationaryHeavyShare: share of the covered window inside stop windows
	// at which the stationary_heavy reason is reported (informational).
	stationaryHeavyShare = 0.50
)

// GPS that misses movement (gpsMissesMovement). The GPS derivation counts
// nothing inside timer pauses and GPS stops. When the device distance
// counter advances there by at least max(gpsMissMinM, gpsMissShare × its
// total), or, without a counter, the device speed exceeds
// deviceSpeedMovingMS there for at least max(gpsMissMinTime, gpsMissShare
// × its moving time), the GPS did not record the movement (a stationary
// receiver indoors, timer events that do not stop the device) and the
// recording quality is poor. A single counter step above gpsMissMaxStepM is
// a counter jump, not movement.
const (
	gpsMissMinM     = 500.0
	gpsMissShare    = 0.25
	gpsMissMinTime  = 10 * time.Minute
	gpsMissMaxStepM = 2000.0
)

// Altitude quality.
const (
	// altitudeStepMinM and altitudeStepWindow: an altitude change larger
	// than altitudeStepMinM within altitudeStepWindow is a step unless the
	// horizontal (raw) displacement over the same samples is at least as
	// large, i.e. the implied grade stays within 100 %.
	altitudeStepMinM   = 30.0
	altitudeStepWindow = 2 * time.Second

	// Start drift: the altitude trend over the first startDriftWindow is
	// compared with the trends of the following startDriftWindow blocks.
	// The trend of a stretch is its least-squares slope times
	// startDriftWindow. Drift is reported when the start trend is at least
	// startDriftMinM and more than startDriftFactor times the median
	// absolute trend of the later blocks (floored at startDriftRestFloorM).
	// Blocks shorter than startDriftMinBlock are ignored; without a later
	// block the test is skipped.
	startDriftWindow     = 5 * time.Minute
	startDriftMinM       = 10.0
	startDriftFactor     = 3.0
	startDriftRestFloorM = 1.0
	startDriftMinBlock   = time.Minute

	// Interleaved altitude: two altitudes stored under one timestamp for
	// the same place (positions at most altitudeConflictMaxSepM apart, or
	// both without a position) that are more than altitudeConflictMinM
	// apart come from two different altitude series. Records several times
	// per second during fast movement also share a whole-second timestamp,
	// but they lie apart along the track: an altitude change of more than
	// 1 m over at most 1 m horizontally is a grade above 100 %, the same
	// bound the step test treats as not matched by movement. When at least
	// altitudeConflictShare of the altitude samples share their timestamp
	// with such a different altitude, the stored altitude has no defined
	// gain and its tier is poor. Recordings with an interleaved series have
	// that share on a large part of their samples; isolated conflicts stay
	// far below it.
	altitudeConflictMinM    = 1.0
	altitudeConflictMaxSepM = 1.0
	altitudeConflictShare   = 0.01
)

// Loose elevation convention (upper edge of the elevation band).
const (
	// looseDeadbandM is the finest altitude change the stored altitude is
	// taken to resolve as terrain: about the barometric resolution of
	// 0.1 hPa (≈ 0.8 m near sea level). Smaller increments are sensor noise
	// and the 0.2 m storage quantisation, whose count grows with the number
	// of samples rather than with the terrain.
	looseDeadbandM = 1.0

	// altitudeSpanLowQ and altitudeSpanHighQ bound the robust altitude
	// span (ElevationResult.SpanM): single spikes and a short start drift
	// do not move it.
	altitudeSpanLowQ  = 0.02
	altitudeSpanHighQ = 0.98
	// siblingAltitudeSpanShare is the share of the own altitude span a
	// sibling's span must reach to be group evidence about the elevation
	// (sameTerrain). The same terrain at the same time gives a span ratio
	// near 1; an altitude record that stays almost flat gives one far below
	// 0.5.
	siblingAltitudeSpanShare = 0.5
)

// Moving time (recording).
const (
	// deviceSpeedMovingMS: without GPS, a second is moving when the device
	// speed exceeds this value.
	deviceSpeedMovingMS = 0.3
)

// Candidates.
const (
	// minGPSCandidateM: a cleaned GPS distance below this value is no
	// candidate (a receiver that never moved).
	minGPSCandidateM = 1.0
)

// Eligibility.
const (
	// minGPSCoverage: below this share of the active window covered by
	// fixes the activity counts as "no GPS".
	minGPSCoverage = 0.20
)

// Hard rules.
const (
	// H-dist-lower-bound: file < LB − max(lbRel × LB, lbAbsM).
	lbRel  = 0.03
	lbAbsM = 300.0
	// H-dist-frozen: frozen displacement ≥ max(frozenAbsM, frozenRel × gps).
	frozenAbsM = 300.0
	frozenRel  = 0.05
	// H-elev-gain / H-elev-loss: file < the gain (loss) bound
	// (ElevationResult.GainBoundM). elevMarginM is the counting margin per
	// run: a device that counts with a deadband or its own smoothing can
	// miss up to that much of every climb.
	elevMarginM = 10.0
	// elevDriftMPerH: weather drift of barometric altitude. A pressure
	// change of 1 hPa per hour, the rapid end of synoptic pressure
	// tendencies, is about 8 m per hour near sea level and 10 m per hour at
	// 1 500 m. A climb is provable only beyond what this drift adds over
	// its duration.
	elevDriftMPerH = 10.0
	// elevTransientWindow: the bounds are taken on the altitude averaged
	// over this span (centred). Pressure transients that are not altitude
	// (gusts, airflow and ventilation, the sensor settling after a change
	// of temperature or enclosure) last seconds to about a minute; the
	// distance smoothing alone keeps them at speed, where its 105 m window
	// spans only seconds.
	elevTransientWindow = time.Minute
	// H-moving: file > elapsed + movingElapsedTolS (rounding of whole
	// seconds), or file < recording × movingMinRatio.
	movingElapsedTolS = 1.0
	movingMinRatio    = 0.5
)

// Soft rules: |file − candidate| > rel × candidate and > abs.
const (
	softDistRel  = 0.08
	softDistAbsM = 300.0
	// Elevation: the margin outside the band [recording, loose] (see
	// elevSoftDiffers), measured from the nearer band edge.
	softElevRel    = 0.15
	softElevAbsM   = 50.0
	softMovingRel  = 0.20
	softMovingAbsS = 600.0
)

// Recording-group siblings: a sibling is independent evidence when its
// device differs, or when at least siblingDiffShare of the timestamps
// (symmetric difference over union) or of the point count differ; and its
// activity window differs from this one by less than siblingDiffShare of
// their union (SameSpan).
const (
	siblingDiffShare = 0.10
)

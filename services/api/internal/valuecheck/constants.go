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

// Cleaned GPS distance, step 2: endpoint outliers.
const (
	// endpointTestPoints: the first and last endpointTestPoints accepted
	// points of a piece are each tested against the next endpointTestPoints.
	endpointTestPoints = 5
	// endpointMinVotes: a tested point is rejected when its implied speed to
	// at least this many reference points exceeds the spike threshold.
	endpointMinVotes = 3
)

// Cleaned GPS distance, step 3: stop gating.
const (
	stopWindow       = 60 * time.Second
	stopDisplacement = 15.0 // metres
)

// Cleaned GPS distance, step 4: hysteresis noise radius.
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
)

// Moving time (recording).
const (
	// movingWindow is the width of the centred window over which
	// displacement is measured for one second.
	movingWindow = 30 * time.Second
	// movingHorizontalM and movingVerticalM: a second is moving when the
	// cleaned horizontal displacement or the barometric vertical
	// displacement over movingWindow reaches these values.
	movingHorizontalM = 15.0
	movingVerticalM   = 3.0
	// deviceSpeedMovingMS: without GPS, a second is moving when the device
	// speed exceeds this value.
	deviceSpeedMovingMS = 0.3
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
	// H-elev-gain / H-elev-loss: file < max rise (drop) − elevMarginM.
	elevMarginM = 10.0
	// H-moving: file > elapsed + movingElapsedTolS (rounding of whole
	// seconds), or file < recording × movingMinRatio.
	movingElapsedTolS = 1.0
	movingMinRatio    = 0.5
)

// Soft rules: |file − candidate| > rel × candidate and > abs.
const (
	softDistRel    = 0.08
	softDistAbsM   = 300.0
	softElevRel    = 0.15
	softElevAbsM   = 50.0
	softMovingRel  = 0.20
	softMovingAbsS = 600.0
)

// Recording-group siblings: a sibling is independent evidence when its
// device differs, or when at least siblingDiffShare of the timestamps
// (symmetric difference over union) or of the point count differ.
const (
	siblingDiffShare = 0.10
)

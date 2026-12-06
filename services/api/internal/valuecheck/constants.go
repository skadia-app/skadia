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

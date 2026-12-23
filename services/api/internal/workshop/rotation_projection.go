package workshop

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

type RotationPartEvidence struct {
	Number       int64
	Openings     map[Metric]Opening
	LifetimeGaps map[Metric]bool
}

type RotationSpanEvidence struct {
	Confirmed    map[Metric]float64
	Gaps         map[Metric]bool
	StartUnknown bool // The span starts at the earliest evidence, after the physical installation.
}

// RotationInput is one effective account snapshot. SpanEvidence is called
// with the full effective span so confirmations stay bound to the exact
// installation interval. Measurements holds the readings at AsOf; a warning
// of any series of a part counts.
type RotationInput struct {
	AsOf         time.Time
	Groups       []RotationGroup
	Timeline     Timeline
	Lifecycle    Lifecycle
	Usage        UsageIndex
	Registry     catalog.Registry
	Definitions  map[Target]AssemblyDefinition
	Parts        map[string]RotationPartEvidence
	SpanEvidence func(Span) RotationSpanEvidence
	Measurements []MeasurementStatus
}

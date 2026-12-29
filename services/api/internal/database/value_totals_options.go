package database

import (
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// DEMStreamState tells ApplyActivityTotalsTx what the caller's stream
// rewrite did to the altitude of an activity whose elevation decision is
// dem.
type DEMStreamState int

const (
	// DEMStreamUnchanged: the altitude was not rewritten by the caller; the
	// stored state applies (DEM altitude unless the last rewrite could not
	// re-apply it).
	DEMStreamUnchanged DEMStreamState = iota
	// DEMStreamApplied: the rewrite re-applied the elevation model.
	DEMStreamApplied
	// DEMStreamUncorrected: the rewrite stored the recorded altitude and
	// the elevation model corrected no point; the dem decision falls back
	// to the file value (reason dem_unavailable).
	DEMStreamUncorrected
	// DEMStreamRestored: the caller stored the recorded altitude in this
	// transaction (the switch-back from dem); the altitude is not DEM
	// altitude, whatever the stored decision says.
	DEMStreamRestored
)

// TotalsOptions control one ApplyActivityTotals call.
type TotalsOptions struct {
	// Recording identifies a recheck that this totals pass fulfills.
	Recording RecordingWrite
	// File carries new file values; nil re-evaluates the stored ones.
	File *FileTotals
	// ReplacedFile: File comes from a different file (re-import); auto and
	// device_rule decisions are dropped before the re-evaluation.
	ReplacedFile bool
	// FillMissingOnly: File only fills file values that are not stored.
	FillMissingOnly bool
	// SkipCheck: store file values and keep decisions without running the
	// check (a later call re-evaluates, e.g. after the streams are
	// replaced).
	SkipCheck bool
	// UserDecision sets or clears the user's decision for one metric.
	UserDecision *UserDecision
	// DEMStream reports a stream rewrite of the caller in the same
	// transaction; it matters only while the elevation decision is dem or
	// the call sets it, and needs the check (not SkipCheck). A user
	// decision dem requires DEMStreamApplied (the elevation model rewrite
	// ran in this transaction) or DEMStreamUncorrected (the stored altitude
	// is the recorded one: the decision is stored with the dem_unavailable
	// fallback).
	DEMStream DEMStreamState
	// AltitudeRewritten: the caller rewrote the stored altitude in this
	// transaction. The effective stream changed even when no governed
	// column did, so the call reports an effective change and enqueues the
	// stream-only recompute (unless DerivedFollows).
	AltitudeRewritten bool
	// Bulk marks a call from a batch run over many activities; it is
	// carried into TotalsChange.Bulk.
	Bulk bool
	// ExistingOnly re-evaluates only an activity that already has decision
	// rows: without rows the call does nothing (zero TotalsChange, nil
	// error), so the file values and their origins are never established
	// from the effective columns. Callers use it after a change of a check
	// input (stream rewrite, lift detection); it cannot carry File.
	ExistingOnly bool
	// DerivedFollows: the caller recomputes every result derived from the
	// effective stream itself right after the call (the importer's
	// post-processing), so an effective change does not enqueue the
	// stream-only recompute.
	DerivedFollows bool
}

// TotalsChange reports what ApplyActivityTotals changed; pass it to
// AfterTotalsChange after the transaction commits.
type TotalsChange struct {
	ActivityID, UserID, ParentID string
	// EffectiveChanged reports a changed recording window or governed value, or that the
	// caller rewrote the stored altitude (TotalsOptions.AltitudeRewritten).
	EffectiveChanged bool
	// Metrics lists the metrics whose governed columns changed (for
	// elevation including the elevation_source mirror).
	Metrics []valuecheck.Metric
	// Bulk: the change comes from a batch run (TotalsOptions.Bulk).
	// Follow-up steps of AfterTotalsChange must not send push or e-mail
	// notifications for it (gear reminders show up in the gear view
	// only). No step on that path sends such notifications today; a step
	// that starts to must honour the flag.
	Bulk bool
	// Decisions counts, per metric, the decisions set or removed and the
	// hints shown by this call compared with the stored rows (nil for a
	// multisport parent).
	Decisions map[valuecheck.Metric]ValueCheckMetricCounts
	// RecomputeQueued: the effective change enqueued the stream-only
	// recompute of the activity's derived results in the same transaction
	// (activity_derived_recompute_queue).
	RecomputeQueued bool
	// GroupInputChanged: what the other members of the activity's
	// recording groups read of it as a sibling changed (elevation file
	// values and their origin, whether the stored altitude is elevation
	// model altitude; see loadValueCheckSiblingKeys). AfterTotalsChange
	// queues their re-check.
	GroupInputChanged bool
}

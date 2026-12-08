package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Value source transitions: a request that changes the effective source of
// a metric and needs background work (a stream rewrite or a re-parse) is a
// row of activity_value_transitions, written in the request's transaction.
// The user's value_transition lease job drains the pending rows in any API
// process; a crash leaves the rows for the job that takes the lease over
// (or for the runner's sweep).

// valueTransitionBatch is the number of pending rows a job claims at once.
const valueTransitionBatch = 10

// valueTransitionCodeUnsupported is the failed_code of a transition
// without a worker target.
const valueTransitionCodeUnsupported = "unsupported"

// transitionKey selects the worker target of a transition; target ""
// clears the metric's decision.
type transitionKey struct {
	metric valuecheck.Metric
	target valuecheck.Source
}

// valueTransitionTarget carries out one claimed transition. Every write
// re-checks the transition under the activity's stream lock
// (database.LockValueTransitionTx or database.ApplyQueuedValueDecision)
// and reports database.ErrValueTransitionSuperseded as Superseded. ctx
// ends when the job's lease is lost.
type valueTransitionTarget func(ctx context.Context, h *Handler, item database.ValueTransition) database.TransitionResult

// valueTransitionTargets maps the transitions to their worker targets.
var valueTransitionTargets = map[transitionKey]valueTransitionTarget{
	{metric: valuecheck.MetricElevation, target: valuecheck.SourceDEM}:       runDEMApplyTransition,
	{metric: valuecheck.MetricElevation, target: valuecheck.SourceFile}:      runElevationSwitchBack,
	{metric: valuecheck.MetricElevation, target: valuecheck.SourceRecording}: runElevationSwitchBack,
	{metric: valuecheck.MetricElevation, target: ""}:                         runElevationSwitchBack,

	{metric: valuecheck.MetricDistance, target: valuecheck.SourceGPS}:  runDistanceGPSTransition,
	{metric: valuecheck.MetricDistance, target: valuecheck.SourceFile}: runDistanceFileTransition,
	{metric: valuecheck.MetricDistance, target: ""}:                    runDistanceFileTransition,
}

// failed_code values of the elevation model transition.
const (
	valueTransitionCodeCapability  = "capability_unavailable"
	valueTransitionCodeNoGPS       = "no_gps"
	valueTransitionCodeCoverage    = "coverage_partial"
	valueTransitionCodeDEMRejected = "dem_rejected"
	valueTransitionCodeSourceGone  = "source_unavailable"
	valueTransitionCodeNotApplies  = "not_applicable"
	valueTransitionCodeNoOriginal  = "no_original_file"
	valueTransitionCodeParseFailed = "parse_failed"
)

// startValueTransitionJob starts the user's value_transition job after a
// transition was committed and wakes the lease runner; a running job drains
// the new row (it re-checks the queue when it completes). It returns the
// started or running job's id.
func (h *Handler) startValueTransitionJob(ctx context.Context, userID string) (string, error) {
	// A running job that completes between the insert and the lookup
	// returns no id; the second attempt then starts the next job.
	for range 2 {
		jobID, started, err := h.DB.InsertValueTransitionJob(ctx, userID)
		if err != nil {
			return "", err
		}
		if started {
			h.wakeLeaseJobs()
		}
		if jobID != "" {
			return jobID, nil
		}
	}
	return "", nil
}

// runDEMApplyTransition makes the elevation model the effective elevation
// source (database.ApplyDEMElevation under the transition's row lock). The
// capability dem_correction must be available; a stored altitude that is
// already elevation model altitude completes the transition without a
// rewrite. A failure the same stored stream and tiles would repeat is
// permanent and stores its facts (streams_rev, tile fingerprint, coverage).
func runDEMApplyTransition(ctx context.Context, h *Handler, item database.ValueTransition) database.TransitionResult {
	if reason := h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyDEMCorrection); reason != "" {
		return database.TransitionResult{
			FailedCode: valueTransitionCodeCapability,
			Err:        fmt.Errorf("elevation model not available: %s", reason),
			Permanent:  true,
		}
	}
	facts, err := database.GetDEMAvailabilityFacts(ctx, h.DB.Pool, item.ActivityID)
	if errors.Is(err, database.ErrActivityNotFound) {
		// Deleted meanwhile: its transition rows are gone with it.
		return database.TransitionResult{}
	}
	if err != nil {
		return database.TransitionResult{Err: err}
	}
	if facts.Applied {
		return database.TransitionResult{}
	}
	if !facts.HasOriginal {
		// The recorded altitude could not be restored after the rewrite
		// (requests are refused up front; this covers a file removed since).
		return demNoOriginalResult(ctx, h, facts.StreamsRev)
	}
	_, ch, err := h.DB.ApplyDEMElevation(ctx, item.ActivityID, func(tx pgx.Tx) error {
		return database.LockValueTransitionTx(ctx, tx, item)
	})
	var refused *database.DEMApplyError
	switch {
	case err == nil:
	case ch.ActivityID != "":
		// Committed; only a follow-up step (AfterTotalsChange) failed.
		slog.Error("value_transition: follow-up after the elevation model failed", "activity_id", item.ActivityID, "error", err)
	case errors.Is(err, database.ErrValueTransitionSuperseded):
		return database.TransitionResult{Err: err, Superseded: true}
	case errors.Is(err, database.ErrActivityNotFound):
		// Deleted meanwhile: its transition rows are gone with it.
		return database.TransitionResult{}
	case errors.As(err, &refused):
		res := database.TransitionResult{Err: err, Permanent: true, StreamsRev: &refused.StreamsRev, DEMTiles: refused.DEMTiles}
		switch {
		case errors.Is(err, database.ErrDEMCoverageIncomplete):
			res.FailedCode = valueTransitionCodeCoverage
			pct := refused.Stats.CoveragePct()
			res.CoveragePct = &pct
		case errors.Is(err, database.ErrDEMNothingCorrected):
			res.FailedCode = valueTransitionCodeDEMRejected
		default:
			res.FailedCode = valueTransitionCodeNoGPS
		}
		return res
	case errors.Is(err, database.ErrValueSourceUnavailable):
		return database.TransitionResult{FailedCode: valueTransitionCodeSourceGone, Err: err, Permanent: true}
	case errors.Is(err, database.ErrValueCheckNotApplicable):
		return database.TransitionResult{FailedCode: valueTransitionCodeNotApplies, Err: err, Permanent: true}
	default:
		return database.TransitionResult{Err: err}
	}
	h.refreshActivityMetaCompanion(ctx, item.UserID, item.ActivityID)
	return database.TransitionResult{}
}

// demNoOriginalResult is the permanent no_original_file failure of a dem
// transition with the facts it was measured on, so the elevation model's
// availability reports it while they are current.
func demNoOriginalResult(ctx context.Context, h *Handler, streamsRev int64) database.TransitionResult {
	tiles, err := database.DEMTileFingerprint(ctx, h.DB.Pool)
	if err != nil {
		return database.TransitionResult{Err: err}
	}
	return database.TransitionResult{
		FailedCode: valueTransitionCodeNoOriginal,
		Err:        errors.New("no original file with stream points is stored"),
		Permanent:  true,
		StreamsRev: &streamsRev,
		DEMTiles:   tiles,
	}
}

// queuedDecisionResult maps the outcome of ApplyQueuedValueDecision to the
// transition's result: a refused decision is permanent, a deleted activity
// has nothing left to do.
func queuedDecisionResult(err error) database.TransitionResult {
	switch {
	case errors.Is(err, database.ErrValueTransitionSuperseded):
		return database.TransitionResult{Err: err, Superseded: true}
	case errors.Is(err, database.ErrActivityNotFound):
		return database.TransitionResult{}
	case errors.Is(err, database.ErrValueSourceUnavailable):
		return database.TransitionResult{FailedCode: valueTransitionCodeSourceGone, Err: err, Permanent: true}
	case errors.Is(err, database.ErrValueCheckNotApplicable):
		return database.TransitionResult{FailedCode: valueTransitionCodeNotApplies, Err: err, Permanent: true}
	}
	return database.TransitionResult{Err: err}
}

// applyQueuedDistanceDecision applies the transition's decision under the
// stream lock and the transition's row lock and refreshes the .meta
// companion.
func applyQueuedDistanceDecision(ctx context.Context, h *Handler, item database.ValueTransition) database.TransitionResult {
	ch, err := h.DB.ApplyQueuedValueDecision(ctx, item, database.TotalsOptions{})
	if err != nil && ch.ActivityID == "" {
		return queuedDecisionResult(err)
	}
	if err != nil {
		// Committed; only a follow-up step (AfterTotalsChange) failed.
		slog.Error("value_transition: follow-up after the distance decision failed", "activity_id", item.ActivityID, "error", err)
	}
	h.refreshActivityMetaCompanion(ctx, item.UserID, item.ActivityID)
	return database.TransitionResult{}
}

// runDistanceGPSTransition makes the cleaned GPS distance the effective
// distance (user decision gps).
func runDistanceGPSTransition(ctx context.Context, h *Handler, item database.ValueTransition) database.TransitionResult {
	return applyQueuedDistanceDecision(ctx, h, item)
}

// runDistanceFileTransition makes the imported file distance (target file)
// or the policy (target "") the effective distance. While the stored file
// distance is unknown it first re-parses the original (streams and metrics,
// which records the file distance and never changes a decision); a
// transition superseded meanwhile skips that work. A missing original fails
// permanently with no_original_file, an unparsable one with parse_failed.
func runDistanceFileTransition(ctx context.Context, h *Handler, item database.ValueTransition) database.TransitionResult {
	unknown, err := h.DB.ValueFileUnknown(ctx, item.ActivityID, valuecheck.MetricDistance)
	if err != nil {
		return database.TransitionResult{Err: err}
	}
	if unknown {
		if err := h.DB.ValueTransitionCurrent(ctx, item); err != nil {
			return database.TransitionResult{Err: err, Superseded: errors.Is(err, database.ErrValueTransitionSuperseded)}
		}
		scope := map[string]bool{"streams": true, "metrics": true}
		if err := h.reprocessActivity(ctx, item.ActivityID, item.UserID, scope, 0, false, nil); err != nil {
			switch {
			case errors.Is(err, errReprocessParse):
				return database.TransitionResult{FailedCode: valueTransitionCodeParseFailed, Err: err, Permanent: true}
			case classifyOriginalFileError(err).permanent:
				return database.TransitionResult{FailedCode: valueTransitionCodeNoOriginal, Err: err, Permanent: true}
			}
			return database.TransitionResult{Err: err}
		}
	}
	return applyQueuedDistanceDecision(ctx, h, item)
}

// errOriginalReplaced: the activity's original file changed between
// loading it and locking the stream (a re-import); the switch-back retries
// with the new file.
var errOriginalReplaced = errors.New("the original file was replaced while it was read")

// errAltitudeStateChanged: the stored altitude became elevation model
// altitude after the switch-back checked it; the switch-back retries.
var errAltitudeStateChanged = errors.New("the stored altitude changed while the switch-back ran")

// switchBackOriginal is the parsed original a switch-back restores the
// recorded altitude from, with the file it was read from.
type switchBackOriginal struct {
	fileID string
	data   *model.ActivityData
}

// elevationSwitchBackDecision is the user decision of an elevation
// transition away from the elevation model: its target, or Clear for "".
func elevationSwitchBackDecision(target valuecheck.Source) database.UserDecision {
	if target == "" {
		return database.UserDecision{Metric: valuecheck.MetricElevation, Clear: true}
	}
	return database.UserDecision{Metric: valuecheck.MetricElevation, Source: target}
}

// runElevationSwitchBack makes file, recording or the policy ("") the
// elevation source of an activity. While the stored altitude is elevation
// model altitude it first loads and parses the original file and restores
// the recorded altitude (restoreRecordedAltitude); otherwise it applies the
// decision alone. A missing original or one without stream points fails
// permanently with no_original_file, an unparsable one with parse_failed,
// a decision the restored altitude cannot carry (recording without it)
// with source_unavailable; nothing is written then.
func runElevationSwitchBack(ctx context.Context, h *Handler, item database.ValueTransition) database.TransitionResult {
	dem, err := database.StoredAltitudeIsDEMTx(ctx, h.DB.Pool, item.ActivityID)
	if err != nil {
		return database.TransitionResult{Err: err}
	}
	var orig *switchBackOriginal
	if dem {
		var res *database.TransitionResult
		orig, res = h.loadSwitchBackOriginal(ctx, item.ActivityID)
		if res != nil {
			return *res
		}
	}
	restore, ch, err := h.restoreRecordedAltitude(ctx, item, elevationSwitchBackDecision(item.Target), orig)
	switch {
	case err == nil:
	case errors.Is(err, database.ErrValueTransitionSuperseded):
		return database.TransitionResult{Err: err, Superseded: true}
	case errors.Is(err, database.ErrActivityNotFound):
		// Deleted meanwhile: its transition rows are gone with it.
		return database.TransitionResult{}
	case errors.Is(err, database.ErrValueSourceUnavailable):
		return database.TransitionResult{FailedCode: valueTransitionCodeSourceGone, Err: err, Permanent: true}
	case errors.Is(err, database.ErrValueCheckNotApplicable):
		return database.TransitionResult{FailedCode: valueTransitionCodeNotApplies, Err: err, Permanent: true}
	case errors.Is(err, database.ErrEmptyStreamReplacement):
		// The original parses to no stream points while rows are stored.
		return database.TransitionResult{FailedCode: valueTransitionCodeParseFailed, Err: err, Permanent: true}
	default:
		return database.TransitionResult{Err: err}
	}
	if err := h.DB.AfterTotalsChange(ctx, ch); err != nil {
		// Committed; only a follow-up step failed.
		slog.Error("value_transition: follow-up after the elevation switch-back failed", "activity_id", item.ActivityID, "error", err)
	}
	if restore != nil {
		slog.Info("value_transition: recorded altitude restored", "activity_id", item.ActivityID,
			"reparsed", restore.Reparsed, "unmatched_rows", restore.UnmatchedRows)
		if restore.Reparsed {
			h.rebuildSwitchBackHeatmap(ctx, item, orig.data)
		}
	}
	h.refreshActivityMetaCompanion(ctx, item.UserID, item.ActivityID)
	return database.TransitionResult{AltitudeRestore: restore}
}

// loadSwitchBackOriginal loads and parses the activity's original file. A
// failure returns the transition's result: no_original_file (no file, a
// missing object, a multisport parent, a format without stream points) and
// parse_failed are permanent, other storage errors transient.
func (h *Handler) loadSwitchBackOriginal(ctx context.Context, activityID string) (*switchBackOriginal, *database.TransitionResult) {
	info, raw, err := h.loadOriginalActivityFile(ctx, activityID)
	if err != nil {
		if classifyOriginalFileError(err).permanent {
			return nil, &database.TransitionResult{FailedCode: valueTransitionCodeNoOriginal, Err: err, Permanent: true}
		}
		return nil, &database.TransitionResult{Err: err}
	}
	data, err := parseOriginalStreams(info, raw)
	switch {
	case errors.Is(err, errOriginalWithoutStreams):
		return nil, &database.TransitionResult{FailedCode: valueTransitionCodeNoOriginal, Err: err, Permanent: true}
	case err != nil:
		return nil, &database.TransitionResult{FailedCode: valueTransitionCodeParseFailed, Err: fmt.Errorf("parse %s: %w", info.FileFormat, err), Permanent: true}
	}
	return &switchBackOriginal{fileID: info.FileID, data: data}, nil
}

// restoreRecordedAltitude applies the elevation decision ud of a claimed
// transition in one transaction under the activity's stream lock, after
// the transition's row lock (database.LockValueTransitionTx). When the
// stored altitude is elevation model altitude it first restores the
// recorded altitude from orig, which must still be the activity's file
// (else errOriginalReplaced, a retry reads the new one): the stored rows
// keep every column but the altitude (restoreAltitudeFromParsed); when more
// than altitudeRestoreMaxUnmatchedPct of the rows find no parsed point, the
// streams and the track are replaced by the parsed ones instead. The window
// and the metrics stay. An elevation file value the user's edit derived from
// the window (file_origin edited) is derived again from the restored
// altitude; a file value carried over without its origin (file_origin NULL)
// takes the parsed file's. The decision is applied with the restored
// altitude (database.DEMStreamRestored); when the check refuses it, the
// whole transaction rolls back. It returns how the altitude was restored
// (nil when the stored altitude was not elevation model altitude) and the
// committed change for AfterTotalsChange.
func (h *Handler) restoreRecordedAltitude(ctx context.Context, item database.ValueTransition, ud database.UserDecision, orig *switchBackOriginal) (*database.AltitudeRestore, database.TotalsChange, error) {
	var restore *database.AltitudeRestore
	var ch database.TotalsChange
	err := h.DB.WithActivityStreamsLock(ctx, item.ActivityID, func(tx pgx.Tx) error {
		restore, ch = nil, database.TotalsChange{}
		if err := database.LockValueTransitionTx(ctx, tx, item); err != nil {
			return err
		}
		dem, err := database.StoredAltitudeIsDEMTx(ctx, tx, item.ActivityID)
		if err != nil {
			return err
		}
		if !dem {
			ch, err = h.DB.ApplyActivityTotalsTx(ctx, tx, item.ActivityID, database.TotalsOptions{UserDecision: &ud})
			return err
		}
		if orig == nil {
			return errAltitudeStateChanged
		}
		var fileID *string
		var startedAt time.Time
		var endedAt *time.Time
		if err := tx.QueryRow(ctx, `SELECT file_id::text, started_at, ended_at FROM activities WHERE id = $1`,
			item.ActivityID).Scan(&fileID, &startedAt, &endedAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return database.ErrActivityNotFound
			}
			return fmt.Errorf("load activity: %w", err)
		}
		if fileID == nil || *fileID != orig.fileID {
			return errOriginalReplaced
		}
		stored, err := h.DB.GetStreamPointsTx(ctx, tx, item.ActivityID)
		if err != nil {
			return err
		}
		r := restoreAltitudeFromParsed(stored, orig.data.Streams)
		restore = &database.AltitudeRestore{UnmatchedRows: r.Unmatched}
		points := r.Points
		if r.exact() {
			if err := h.DB.ReplaceStreamsTx(ctx, tx, item.ActivityID, points); err != nil {
				return fmt.Errorf("restore altitude: %w", err)
			}
		} else {
			restore.Reparsed = true
			points = orig.data.Streams
			if err := h.replaceStreamsAndTrackTx(ctx, tx, item.ActivityID, item.UserID, orig.data); err != nil {
				return err
			}
		}
		opt := database.TotalsOptions{
			UserDecision:      &ud,
			DEMStream:         database.DEMStreamRestored,
			AltitudeRewritten: true,
		}
		file, err := switchBackElevationFile(ctx, tx, item.ActivityID, points, startedAt, endedAt, orig.data)
		if err != nil {
			return err
		}
		opt.File = file
		ch, err = h.DB.ApplyActivityTotalsTx(ctx, tx, item.ActivityID, opt)
		return err
	})
	if err != nil {
		return nil, database.TotalsChange{}, err
	}
	return restore, ch, nil
}

// switchBackElevationFile returns the elevation file value a switch-back
// stores with the restored altitude, nil to keep the stored one: for a
// window edit (file_origin edited) the gain and loss of the window's
// restored points (absent when the window has no altitude), for a value
// carried over without its origin (file_origin NULL) the parsed file's.
func switchBackElevationFile(ctx context.Context, tx pgx.Tx, activityID string, points []model.StreamPoint, startedAt time.Time, endedAt *time.Time, data *model.ActivityData) (*database.FileTotals, error) {
	var origin *string
	err := tx.QueryRow(ctx, `
		SELECT file_origin FROM activity_value_decisions WHERE activity_id = $1 AND metric = $2`,
		activityID, string(valuecheck.MetricElevation)).Scan(&origin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read elevation file origin: %w", err)
	}
	only := []valuecheck.Metric{valuecheck.MetricElevation}
	switch {
	case origin == nil:
		parsed := database.FileTotalsFromData(data)
		return &database.FileTotals{
			ElevationGainM: parsed.ElevationGainM,
			ElevationLossM: parsed.ElevationLossM,
			Origins:        model.TotalsOrigins{Elevation: parsed.Origins.Elevation},
			Only:           only,
		}, nil
	case model.TotalsOrigin(*origin) == model.OriginEdited:
		window := editor.Window{From: &startedAt, To: endedAt}.Filter(points)
		gain, loss, _ := windowElevationTotals(window)
		return &database.FileTotals{
			ElevationGainM: gain,
			ElevationLossM: loss,
			Origins:        model.TotalsOrigins{Elevation: model.OriginEdited},
			Only:           only,
		}, nil
	}
	return nil, nil
}

// rebuildSwitchBackHeatmap rebuilds the heatmap rows after a switch-back
// replaced the track, with the activity's stored sport.
func (h *Handler) rebuildSwitchBackHeatmap(ctx context.Context, item database.ValueTransition, data *model.ActivityData) {
	var sport, subType string
	if err := h.DB.Pool.QueryRow(ctx, `SELECT COALESCE(sport_type, ''), COALESCE(sub_type, '') FROM activities WHERE id = $1`,
		item.ActivityID).Scan(&sport, &subType); err != nil {
		slog.Error("value_transition: load sport for the heatmap failed", "activity_id", item.ActivityID, "error", err)
		return
	}
	h.rebuildActivityHeatmap(ctx, item.UserID, item.ActivityID, sport, subType, data)
}

// runValueTransition runs the item's target; an item without one fails
// permanently.
func (h *Handler) runValueTransition(ctx context.Context, item database.ValueTransition) database.TransitionResult {
	run, ok := valueTransitionTargets[transitionKey{metric: item.Metric, target: item.Target}]
	if !ok {
		return database.TransitionResult{
			FailedCode: valueTransitionCodeUnsupported,
			Err:        fmt.Errorf("no worker for %s transition to %q", item.Metric, item.Target),
			Permanent:  true,
		}
	}
	res := run(ctx, h, item)
	if errors.Is(res.Err, database.ErrValueTransitionSuperseded) {
		res.Superseded = true
	}
	return res
}

// valueTransitionCounts is the job's metadata under "value_transition".
type valueTransitionCounts struct {
	// Processed counts the finished rows (done, superseded or failed
	// attempts).
	Processed int64 `json:"processed"`
	// Failed counts the rows marked failed (no further attempt).
	Failed int64 `json:"failed"`
	// AltitudeRestored and AltitudeReparsed count the switch-backs from
	// the elevation model that restored the recorded altitude row by row
	// or replaced the streams with the parsed original;
	// AltitudeUnmatchedRows sums their stored rows without a parsed point.
	AltitudeRestored      int64 `json:"altitude_restored,omitempty"`
	AltitudeReparsed      int64 `json:"altitude_reparsed,omitempty"`
	AltitudeUnmatchedRows int64 `json:"altitude_unmatched_rows,omitempty"`
}

type valueTransitionMetadata struct {
	ValueTransition *valueTransitionCounts `json:"value_transition"`
}

func valueTransitionCountsFromMetadata(meta []byte) valueTransitionCounts {
	var m valueTransitionMetadata
	if len(meta) == 0 || json.Unmarshal(meta, &m) != nil || m.ValueTransition == nil {
		return valueTransitionCounts{}
	}
	return *m.ValueTransition
}

// valueTransitionLease holds the job's progress and renews its lease. The
// job loop and the heartbeat share it; mu serialises the renewals.
type valueTransitionLease struct {
	db       *database.DB
	job      *database.LeaseJob
	workerID string
	ttl      time.Duration

	mu       sync.Mutex
	cursor   string
	counts   valueTransitionCounts
	retries  *int
	lastSeen time.Time
}

func (l *valueTransitionLease) metadataLocked() []byte {
	c := l.counts
	b, _ := json.Marshal(valueTransitionMetadata{ValueTransition: &c})
	return b
}

// advance stores cursor and counts and renews the lease;
// database.ErrLeaseLost when another worker holds the job now.
func (l *valueTransitionLease) advance(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.db.AdvanceLeaseJobMetadata(ctx, l.job.ID, l.workerID, l.cursor, l.counts.Processed, l.metadataLocked(), l.ttl)
	if err == nil {
		*l.retries = 0
		l.lastSeen = time.Now()
	}
	return err
}

func (l *valueTransitionLease) record(activityID string, failed bool, restore *database.AltitudeRestore) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cursor = activityID
	l.counts.Processed++
	if failed {
		l.counts.Failed++
	}
	if restore != nil {
		if restore.Reparsed {
			l.counts.AltitudeReparsed++
		} else {
			l.counts.AltitudeRestored++
		}
		l.counts.AltitudeUnmatchedRows += int64(restore.UnmatchedRows)
	}
}

func (l *valueTransitionLease) snapshot() (valueTransitionCounts, []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts, l.metadataLocked()
}

// heartbeat renews the lease every third of its length while an item runs
// (one item, e.g. a long stream rewrite, may outlast the TTL); it cancels
// the run when the lease is lost.
func (l *valueTransitionLease) heartbeat(ctx context.Context, cancel context.CancelCauseFunc) {
	t := time.NewTicker(max(l.ttl/3, time.Second))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		l.mu.Lock()
		due := time.Since(l.lastSeen) >= l.ttl/3
		l.mu.Unlock()
		if !due {
			continue
		}
		if err := l.advance(ctx); err != nil {
			if errors.Is(err, database.ErrLeaseLost) {
				cancel(database.ErrLeaseLost)
				return
			}
			if ctx.Err() == nil {
				slog.Warn("value_transition job: lease renewal failed", "job_id", l.job.ID, "error", err)
			}
		}
	}
}

// runValueTransitionJob runs a claimed value_transition job: it drains the
// user's pending transitions in batches of valueTransitionBatch, runs each
// through its target and records the outcome (FinishValueTransition). A
// transition that fails transiently is retried by the next run, up to the
// queue's attempt limit; a permanent failure keeps the row as failed. The
// lease is checked before every item and renewed while one runs; once it
// is lost the item's context ends and the job stops, leaving the rows to
// the worker that took it over.
//
// It returns database.ErrLeaseLost when another worker took the job over,
// ctx.Err() when ctx ended (the caller releases the lease), and nil once
// the job is completed or failed, or released for a later retry after a
// transient database failure.
func (h *Handler) runValueTransitionJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	db := h.DB
	// A failed job leaves its rows pending; the sweep starts the next one.
	silentFail := database.CompleteJobOptions{SuppressSuccessNotification: true, SuppressFailureNotification: true}
	fail := func(msg string) error {
		slog.Error("value_transition job failed", "job_id", job.ID, "user_id", job.UserID, "error", msg)
		return db.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, database.LeaseJobCompletion{Failed: true, Error: msg, Notify: silentFail})
	}
	var params database.ValueTransitionJobParams
	if err := json.Unmarshal(job.Params, &params); err != nil {
		return fail("invalid params")
	}
	if params.UserID != "" && params.UserID != job.UserID {
		return fail("params user does not match the job user")
	}
	if _, err := uuid.Parse(job.UserID); err != nil {
		return fail("invalid user")
	}

	retries := database.LeaseJobRetries(job.Metadata)
	lease := &valueTransitionLease{
		db: db, job: job, workerID: workerID, ttl: ttl,
		cursor:   job.Cursor,
		counts:   valueTransitionCountsFromMetadata(job.Metadata),
		retries:  &retries,
		lastSeen: time.Now(),
	}

	runCtx, cancel := context.WithCancelCause(ctx)
	var hb sync.WaitGroup
	hb.Go(func() { lease.heartbeat(runCtx, cancel) })
	defer func() {
		cancel(nil)
		hb.Wait()
	}()

	stop := func() error {
		if errors.Is(context.Cause(runCtx), database.ErrLeaseLost) {
			return database.ErrLeaseLost
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return runCtx.Err()
	}
	onErr := func(err error) error {
		if runCtx.Err() != nil {
			return stop()
		}
		lease.mu.Lock()
		defer lease.mu.Unlock()
		return db.LeaseJobLoopError(ctx, job, workerID, &retries, err, silentFail)
	}

	// failedHere: rows that failed transiently in this run and stay
	// pending; the next run retries them.
	var failedHere []database.ValueTransitionKey
	for {
		if runCtx.Err() != nil {
			return stop()
		}
		items, err := db.ClaimValueTransitions(runCtx, job.UserID, valueTransitionBatch, failedHere)
		if err != nil {
			return onErr(err)
		}
		if len(items) == 0 {
			break
		}
		for _, it := range items {
			// Lease check before the item's writes.
			if err := lease.advance(runCtx); err != nil {
				return onErr(err)
			}
			res := h.runValueTransition(runCtx, it)
			if runCtx.Err() != nil {
				return stop()
			}
			if res.Err != nil && !res.Superseded {
				slog.Warn("value_transition job: transition failed",
					"job_id", job.ID, "user_id", job.UserID, "activity_id", it.ActivityID,
					"metric", it.Metric, "target", it.Target, "code", res.FailedCode,
					"permanent", res.Permanent, "attempt", it.Attempts+1, "error", res.Err)
			}
			markedFailed, err := db.FinishValueTransition(runCtx, it, res)
			if err != nil {
				return onErr(err)
			}
			if !res.Superseded && (res.Err != nil || res.FailedCode != "") && !markedFailed {
				failedHere = append(failedHere, it.Key())
			}
			lease.record(it.ActivityID, markedFailed, res.AltitudeRestore)
		}
		if err := lease.advance(runCtx); err != nil {
			return onErr(err)
		}
	}

	counts, meta := lease.snapshot()
	completion := database.LeaseJobCompletion{
		Metadata: meta,
		// Success is silent; a transition marked failed notifies.
		Notify: database.CompleteJobOptions{SuppressSuccessNotification: true},
	}
	if counts.Failed > 0 {
		completion.Failed = true
		completion.Error = fmt.Sprintf("%d value changes could not be applied", counts.Failed)
	}
	bg := context.WithoutCancel(ctx)
	if err := db.CompleteLeaseJob(bg, job.ID, workerID, completion); err != nil {
		return err
	}

	// A row requested after the last claim found this job still running and
	// inserted none: start the next job. Rows that failed transiently in
	// this run wait for the next tick; newer rows wake the runner.
	n, err := db.CountPendingValueTransitions(bg, job.UserID)
	if err != nil {
		slog.Warn("value_transition job: queue re-check failed; the sweep restores the job", "user_id", job.UserID, "error", err)
		return nil
	}
	if n == 0 {
		return nil
	}
	_, started, err := db.InsertValueTransitionJob(bg, job.UserID)
	if err != nil {
		slog.Warn("value_transition job: re-enqueue failed; the sweep restores the job", "user_id", job.UserID, "error", err)
		return nil
	}
	if started && n > int64(len(failedHere)) {
		h.wakeLeaseJobs()
	}
	return nil
}

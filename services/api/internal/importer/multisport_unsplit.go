package importer

import (
	"context"
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (m *multisportImport) processUnsplit(ctx context.Context) (*MultisportResult, error) {
	var err error
	if !m.resuming && m.meta.ConflictStrategy != StrategyReplaceAll {
		if m.missing {
			if err := m.storeOriginal(ctx); err != nil {
				return m.result, err
			}
		}
		if err := m.backfill(ctx); err != nil {
			return nil, err
		}
	}
	// Re-uploading a legacy merged recording must not change its shape
	// or apply an individual leg over the stored activity.
	gear := recordingGear(m.meta, m.sessions)
	if !m.resuming && m.meta.ConflictStrategy == StrategySkip {
		err := m.service.offerRecordedGear(ctx, m.userID, m.parent.ID, gear)
		m.result.Gear = gear.ImportGearOutcome
		return m.result, err
	}
	if !m.resuming && m.meta.ConflictStrategy != StrategyReplaceAll && m.parent.FileHash != nil && *m.parent.FileHash == m.fileHash {
		unlock, err := m.service.acquirePostProcessLocks(ctx, m.parent.ID)
		if err != nil {
			return nil, err
		}
		defer unlock()
		activity, err := m.service.finishMetadataImport(ctx, m.userID, &ActivityResult{ActivityID: m.parent.ID, Status: m.result.Status}, m.meta, gear)
		if err != nil {
			return nil, err
		}
		m.result.Status, m.result.Gear = activity.Status, gear.ImportGearOutcome
		return m.result, nil
	}
	merged, err := fitimport.ParseMultiSessionFITForReprocess(m.fileBytes, m.filename)
	if err != nil {
		return nil, fmt.Errorf("parse merged original: %w", err)
	}
	if len(merged) != 1 {
		return nil, fmt.Errorf("cannot replace a single recording with multiple sports")
	}
	merged[0].FileHash = m.fileHash
	merged[0].ImportGearIDs = gear.ImportGearIDs
	merged[0].ImportGearCandidates = gear.ImportGearCandidates
	merged[0].ImportGearUnavailable = gear.ImportGearUnavailable
	if !m.resuming && m.meta.ConflictStrategy == StrategyReplaceAll && isDifferentFile(m.parent, merged[0]) {
		if m.result.EditsKept, err = m.service.anyEdited(ctx, m.parent); err != nil {
			return nil, err
		}
	}
	if !m.resuming && m.meta.ConflictStrategy != StrategyReplaceAll || m.result.EditsKept {
		if m.result.EditsKept {
			if err := m.backfill(ctx); err != nil {
				return nil, err
			}
		}
		activity, err := m.service.enrichRecordingPart(ctx, m.userID, m.parent.ID, nil, merged[0], m.meta, false)
		if err != nil {
			return nil, fmt.Errorf("enrich merged recording: %w", err)
		}
		m.result.Gear = merged[0].ImportGearOutcome
		if activity.Status != "skipped" {
			m.result.Status = activity.Status
		}
		return m.result, nil
	}
	// Check ownership without backfilling before storage. A colliding
	// source ID must not divert a retry away from this recording.
	candidate := m.meta
	if _, err := candidate.excludeForeignIDs(ctx, m.service.DB, m.userID, m.parent.ID); err != nil {
		return nil, err
	}
	m.result.IDTaken = m.meta.StravaActivityID > 0 && candidate.StravaActivityID == 0
	candidate.recordingID = m.parent.ID
	if m.meta.RecordingDescription != "" {
		merged[0].Description = m.meta.RecordingDescription
	}
	if len(m.legIDs) == 0 && slices.ContainsFunc(m.sessions, func(leg *model.ActivityData) bool { return leg.IsCommute }) {
		merged[0].IsCommute = true
	}
	act, err := m.service.FinishActivity(ctx, m.userID, merged[0], m.fileBytes, m.format, m.filename, candidate)
	if err != nil {
		return m.result, err
	}
	if err := m.backfill(ctx); err != nil {
		return nil, err
	}
	m.result.RecordingStored, m.result.RecordingReplaced, m.result.Completed = act.RecordingStored, act.RecordingReplaced, act.Completed
	m.result.Status, m.result.Gear = act.Status, merged[0].ImportGearOutcome
	return m.result, nil
}

package importer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func (m *multisportImport) processSplit(ctx context.Context) (*MultisportResult, error) {
	if m.parent.FileHash == nil || *m.parent.FileHash == "" {
		return nil, fmt.Errorf("multisport recording lacks a session identity")
	}
	originalHash := *m.parent.FileHash
	different := originalHash != m.fileHash
	if m.resuming {
		// A replacement keeps the old identity until every leg is complete.
		// An identical file can finish that operation even on a skip retry.
		if different {
			m.meta.ConflictStrategy = StrategyReplaceAll
		}
		m.result.Status = "enriched"
		m.result.Completed = !different
	}
	if different && m.meta.ConflictStrategy == StrategySkip {
		return m.result, m.backfill(ctx)
	}

	existing, oldHashes, newHashes, err := m.prepareLegs(ctx, originalHash, different)
	if err != nil {
		return nil, err
	}

	replace := different && m.meta.ConflictStrategy == StrategyReplaceAll
	if replace && !m.resuming {
		// The legs share one original, so one edited leg keeps it for all.
		if m.result.EditsKept, err = m.service.anyEdited(ctx, slices.Collect(maps.Values(existing))...); err != nil {
			return nil, err
		}
		replace = !m.result.EditsKept
	}
	// A failed leg leaves the new original staged for a retry by owner and
	// content. Only a recording with all its legs can displace the old file.
	if replace || m.missing {
		if err := m.storeOriginal(ctx); err != nil {
			return m.result, err
		}
	}
	if replace && m.parent.FileID != nil && (m.service.ShadowFS == nil || m.fileID == "") {
		return m.result, &FinishError{Err: fmt.Errorf("cannot replace multisport recording without storing its original"), Storage: true}
	}
	if m.missing && m.parent.ImportPendingHash != nil && (m.fileID != "" || m.result.ParentCreated) {
		m.service.recordProfile(ctx, m.userID, m.sessions...)
	}
	if err := m.backfill(ctx); err != nil {
		return nil, err
	}
	if replace && !m.resuming {
		if err := m.service.DB.BeginMultisportReplacement(ctx, m.parent, m.fileHash, oldHashes); err != nil {
			return nil, fmt.Errorf("begin multisport replacement: %w", err)
		}
		m.parent.ImportPendingHash = &m.fileHash
	}
	// Never publish a mixture of old and new legs. A failed import keeps
	// totals unavailable until the recording is successfully aggregated.
	// The parent lock must not be held across the child locks.
	mayChange := m.result.ParentCreated || m.resuming || m.meta.ConflictStrategy != StrategySkip
	for _, hash := range oldHashes {
		if leg := existing[hash]; leg == nil && !m.skipsMissingLegs() || leg != nil && leg.ImportPendingHash != nil {
			mayChange = true
		}
	}
	if mayChange {
		if err := m.service.DB.SetRuleSourcesUnavailable(ctx, m.userID, m.parent.ID, true, "totals"); err != nil {
			return nil, err
		}
	}
	takenIDs, err := m.service.freeLegIDs(ctx, m.userID, m.parent.ID, m.meta.StravaActivityID, m.legs, oldHashes)
	if err != nil {
		return nil, err
	}
	notCommute := func(leg *model.ActivityData) bool { return !leg.IsCommute }
	if (m.result.ParentCreated || m.resuming && !different) && !slices.ContainsFunc(m.sessions, notCommute) {
		if err := m.service.DB.SetRecordingCommute(ctx, m.userID, m.parent.ID); err != nil {
			return nil, err
		}
	}
	if err := m.processLegs(ctx, existing, oldHashes, different, replace, takenIDs); err != nil {
		return nil, err
	}

	if replace {
		m.result.Status = "replaced"
		if m.fileID != "" && m.parent.FileID != nil {
			// Registered before the parent lock. Its deferred release runs first.
			defer m.service.archiveImport(ctx, m.userID, m.parent.ID, *m.parent.FileID, shadowfs.FileRecord{ID: m.fileID, Reused: true})
		}
		if err := m.service.DB.ReplaceMultisportOriginal(ctx, m.parent, m.fileHash, m.fileID, m.format, m.filename, oldHashes, newHashes); err != nil {
			return nil, fmt.Errorf("replace multisport original: %w", err)
		}
		m.result.RecordingStored = m.fileID != ""
		m.service.DB.ActivityImported()
		m.result.RecordingReplaced = !m.resuming
	}
	return m.finishRecording(ctx, mayChange)
}

func (m *multisportImport) prepareLegs(ctx context.Context, originalHash string, different bool) (map[string]*model.Activity, []string, []string, error) {
	existing := map[string]*model.Activity{}
	if !m.result.ParentCreated {
		children, err := m.service.DB.GetChildActivities(ctx, m.parent.ID)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("load multisport legs: %w", err)
		}
		for i := range children {
			if children[i].FileHash != nil {
				existing[*children[i].FileHash] = &children[i]
			}
		}
		if different && len(children) != len(m.sessions) {
			return nil, nil, nil, fmt.Errorf("changed multisport recording has a different number of legs")
		}
	}
	oldHashes, newHashes := make([]string, len(m.sessions)), make([]string, len(m.sessions))
	for i, data := range m.sessions {
		oldHashes[i] = MultisportSessionHash(originalHash, i)
		newHashes[i] = MultisportSessionHash(m.fileHash, i)
		stored := existing[oldHashes[i]]
		if stored != nil && m.meta.ConflictStrategy == StrategyReplaceAll && len(data.Streams) == 0 {
			hasStreams, err := m.service.DB.HasStreamPoints(ctx, stored.ID)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("check multisport leg %d streams: %w", i+1, err)
			}
			if hasStreams {
				return nil, nil, nil, fmt.Errorf("replace multisport leg %d: %w", i+1, database.ErrEmptyStreamReplacement)
			}
		}
		if !different {
			if stored != nil && m.meta.ConflictStrategy == StrategyReplaceAll {
				// Fail before the first leg is written if a trimmed one cannot be cut.
				leg := *data
				leg.FileHash = oldHashes[i]
				if _, _, err := m.service.shownRecording(ctx, stored, &leg, false); err != nil {
					return nil, nil, nil, fmt.Errorf("replace multisport leg %d: %w", i+1, err)
				}
			}
			continue
		}
		if same, err := sameLegStart(ctx, m.service.DB, stored, data); err != nil {
			return nil, nil, nil, err
		} else if !same {
			return nil, nil, nil, fmt.Errorf("changed multisport recording does not match leg %d", i+1)
		}
	}
	return existing, oldHashes, newHashes, nil
}

func (m *multisportImport) processLegs(ctx context.Context, existing map[string]*model.Activity, oldHashes []string, different, replace bool, takenIDs []int64) error {
	childCtx := database.WithDeferredParentMetrics(ctx, m.parent.ID)
	for i, data := range m.sessions {
		child, err := m.processLeg(childCtx, i, existing, oldHashes, different, replace, takenIDs)
		if errors.Is(err, ErrDeletedRecording) {
			m.result.DeletedLegs = append(m.result.DeletedLegs, i)
			continue
		}
		if err != nil {
			return err
		}
		m.result.Children = append(m.result.Children, child)
		m.result.EditsKept = m.result.EditsKept || child.EditsKept
		m.result.Gear.Add(data.ImportGearOutcome)
		if !m.result.ParentCreated && child.Status != "skipped" {
			m.result.Status = "enriched"
			if child.Status == "replaced" {
				m.result.Status = "replaced"
			}
		}
	}
	return nil
}

func (m *multisportImport) processLeg(ctx context.Context, i int, existing map[string]*model.Activity, oldHashes []string, different, replace bool, takenIDs []int64) (*ActivityResult, error) {
	data := m.sessions[i]
	var err error
	childMeta := ImportMetadata{
		ParentID:              m.parent.ID,
		SourcePlatform:        m.meta.SourcePlatform,
		ConflictStrategy:      m.meta.ConflictStrategy,
		PreserveExistingSport: m.meta.PreserveExistingSport,
		SkipDeleted:           m.meta.SkipDeleted,
		legDeleted:            m.skipsMissingLegs(),
	}
	data.FileHash = oldHashes[i]
	childMeta.PlatformSport, childMeta.StravaActivityID, childMeta.Trim = m.legs[i].PlatformSport, m.legs[i].StravaActivityID, m.legs[i].Trim
	idTaken := slices.Contains(takenIDs, childMeta.StravaActivityID)
	if idTaken {
		childMeta.StravaActivityID = 0
	}
	var child *ActivityResult
	storedLeg := existing[oldHashes[i]]
	if m.resuming && storedLeg != nil && storedLeg.ImportPendingHash == nil {
		child = &ActivityResult{ActivityID: storedLeg.ID, Status: "skipped", Stored: storedLeg}
		skips := m.meta.ConflictStrategy == StrategySkip
		if childMeta.PlatformSport != nil && !skips || childMeta.StravaActivityID > 0 {
			// Another service may have completed the leg. While its recording
			// is being imported, a link brings all details of its activity.
			if skips {
				childMeta.ConflictStrategy = StrategyEnrichMissing
			}
			child, err = m.service.enrichRecordingPart(ctx, m.userID, storedLeg.ID, &m.parent.ID, data, childMeta, false)
			if err != nil {
				return nil, fmt.Errorf("complete multisport leg %d: %w", i+1, err)
			}
		}
	} else if different && !replace {
		// A richer export may fill missing fields, but trading only some
		// legs for another file would break the one-original invariant.
		child, err = m.service.enrichRecordingPart(ctx, m.userID, existing[oldHashes[i]].ID, &m.parent.ID, data, childMeta, true)
		if err != nil {
			return nil, fmt.Errorf("enrich multisport leg %d: %w", i+1, err)
		}
	} else {
		child, err = m.service.ProcessActivity(ctx, m.userID, data, m.fileBytes, childMeta)
		if err != nil {
			return nil, fmt.Errorf("import multisport leg %d: %w", i+1, err)
		}
		if child.ShouldPostProcess() {
			origin := child.Origin()
			if !m.result.ParentCreated {
				origin = repeatImport
			}
			childFileID := m.fileID
			if childFileID == "" && m.parent.FileID != nil {
				childFileID = *m.parent.FileID
			}
			if err := m.service.PostProcess(ctx, m.userID, child.ActivityID, data, childFileID, m.format, m.filename, origin); err != nil {
				return nil, fmt.Errorf("postprocess multisport leg %d: %w", i+1, err)
			}
		}
	}
	child.IDTaken = idTaken
	return child, nil
}

package importer

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func (m *multisportImport) finishRecording(ctx context.Context, mayChange bool) (*MultisportResult, error) {
	// A recording container has totals from the legs but no independent
	// stream. Only a recording with post-processing runs the two rule phases.
	// Take the parent lock after releasing every child lock.
	processParent := m.result.ParentCreated || m.resuming
	for _, child := range m.result.Children {
		processParent = processParent || child.ShouldPostProcess()
	}
	gear := &model.ActivityData{ImportGearIDs: m.meta.ImportGearIDs, ImportGearCandidates: m.meta.ImportGearCandidates}
	if !mayChange && !processParent && m.result.Status == "skipped" {
		err := m.service.offerRecordedGear(ctx, m.userID, m.parent.ID, gear)
		m.result.Gear.Add(gear.ImportGearOutcome)
		return m.result, err
	}
	unlockParent, err := m.service.acquirePostProcessLocks(ctx, m.parent.ID)
	if err != nil {
		return nil, err
	}
	gearFinished := false
	defer unlockParent()
	// An import that is being completed gets the gear it would have got at once.
	withLegs := m.result.ParentCreated || m.resuming
	gearIDs := gear.ImportGearIDs
	if !withLegs && m.result.Status != "replaced" && len(gearIDs) != 0 {
		// As with a single activity, only a replacement adds to a gear list.
		assigned, err := m.service.DB.HasActivityGear(ctx, m.userID, m.parent.ID)
		if err != nil {
			return nil, err
		}
		if assigned {
			gearIDs = nil
		}
	}
	outcome, err := m.service.DB.BeginRuleGearImport(ctx, m.userID, m.parent.ID, database.RecordedGear{Items: gearIDs, WithLegs: withLegs})
	if err != nil {
		return nil, err
	}
	m.result.Gear.Add(outcome)
	defer func() {
		if !gearFinished {
			m.service.abortGearImport(ctx, m.userID, m.parent.ID)
		}
	}()
	if err := m.service.DB.SetRuleSourcesUnavailable(ctx, m.userID, m.parent.ID, m.meta.ImportGearUnavailable && len(m.meta.ImportGearIDs) == 0 && m.parent.GearID == nil, "gear"); err != nil {
		return nil, err
	}
	if processParent {
		if err := m.service.DB.SetRuleSourcesUnavailable(ctx, m.userID, m.parent.ID, true, database.ImportRuleSources()...); err != nil {
			return nil, err
		}
	}
	if _, err := m.service.DB.AggregateParentMetrics(ctx, m.parent.ID); err != nil {
		return nil, fmt.Errorf("aggregate multisport metrics: %w", err)
	}
	if err := m.service.DB.SetRuleSourcesUnavailable(ctx, m.userID, m.parent.ID, false, "totals"); err != nil {
		return nil, err
	}
	if processParent {
		for _, phase := range []automation.Occasion{automation.Import, automation.Enriched} {
			if err := m.service.applyImportRules(ctx, m.parent, m.result.ParentCreated, phase); err != nil {
				return nil, fmt.Errorf("multisport %s rules: %w", phase, err)
			}
		}
	}
	if m.result.Status != "skipped" {
		if err := m.service.DB.InvalidateFusionCache(ctx, m.userID); err != nil {
			return nil, fmt.Errorf("invalidate multisport matches: %w", err)
		}
		m.service.schedulePostImportHook(ctx, m.userID)
	}
	if m.service.ShadowFS != nil && m.result.Status != "skipped" {
		current, err := m.service.DB.GetActivity(ctx, m.parent.ID)
		if err != nil {
			return nil, fmt.Errorf("load multisport parent: %w", err)
		}
		if current == nil {
			return nil, fmt.Errorf("multisport recording no longer exists")
		}
		if current.FileID != nil {
			sidecar.WriteMetaCompanion(ctx, m.service.ShadowFS, m.service.DB, m.userID, m.parent.ID, *current.FileID, nil, current)
		}
	}
	if m.parent.ImportPendingHash != nil {
		if err := m.service.DB.CompleteActivityImport(ctx, m.userID, m.parent.ID, m.fileHash); err != nil {
			return nil, fmt.Errorf("finish multisport import: %w", err)
		}
	}
	if err := m.service.offerOpenGear(ctx, m.userID, m.parent.ID, gear, withLegs); err != nil {
		return nil, err
	}
	m.result.Gear.Add(gear.ImportGearOutcome)
	if err := m.service.DB.FinishRuleGearImport(ctx, m.userID, m.parent.ID, m.result.ParentCreated); err != nil {
		return nil, err
	}
	gearFinished = true
	return m.result, nil
}

package importer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

// MultisportResult describes the recording as a whole. ParentID may identify
// an unsplit activity imported before profile changes produced separate legs.
type MultisportResult struct {
	RecordingStored   bool // the active, linked original contains this recording
	RecordingReplaced bool // the import accepted a different recording
	ParentID          string
	ParentCreated     bool
	Completed         bool // finished the first import of this recording, which had been interrupted
	Status            string
	Children          []*ActivityResult // one per session, none if unsplit or kept without a look at the legs
	Unsplit           bool              // An earlier import stored the recording as one activity.
	IDTaken           bool              // Strava's ID of the recording belongs to another activity and stayed there.
	EditsKept         bool              // The user trimmed or split a part, so this other recording did not replace the stored one.
	Gear              model.GearOutcome // of the recording and all its legs
}

// MultisportSessionHash identifies a leg by its position in the parsed FIT,
// independent of its mutable sport, title and start time.
func MultisportSessionHash(fileHash string, index int) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s:%d", fileHash, index)))
}

// recordingGear returns the gear of a recording kept as one activity: its own
// and that of all legs.
func recordingGear(meta ImportMetadata, sessions []*model.ActivityData) *model.ActivityData {
	gear := &model.ActivityData{}
	add := func(ids *[]string, more []string) {
		for _, id := range more {
			if !slices.Contains(*ids, id) {
				*ids = append(*ids, id)
			}
		}
	}
	add(&gear.ImportGearIDs, meta.ImportGearIDs)
	add(&gear.ImportGearCandidates, meta.ImportGearCandidates)
	unavailable := meta.ImportGearUnavailable
	for _, leg := range sessions {
		add(&gear.ImportGearIDs, leg.ImportGearIDs)
		add(&gear.ImportGearCandidates, leg.ImportGearCandidates)
		unavailable = unavailable || leg.ImportGearUnavailable
	}
	gear.ImportGearUnavailable = unavailable && len(gear.ImportGearIDs) == 0
	return gear
}

// enrichRecordingPart fills missing fields and gear of a stored leg, or of a
// recording kept as one activity when parentID is nil. otherFile tells that data
// comes from another file than the stored activity, although a leg keeps its hash.
func (s *Service) enrichRecordingPart(ctx context.Context, userID, activityID string, parentID *string, data *model.ActivityData, meta ImportMetadata, otherFile bool) (*ActivityResult, error) {
	unlock, err := s.acquirePostProcessLocks(ctx, activityID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	stored, err := s.DB.GetActivity(ctx, activityID)
	if err != nil {
		return nil, fmt.Errorf("read activity: %w", err)
	}
	if stored == nil || stored.UserID != userID || (parentID != nil && (stored.ParentID == nil || *stored.ParentID != *parentID)) {
		return nil, fmt.Errorf("activity changed during import")
	}
	shown, _, err := s.addedRecording(ctx, stored, data, otherFile)
	if err != nil {
		return nil, err
	}
	result := &ActivityResult{ActivityID: stored.ID, Status: "skipped", Stored: stored}
	changed := false
	if describes(meta, stored) {
		if stored.StravaActivityID == nil {
			result.PlatformIDsBackfilled, _ = s.backfillPlatformIDs(ctx, userID, stored.ID, ImportMetadata{StravaActivityID: meta.StravaActivityID}, data.IsCommute)
			changed = len(result.PlatformIDsBackfilled) > 0
		}
		filled, err := s.fillMissingDescription(ctx, stored, data.Description)
		if err != nil {
			return nil, err
		}
		titled, err := s.fillLegTitle(ctx, result, data.Title)
		if err != nil {
			return nil, err
		}
		changed = changed || filled || titled
	} else {
		// Another activity of the service has the same recording.
		meta.PlatformSport = nil
	}
	enriched, err := s.settleAndEnrich(ctx, userID, stored, shown, meta)
	if err != nil {
		return nil, err
	}
	if changed || enriched {
		result.Status = "enriched"
	}
	return s.finishMetadataImport(ctx, userID, result, meta, data)
}

// freeLegIDs lets the legs take their Strava IDs from the recording. hashes are
// those of the stored legs. It returns the IDs that belong to other activities.
func (s *Service) freeLegIDs(ctx context.Context, userID, recordingID string, ownID int64, legs []RecordingLeg, hashes []string) ([]int64, error) {
	ids := map[int64]string{}
	for i, leg := range legs {
		if leg.StravaActivityID > 0 {
			ids[leg.StravaActivityID] = hashes[i]
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return s.DB.FreeLegStravaIDs(ctx, userID, recordingID, ownID, ids)
}

// Bound the extra connections held for recording locks. The child processing
// pool has its own independent limit and must not wait on this semaphore.
var multisportSlots = make(chan struct{}, maxConcurrentPostProcess)

// ProcessMultisport resolves file and platform identity before processing any
// leg. The platform IDs in meta describe the complete recording. Those of single
// legs are in meta.Legs.
func (s *Service) ProcessMultisport(
	ctx context.Context,
	userID string,
	sessions []*model.ActivityData,
	fileBytes []byte,
	fileHash string,
	format string,
	filename string,
	meta ImportMetadata,
) (*MultisportResult, error) {
	if len(meta.Legs) != 0 && len(meta.Legs) != len(sessions) {
		return nil, fmt.Errorf("multisport import describes %d legs for %d sessions", len(meta.Legs), len(sessions))
	}
	legs := make([]RecordingLeg, len(sessions))
	copy(legs, meta.Legs)
	var legIDs []int64
	for _, leg := range legs {
		if leg.StravaActivityID > 0 {
			legIDs = append(legIDs, leg.StravaActivityID)
		}
	}
	if len(sessions) < 2 || fileHash == "" {
		return nil, fmt.Errorf("multisport import requires a file hash and at least two sessions")
	}
	for i, leg := range sessions {
		if leg == nil || leg.SportType == "multisport" {
			return nil, fmt.Errorf("invalid multisport session %d", i+1)
		}
		if err := normalizeImportedActivitySport(leg); err != nil {
			return nil, fmt.Errorf("multisport session %d: %w", i+1, err)
		}
	}

	// A hash and a platform ID can arrive independently. Serialize per
	// owner across replicas, taking this key before any child UUID lock.
	select {
	case multisportSlots <- struct{}{}:
		defer func() { <-multisportSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	unlock, err := s.DB.AcquireMultisportImportLock(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	key := &model.Activity{
		ID: uuid.NewString(), UserID: userID, SportType: "multisport",
		Title: new("Multisport"), StartedAt: sessions[0].StartedAt, FileHash: &fileHash,
		ImportPendingHash: &fileHash, Visibility: sessions[0].Visibility,
	}
	if meta.RecordingTitle != "" {
		key.Title = &meta.RecordingTitle
	}
	if meta.RecordingDescription != "" {
		key.Description = &meta.RecordingDescription
	}
	if sessions[0].Source != "" {
		key.Source = &sessions[0].Source
	}
	if meta.GarminActivityID > 0 {
		key.GarminActivityID = &meta.GarminActivityID
	}
	if meta.StravaActivityID > 0 {
		key.StravaActivityID = &meta.StravaActivityID
	}
	if meta.KomootTourID > 0 {
		key.KomootTourID = &meta.KomootTourID
	}
	parent, err := s.DB.FindMultisportRecording(ctx, key, legIDs...)
	if err != nil {
		return nil, fmt.Errorf("find multisport recording: %w", err)
	}
	result := &MultisportResult{Status: "skipped"}
	if parent == nil {
		if err := s.DB.InsertMultisportParent(ctx, key); err == nil {
			parent = key
			result.ParentCreated = true
			result.Status = "created"
			result.IDTaken = meta.StravaActivityID > 0 && key.StravaActivityID == nil
		} else {
			// A standalone importer may have won the unique index race.
			pgErr, ok := errors.AsType[*pgconn.PgError](err)
			if !ok || pgErr.Code != "23505" {
				return nil, fmt.Errorf("insert multisport parent: %w", err)
			}
			var lookupErr error
			parent, lookupErr = s.DB.FindMultisportRecording(ctx, key, legIDs...)
			if lookupErr != nil || parent == nil {
				return nil, fmt.Errorf("resolve concurrent multisport import: %w", errors.Join(err, lookupErr))
			}
		}
	}
	result.ParentID = parent.ID
	resuming := !result.ParentCreated && parent.ImportPendingHash != nil
	if resuming && *parent.ImportPendingHash != fileHash {
		return nil, fmt.Errorf("a different recording is awaiting completion")
	}
	result.Unsplit = parent.SportType != "multisport"
	if result.Unsplit && meta.StravaActivityID == 0 && len(legIDs) > 0 {
		// There are no legs to link, so the first one stands for the recording.
		meta.StravaActivityID = legIDs[0]
		key.StravaActivityID = &meta.StravaActivityID
	}
	sameFile := textOf(parent.FileHash) == fileHash
	if parent.FileID != nil && sameFile {
		result.RecordingStored, err = s.DB.HasRecordingOriginal(ctx, userID, parent.ID, fileHash)
		if err != nil {
			return nil, err
		}
		// An unsplit replacement or retry goes through FinishActivity below.
		if !result.Unsplit || !resuming && meta.ConflictStrategy != StrategyReplaceAll {
			defer s.archiveDisplaced(ctx, userID, parent.ID, fileHash)
		}
	}
	missing := sameFile && parent.FileID == nil && (result.ParentCreated || resuming || meta.ConflictStrategy != StrategySkip)
	var fileID string
	storeOriginal := func() error {
		link := database.ActivityOriginalLink{
			UserID: userID, ActivityID: parent.ID, Format: format, Filename: filename,
			RequireMultisport: !result.Unsplit, RequireFileHash: &fileHash,
			RequireActiveContent: &fileHash, OnlyIfUnlinked: missing,
		}
		var err error
		fileID, err = s.storeMultisportOriginal(ctx, link, meta.SaveOriginal, parent)
		if err == nil && missing {
			result.RecordingStored = fileID != ""
		}
		return err
	}
	backfill := func() error {
		return s.backfillRecording(ctx, parent, key, &meta, result, sessions, len(legIDs) > 0)
	}
	if parent.SportType != "multisport" {
		if !resuming && meta.ConflictStrategy != StrategyReplaceAll {
			if missing {
				if err := storeOriginal(); err != nil {
					return result, err
				}
			}
			if err := backfill(); err != nil {
				return nil, err
			}
		}
		// Re-uploading a legacy merged recording must not change its shape
		// or apply an individual leg over the stored activity.
		gear := recordingGear(meta, sessions)
		if !resuming && meta.ConflictStrategy == StrategySkip {
			err := s.offerRecordedGear(ctx, userID, parent.ID, gear)
			result.Gear = gear.ImportGearOutcome
			return result, err
		}
		if !resuming && meta.ConflictStrategy != StrategyReplaceAll && parent.FileHash != nil && *parent.FileHash == fileHash {
			unlock, err := s.acquirePostProcessLocks(ctx, parent.ID)
			if err != nil {
				return nil, err
			}
			defer unlock()
			activity, err := s.finishMetadataImport(ctx, userID, &ActivityResult{ActivityID: parent.ID, Status: result.Status}, meta, gear)
			if err != nil {
				return nil, err
			}
			result.Status, result.Gear = activity.Status, gear.ImportGearOutcome
			return result, nil
		}
		merged, err := fitimport.ParseMultiSessionFITForReprocess(fileBytes, filename)
		if err != nil {
			return nil, fmt.Errorf("parse merged original: %w", err)
		}
		if len(merged) != 1 {
			return nil, fmt.Errorf("cannot replace a single recording with multiple sports")
		}
		merged[0].FileHash = fileHash
		merged[0].ImportGearIDs = gear.ImportGearIDs
		merged[0].ImportGearCandidates = gear.ImportGearCandidates
		merged[0].ImportGearUnavailable = gear.ImportGearUnavailable
		if !resuming && meta.ConflictStrategy == StrategyReplaceAll && isDifferentFile(parent, merged[0]) {
			if result.EditsKept, err = s.anyEdited(ctx, parent); err != nil {
				return nil, err
			}
		}
		if !resuming && meta.ConflictStrategy != StrategyReplaceAll || result.EditsKept {
			if result.EditsKept {
				if err := backfill(); err != nil {
					return nil, err
				}
			}
			activity, err := s.enrichRecordingPart(ctx, userID, parent.ID, nil, merged[0], meta, false)
			if err != nil {
				return nil, fmt.Errorf("enrich merged recording: %w", err)
			}
			result.Gear = merged[0].ImportGearOutcome
			if activity.Status != "skipped" {
				result.Status = activity.Status
			}
			return result, nil
		}
		// Check ownership without backfilling before storage. A colliding
		// source ID must not divert a retry away from this recording.
		candidate := meta
		if _, err := candidate.excludeForeignIDs(ctx, s.DB, userID, parent.ID); err != nil {
			return nil, err
		}
		result.IDTaken = meta.StravaActivityID > 0 && candidate.StravaActivityID == 0
		candidate.recordingID = parent.ID
		if meta.RecordingDescription != "" {
			merged[0].Description = meta.RecordingDescription
		}
		if len(legIDs) == 0 && slices.ContainsFunc(sessions, func(leg *model.ActivityData) bool { return leg.IsCommute }) {
			merged[0].IsCommute = true
		}
		act, err := s.FinishActivity(ctx, userID, merged[0], fileBytes, format, filename, candidate)
		if err != nil {
			return result, err
		}
		if err := backfill(); err != nil {
			return nil, err
		}
		result.RecordingStored, result.RecordingReplaced, result.Completed = act.RecordingStored, act.RecordingReplaced, act.Completed
		result.Status, result.Gear = act.Status, merged[0].ImportGearOutcome
		return result, nil
	}
	if parent.FileHash == nil || *parent.FileHash == "" {
		return nil, fmt.Errorf("multisport recording lacks a session identity")
	}
	originalHash := *parent.FileHash
	different := originalHash != fileHash
	if resuming {
		// A replacement keeps the old identity until every leg is complete.
		// An identical file can finish that operation even on a skip retry.
		if different {
			meta.ConflictStrategy = StrategyReplaceAll
		}
		result.Status = "enriched"
		result.Completed = !different
	}
	if different && meta.ConflictStrategy == StrategySkip {
		return result, backfill()
	}

	existing := map[string]*model.Activity{}
	if !result.ParentCreated {
		children, err := s.DB.GetChildActivities(ctx, parent.ID)
		if err != nil {
			return nil, fmt.Errorf("load multisport legs: %w", err)
		}
		for i := range children {
			if children[i].FileHash != nil {
				existing[*children[i].FileHash] = &children[i]
			}
		}
		if different && len(children) != len(sessions) {
			return nil, fmt.Errorf("changed multisport recording has a different number of legs")
		}
	}
	oldHashes, newHashes := make([]string, len(sessions)), make([]string, len(sessions))
	for i, data := range sessions {
		oldHashes[i] = MultisportSessionHash(originalHash, i)
		newHashes[i] = MultisportSessionHash(fileHash, i)
		stored := existing[oldHashes[i]]
		if stored != nil && meta.ConflictStrategy == StrategyReplaceAll && len(data.Streams) == 0 {
			hasStreams, err := s.DB.HasStreamPoints(ctx, stored.ID)
			if err != nil {
				return nil, fmt.Errorf("check multisport leg %d streams: %w", i+1, err)
			}
			if hasStreams {
				return nil, fmt.Errorf("replace multisport leg %d: %w", i+1, database.ErrEmptyStreamReplacement)
			}
		}
		if !different {
			if stored != nil && meta.ConflictStrategy == StrategyReplaceAll {
				// Fail before the first leg is written if a trimmed one cannot be cut.
				leg := *data
				leg.FileHash = oldHashes[i]
				if _, _, err := s.shownRecording(ctx, stored, &leg, false); err != nil {
					return nil, fmt.Errorf("replace multisport leg %d: %w", i+1, err)
				}
			}
			continue
		}
		if same, err := sameLegStart(ctx, s.DB, stored, data); err != nil {
			return nil, err
		} else if !same {
			return nil, fmt.Errorf("changed multisport recording does not match leg %d", i+1)
		}
	}
	replace := different && meta.ConflictStrategy == StrategyReplaceAll
	if replace && !resuming {
		// The legs share one original, so one edited leg keeps it for all.
		if result.EditsKept, err = s.anyEdited(ctx, slices.Collect(maps.Values(existing))...); err != nil {
			return nil, err
		}
		replace = !result.EditsKept
	}
	// A failed leg leaves the new original staged for a retry by owner and
	// content. Only a recording with all its legs can displace the old file.
	if replace || missing {
		if err := storeOriginal(); err != nil {
			return result, err
		}
	}
	if replace && parent.FileID != nil && (s.ShadowFS == nil || fileID == "") {
		return result, &FinishError{Err: fmt.Errorf("cannot replace multisport recording without storing its original"), Storage: true}
	}
	if missing && parent.ImportPendingHash != nil && (fileID != "" || result.ParentCreated) {
		s.recordProfile(ctx, userID, sessions...)
	}
	if err := backfill(); err != nil {
		return nil, err
	}
	if replace && !resuming {
		if err := s.DB.BeginMultisportReplacement(ctx, parent, fileHash, oldHashes); err != nil {
			return nil, fmt.Errorf("begin multisport replacement: %w", err)
		}
		parent.ImportPendingHash = &fileHash
	}
	// Never publish a mixture of old and new legs. A failed import keeps
	// totals unavailable until the recording is successfully aggregated.
	// The parent lock must not be held across the child locks.
	mayChange := result.ParentCreated || resuming || meta.ConflictStrategy != StrategySkip
	for _, hash := range oldHashes {
		if leg := existing[hash]; leg == nil || leg.ImportPendingHash != nil {
			mayChange = true
		}
	}
	if mayChange {
		if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, parent.ID, true, "totals"); err != nil {
			return nil, err
		}
	}
	takenIDs, err := s.freeLegIDs(ctx, userID, parent.ID, meta.StravaActivityID, legs, oldHashes)
	if err != nil {
		return nil, err
	}
	notCommute := func(leg *model.ActivityData) bool { return !leg.IsCommute }
	if (result.ParentCreated || resuming && !different) && !slices.ContainsFunc(sessions, notCommute) {
		if err := s.DB.SetRecordingCommute(ctx, userID, parent.ID); err != nil {
			return nil, err
		}
	}
	childCtx := database.WithDeferredParentMetrics(ctx, parent.ID)
	childMeta := ImportMetadata{
		ParentID:              parent.ID,
		SourcePlatform:        meta.SourcePlatform,
		ConflictStrategy:      meta.ConflictStrategy,
		PreserveExistingSport: meta.PreserveExistingSport,
	}
	for i, data := range sessions {
		data.FileHash = oldHashes[i]
		childMeta.ConflictStrategy = meta.ConflictStrategy
		childMeta.PlatformSport, childMeta.StravaActivityID, childMeta.Trim = legs[i].PlatformSport, legs[i].StravaActivityID, legs[i].Trim
		idTaken := slices.Contains(takenIDs, childMeta.StravaActivityID)
		if idTaken {
			childMeta.StravaActivityID = 0
		}
		var child *ActivityResult
		storedLeg := existing[oldHashes[i]]
		if resuming && storedLeg != nil && storedLeg.ImportPendingHash == nil {
			child = &ActivityResult{ActivityID: storedLeg.ID, Status: "skipped", Stored: storedLeg}
			skips := meta.ConflictStrategy == StrategySkip
			if childMeta.PlatformSport != nil && !skips || childMeta.StravaActivityID > 0 {
				// Another service may have completed the leg. While its recording
				// is being imported, a link brings all details of its activity.
				if skips {
					childMeta.ConflictStrategy = StrategyEnrichMissing
				}
				child, err = s.enrichRecordingPart(childCtx, userID, storedLeg.ID, &parent.ID, data, childMeta, false)
				if err != nil {
					return nil, fmt.Errorf("complete multisport leg %d: %w", i+1, err)
				}
			}
		} else if different && !replace {
			// A richer export may fill missing fields, but trading only some
			// legs for another file would break the one-original invariant.
			child, err = s.enrichRecordingPart(childCtx, userID, existing[oldHashes[i]].ID, &parent.ID, data, childMeta, true)
			if err != nil {
				return nil, fmt.Errorf("enrich multisport leg %d: %w", i+1, err)
			}
		} else {
			child, err = s.ProcessActivity(childCtx, userID, data, fileBytes, childMeta)
			if err != nil {
				return nil, fmt.Errorf("import multisport leg %d: %w", i+1, err)
			}
			if child.ShouldPostProcess() {
				origin := child.Origin()
				if !result.ParentCreated {
					origin = repeatImport
				}
				childFileID := fileID
				if childFileID == "" && parent.FileID != nil {
					childFileID = *parent.FileID
				}
				if err := s.PostProcess(childCtx, userID, child.ActivityID, data, childFileID, format, filename, origin); err != nil {
					return nil, fmt.Errorf("postprocess multisport leg %d: %w", i+1, err)
				}
			}
		}
		child.IDTaken = idTaken
		result.Children = append(result.Children, child)
		result.EditsKept = result.EditsKept || child.EditsKept
		result.Gear.Add(data.ImportGearOutcome)
		if !result.ParentCreated && child.Status != "skipped" {
			result.Status = "enriched"
			if child.Status == "replaced" {
				result.Status = "replaced"
			}
		}
	}
	if replace {
		result.Status = "replaced"
		if fileID != "" && parent.FileID != nil {
			// Registered before the parent lock. Its deferred release runs first.
			defer s.archiveImport(ctx, userID, parent.ID, *parent.FileID, shadowfs.FileRecord{ID: fileID, Reused: true})
		}
		if err := s.DB.ReplaceMultisportOriginal(ctx, parent, fileHash, fileID, format, filename, oldHashes, newHashes); err != nil {
			return nil, fmt.Errorf("replace multisport original: %w", err)
		}
		result.RecordingStored = fileID != ""
		s.DB.ActivityImported()
		result.RecordingReplaced = !resuming
	}
	// A recording container has totals from the legs but no independent
	// stream. Only a recording with post-processing runs the two rule phases.
	// Take the parent lock after releasing every child lock.
	processParent := result.ParentCreated || resuming
	for _, child := range result.Children {
		processParent = processParent || child.ShouldPostProcess()
	}
	gear := &model.ActivityData{ImportGearIDs: meta.ImportGearIDs, ImportGearCandidates: meta.ImportGearCandidates}
	if !mayChange && !processParent && result.Status == "skipped" {
		err := s.offerRecordedGear(ctx, userID, parent.ID, gear)
		result.Gear.Add(gear.ImportGearOutcome)
		return result, err
	}
	unlockParent, err := s.acquirePostProcessLocks(ctx, parent.ID)
	if err != nil {
		return nil, err
	}
	gearFinished := false
	defer unlockParent()
	// An import that is being completed gets the gear it would have got at once.
	withLegs := result.ParentCreated || resuming
	gearIDs := gear.ImportGearIDs
	if !withLegs && result.Status != "replaced" && len(gearIDs) != 0 {
		// As with a single activity, only a replacement adds to a gear list.
		assigned, err := s.DB.HasActivityGear(ctx, userID, parent.ID)
		if err != nil {
			return nil, err
		}
		if assigned {
			gearIDs = nil
		}
	}
	outcome, err := s.DB.BeginRuleGearImport(ctx, userID, parent.ID, database.RecordedGear{Items: gearIDs, WithLegs: withLegs})
	if err != nil {
		return nil, err
	}
	result.Gear.Add(outcome)
	defer func() {
		if !gearFinished {
			s.abortGearImport(ctx, userID, parent.ID)
		}
	}()
	if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, parent.ID, meta.ImportGearUnavailable && len(meta.ImportGearIDs) == 0 && parent.GearID == nil, "gear"); err != nil {
		return nil, err
	}
	if processParent {
		if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, parent.ID, true, database.ImportRuleSources()...); err != nil {
			return nil, err
		}
	}
	if _, err := s.DB.AggregateParentMetrics(ctx, parent.ID); err != nil {
		return nil, fmt.Errorf("aggregate multisport metrics: %w", err)
	}
	if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, parent.ID, false, "totals"); err != nil {
		return nil, err
	}
	if processParent {
		for _, phase := range []automation.Occasion{automation.Import, automation.Enriched} {
			if err := s.applyImportRules(ctx, parent, result.ParentCreated, phase); err != nil {
				return nil, fmt.Errorf("multisport %s rules: %w", phase, err)
			}
		}
	}
	if result.Status != "skipped" {
		if err := s.DB.InvalidateFusionCache(ctx, userID); err != nil {
			return nil, fmt.Errorf("invalidate multisport matches: %w", err)
		}
		s.schedulePostImportHook(ctx, userID)
	}
	if s.ShadowFS != nil && result.Status != "skipped" {
		current, err := s.DB.GetActivity(ctx, parent.ID)
		if err != nil {
			return nil, fmt.Errorf("load multisport parent: %w", err)
		}
		if current == nil {
			return nil, fmt.Errorf("multisport recording no longer exists")
		}
		if current.FileID != nil {
			sidecar.WriteMetaCompanion(ctx, s.ShadowFS, s.DB, userID, parent.ID, *current.FileID, nil, current)
		}
	}
	if parent.ImportPendingHash != nil {
		if err := s.DB.CompleteActivityImport(ctx, userID, parent.ID, fileHash); err != nil {
			return nil, fmt.Errorf("finish multisport import: %w", err)
		}
	}
	if err := s.offerOpenGear(ctx, userID, parent.ID, gear, withLegs); err != nil {
		return nil, err
	}
	result.Gear.Add(gear.ImportGearOutcome)
	if err := s.DB.FinishRuleGearImport(ctx, userID, parent.ID, result.ParentCreated); err != nil {
		return nil, err
	}
	gearFinished = true
	return result, nil
}

// Missing originals can be linked immediately. A replacement must wait
// until every leg is complete before publishing the new link.
func (s *Service) storeMultisportOriginal(ctx context.Context, link database.ActivityOriginalLink, store OriginalStore, parent *model.Activity) (string, error) {
	if store == nil {
		return "", nil
	}
	file, err := store.save(ctx, link.ActivityID, textOf(parent.FileID))
	if err != nil {
		return "", &FinishError{Err: fmt.Errorf("store multisport original: %w", err), Storage: true}
	}
	if !link.OnlyIfUnlinked {
		return file.ID, nil
	}
	unlock, err := s.acquirePostProcessLocks(ctx, link.ActivityID)
	if err != nil {
		return "", err
	}
	defer unlock()
	link.FileID = file.ID
	linked, err := s.DB.LinkActivityOriginalFileWithOptions(ctx, link)
	if err != nil {
		return "", fmt.Errorf("link multisport original: %w", err)
	}
	if !linked {
		return "", database.ErrRecordingChanged
	}
	if parent.ImportPendingHash == nil {
		s.writeLinkedCompanion(ctx, link.UserID, link.ActivityID, file.ID)
	}
	return file.ID, nil
}

func (s *Service) backfillRecording(ctx context.Context, parent, key *model.Activity, meta *ImportMetadata, result *MultisportResult, sessions []*model.ActivityData, hasLegIDs bool) error {
	if result.ParentCreated {
		return nil
	}
	// An interrupted import, possibly of another service, is completed with
	// any strategy.
	mayFill := parent.ImportPendingHash != nil || meta.ConflictStrategy != StrategySkip
	storedHash := textOf(key.FileHash)
	if parent.FileHash != nil {
		storedHash = *parent.FileHash
	}
	var commutes []string
	for i, leg := range sessions {
		if mayFill && leg.IsCommute && !hasLegIDs {
			commutes = append(commutes, MultisportSessionHash(storedHash, i))
		}
	}
	changed, taken, err := s.DB.BackfillRecordingIDs(ctx, parent.ID, key, commutes...)
	if err != nil {
		return fmt.Errorf("link recording identifiers: %w", err)
	}
	sameActivity := describes(*meta, parent)
	if taken {
		result.IDTaken, meta.StravaActivityID = true, 0
	}
	if mayFill && sameActivity {
		filled, err := s.fillMissingDescription(ctx, parent, meta.RecordingDescription)
		if err != nil {
			return err
		}
		changed = changed || filled
	}
	if changed {
		result.Status = "enriched"
		s.reconcileStoredActivity(ctx, parent)
	}
	return nil
}

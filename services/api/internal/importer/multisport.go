package importer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
	Children          []*ActivityResult // one per session without DeletedLegs, none if unsplit or kept without a look at the legs
	DeletedLegs       []int             // indexes of the sessions left out because the account deleted them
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
	legs, legIDs, err := prepareMultisportSessions(sessions, fileHash, meta.Legs)
	if err != nil {
		return nil, err
	}
	m := &multisportImport{
		service: s, userID: userID, sessions: sessions, fileBytes: fileBytes,
		fileHash: fileHash, format: format, filename: filename, meta: meta,
		legs: legs, legIDs: legIDs,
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

	if err := s.wantAgain(ctx, userID, legIDs, &m.meta); err != nil {
		return nil, err
	}
	if err := m.resolveParent(ctx); err != nil {
		return nil, err
	}

	if m.meta.KeepExisting && !m.result.ParentCreated && textOf(m.parent.ImportPendingHash) != m.fileHash {
		return m.result, nil
	}
	m.resuming = !m.result.ParentCreated && m.parent.ImportPendingHash != nil
	if m.resuming && *m.parent.ImportPendingHash != m.fileHash {
		return nil, fmt.Errorf("a different recording is awaiting completion")
	}
	m.result.Unsplit = m.parent.SportType != "multisport"
	if m.result.Unsplit && m.meta.StravaActivityID == 0 && len(m.legIDs) > 0 {
		// There are no legs to link, so the first one stands for the recording.
		m.meta.StravaActivityID = m.legIDs[0]
		m.key.StravaActivityID = &m.meta.StravaActivityID
	}
	sameFile := textOf(m.parent.FileHash) == m.fileHash
	if m.parent.FileID != nil && sameFile {
		m.result.RecordingStored, err = m.service.DB.HasRecordingOriginal(ctx, m.userID, m.parent.ID, m.fileHash)
		if err != nil {
			return nil, err
		}
		// An unsplit replacement or retry goes through FinishActivity below.
		if !m.result.Unsplit || !m.resuming && m.meta.ConflictStrategy != StrategyReplaceAll {
			defer m.service.archiveDisplaced(ctx, m.userID, m.parent.ID, m.fileHash)
		}
	}
	m.missing = sameFile && m.parent.FileID == nil && (m.result.ParentCreated || m.resuming || m.meta.ConflictStrategy != StrategySkip)
	if m.result.Unsplit {
		return m.processUnsplit(ctx)
	}
	return m.processSplit(ctx)
}

// multisportImport keeps the recording-wide state while its unsplit or split
// path runs. Leg processing does not publish the recording's original or totals.
type multisportImport struct {
	service                    *Service
	userID                     string
	sessions                   []*model.ActivityData
	fileBytes                  []byte
	fileHash, format, filename string
	meta                       ImportMetadata
	legs                       []RecordingLeg
	legIDs                     []int64

	parent, key       *model.Activity
	result            *MultisportResult
	resuming, missing bool
	fileID            string
}

func prepareMultisportSessions(sessions []*model.ActivityData, fileHash string, sourceLegs []RecordingLeg) ([]RecordingLeg, []int64, error) {
	if len(sourceLegs) != 0 && len(sourceLegs) != len(sessions) {
		return nil, nil, fmt.Errorf("multisport import describes %d legs for %d sessions", len(sourceLegs), len(sessions))
	}
	if len(sessions) < 2 || fileHash == "" {
		return nil, nil, fmt.Errorf("multisport import requires a file hash and at least two sessions")
	}
	for i, leg := range sessions {
		if leg == nil || leg.SportType == "multisport" {
			return nil, nil, fmt.Errorf("invalid multisport session %d", i+1)
		}
		if err := normalizeImportedActivitySport(leg); err != nil {
			return nil, nil, fmt.Errorf("multisport session %d: %w", i+1, err)
		}
	}

	// Keep one metadata slot per session, including recordings without metadata.
	legs := make([]RecordingLeg, len(sessions))
	copy(legs, sourceLegs)
	var legIDs []int64
	for _, leg := range sourceLegs {
		if leg.StravaActivityID > 0 {
			legIDs = append(legIDs, leg.StravaActivityID)
		}
	}
	return legs, legIDs, nil
}

func (m *multisportImport) resolveParent(ctx context.Context) error {
	m.key = &model.Activity{
		ID: uuid.NewString(), UserID: m.userID, SportType: "multisport",
		Title: new("Multisport"), StartedAt: m.sessions[0].StartedAt, FileHash: &m.fileHash,
		ImportPendingHash: &m.fileHash, Visibility: m.sessions[0].Visibility,
	}
	if m.meta.RecordingTitle != "" {
		m.key.Title = &m.meta.RecordingTitle
	}
	if m.meta.RecordingDescription != "" {
		m.key.Description = &m.meta.RecordingDescription
	}
	if m.sessions[0].Source != "" {
		m.key.Source = &m.sessions[0].Source
	}
	if m.meta.GarminActivityID > 0 {
		m.key.GarminActivityID = &m.meta.GarminActivityID
	}
	if m.meta.StravaActivityID > 0 {
		m.key.StravaActivityID = &m.meta.StravaActivityID
	}
	if m.meta.KomootTourID > 0 {
		m.key.KomootTourID = &m.meta.KomootTourID
	}
	m.result = &MultisportResult{Status: "skipped"}
	var err error
	if m.meta.TargetID != "" {
		if m.parent, err = m.service.pendingTarget(ctx, m.userID, m.meta.TargetID, m.fileHash); err != nil {
			return err
		}
		m.result.ParentID = m.parent.ID
		return nil
	}
	m.parent, err = m.service.DB.FindMultisportRecording(ctx, m.key, m.legIDs...)
	if err != nil {
		return fmt.Errorf("find multisport recording: %w", err)
	}
	if m.parent != nil && m.meta.Create != nil {
		return &RecordingExistsError{m.parent.ID}
	}
	if m.parent == nil {
		if err := m.checkNewParent(ctx); err != nil {
			return err
		}
		if err := m.insertParent(ctx); err == nil {
			m.parent = m.key
			m.result.ParentCreated = true
			m.result.Status = "created"
			m.result.IDTaken = m.meta.StravaActivityID > 0 && m.key.StravaActivityID == nil
		} else {
			// A standalone importer may have won the unique index race.
			pgErr, ok := errors.AsType[*pgconn.PgError](err)
			if !ok || pgErr.Code != "23505" {
				return fmt.Errorf("insert multisport parent: %w", err)
			}
			var lookupErr error
			m.parent, lookupErr = m.service.DB.FindMultisportRecording(ctx, m.key, m.legIDs...)
			if lookupErr != nil || m.parent == nil {
				return fmt.Errorf("resolve concurrent multisport import: %w", errors.Join(err, lookupErr))
			}
			if m.meta.Create != nil {
				return &RecordingExistsError{m.parent.ID}
			}
		}
	}
	m.result.ParentID = m.parent.ID
	return nil
}

func (m *multisportImport) insertParent(ctx context.Context) error {
	if m.meta.Create == nil {
		return m.service.DB.InsertMultisportParent(ctx, m.key)
	}
	// Until the legs are complete, the recording can only be compared by this.
	_, end := RecordingPeriod(m.sessions)
	m.key.EndedAt = &end
	if err := m.meta.Create(ctx, func(ctx context.Context, tx pgx.Tx) (string, error) {
		return m.key.ID, database.InsertMultisportParentTx(ctx, tx, m.key)
	}); err != nil {
		return err
	}
	m.service.DB.ActivityImported()
	return nil
}

// RecordingPeriod returns when the recording in a file began and ended. Both are
// zero if the file does not say so.
func RecordingPeriod(sessions []*model.ActivityData) (start, end time.Time) {
	for _, data := range sessions {
		from, to := data.StartedAt, data.EndedAt
		if from.IsZero() {
			continue
		}
		if to.IsZero() {
			to = from.Add(time.Duration(data.ElapsedTimeS) * time.Second)
		}
		if start.IsZero() || from.Before(start) {
			start = from
		}
		if to.After(end) {
			end = to
		}
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}
	}
	return start, end
}

// ErrLegsKept means that the account deleted a multisport activity but kept its
// legs as activities of their own. A new one could not take them back.
var ErrLegsKept = errors.New("the legs of this recording are activities of their own")

// checkNewParent returns an error if the recording must not get a new parent.
func (m *multisportImport) checkNewParent(ctx context.Context) error {
	legs := make([]string, len(m.sessions))
	for i := range legs {
		legs[i] = MultisportSessionHash(m.fileHash, i)
	}
	for _, hash := range legs {
		leg, err := m.service.DB.CheckDuplicate(ctx, m.userID, hash)
		if err != nil {
			return fmt.Errorf("find multisport legs: %w", err)
		}
		if leg != nil {
			if err := m.service.DB.RememberDeletedEntries(ctx, m.userID, importedRecording(database.ImportedRecording{}, &m.meta)); err != nil {
				return err
			}
			return ErrLegsKept
		}
	}
	recording := database.ImportedRecording{FileHash: m.fileHash, LegHashes: legs, StravaActivityIDs: m.legIDs}
	if m.meta.CompareTimes {
		recording.Start, recording.End = RecordingPeriod(m.sessions)
	}
	return m.service.admitNew(ctx, m.userID, recording, &m.meta)
}

// skipsMissingLegs reports whether a leg without an activity is left out. The
// recording had been imported completely, so the account deleted the leg. An old
// recording stored in part before imports were marked as unfinished looks the same.
func (m *multisportImport) skipsMissingLegs() bool {
	return m.meta.SkipDeleted && !m.result.ParentCreated && !m.resuming
}

func (m *multisportImport) storeOriginal(ctx context.Context) error {
	link := database.ActivityOriginalLink{
		UserID: m.userID, ActivityID: m.parent.ID, Format: m.format, Filename: m.filename,
		RequireMultisport: !m.result.Unsplit, RequireFileHash: &m.fileHash,
		RequireActiveContent: &m.fileHash, OnlyIfUnlinked: m.missing,
	}
	var err error
	m.fileID, err = m.service.storeMultisportOriginal(ctx, link, m.meta.SaveOriginal, m.parent)
	if err == nil && m.missing {
		m.result.RecordingStored = m.fileID != ""
	}
	return err
}

func (m *multisportImport) backfill(ctx context.Context) error {
	return m.service.backfillRecording(ctx, m.parent, m.key, &m.meta, m.result, m.sessions, len(m.legIDs) > 0)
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

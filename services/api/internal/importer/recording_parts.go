package importer

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// DividedPart is one of the activities a service made of a single recording.
type DividedPart struct {
	activityedit.NewPart
	PlatformSport *PlatformSport // as in ImportMetadata
}

// DividedResult tells what became of a recording that a service divides.
// Without Parts nothing was imported, as the recording is already stored in
// another way. HeldBy then names activities in its period that have the Strava
// ID of a part, unless the recording itself was recognized.
type DividedResult struct {
	Parts  []PartResult // one per part
	HeldBy map[int64]database.StravaActivity
}

// PartResult has no activity if the part was deleted, or if the user divided
// the recording in another way.
type PartResult struct {
	*ActivityResult
	Err error // the part is not finished, the next import continues
}

// ProcessDividedRecording imports a recording as one activity per part, which
// belong together from the first moment. It only divides a new one. For one that
// is divided already, it completes unfinished parts and adds what is missing,
// but creates none. The recordings in parts are the same with the details of
// each activity, and all have the hash of the file. meta applies to all of them.
//
// The parts are processed one after another, each under its own lock, and the
// first one last: as long as it is unfinished, any import of the file continues.
func (s *Service) ProcessDividedRecording(ctx context.Context, userID string, parts []DividedPart, format, filename string, meta ImportMetadata) (*DividedResult, error) {
	d := dividedImport{s: s, userID: userID, parts: parts, format: format, filename: filename, meta: meta, hash: parts[0].Recording.FileHash}
	if d.hash == "" {
		return nil, errors.New("a divided recording requires a file hash")
	}
	for _, p := range parts {
		if err := normalizeImportedActivitySport(p.Recording); err != nil {
			return nil, err
		}
		pmc.ApplyDeveloperPower(p.Recording, model.NewRecordingKind(false, p.Recording.SportType))
	}
	if known, err := d.findOrInsert(ctx); err != nil || known != nil {
		return known, err
	}
	fileID, firstOpen, err := s.storeDivided(ctx, userID, d.first, d.hash, format, filename, meta)
	if err != nil {
		return nil, err
	}
	if fileID != "" || d.created != nil && meta.StoreOriginal == nil {
		s.recordProfile(ctx, userID, parts[0].Recording)
	}
	result := &DividedResult{Parts: make([]PartResult, len(parts))}
	unfinished := d.processLater(ctx, result)
	if d.first == "" {
		return result, nil
	}
	activity, err := d.begin(ctx, 0, d.first)
	if err == nil && activity.ShouldPostProcess() {
		if err = unfinished; err == nil || !firstOpen {
			err = s.PostProcess(ctx, userID, d.first, parts[0].Recording, fileID, format, filename, activity.Origin())
		}
	}
	if err == nil || !s.isDeleted(ctx, d.first) {
		result.Parts[0] = PartResult{ActivityResult: activity, Err: err}
	}
	return result, nil
}

// dividedImport is one run of ProcessDividedRecording.
type dividedImport struct {
	s                      *Service
	userID                 string
	parts                  []DividedPart
	hash, format, filename string
	meta                   ImportMetadata

	created []activityedit.InsertedPart // nil if the parts were there before
	first   string                      // the activity with the file, empty if it was deleted
	later   []database.RecordingPart    // if they were there before
}

// findOrInsert finds the stored parts or creates them. It returns a result if
// the recording is not divided.
func (d *dividedImport) findOrInsert(ctx context.Context) (known *DividedResult, err error) {
	ids := make([]int64, len(d.parts))
	for i, p := range d.parts {
		ids[i] = p.StravaActivityID
	}
	if err := d.s.wantAgain(ctx, d.userID, ids, &d.meta); err != nil {
		return nil, err
	}
	if d.first, d.later, err = d.s.storedParts(ctx, d.userID, d.hash); err != nil {
		return nil, err
	}
	if d.first == "" && len(d.later) == 0 {
		if known, err := d.s.recognizeDivided(ctx, d.userID, d.parts); err != nil || known != nil {
			return known, err
		}
		if err := d.s.admitNew(ctx, d.userID, database.ImportedRecording{FileHash: d.hash, StravaActivityIDs: ids}, &d.meta); err != nil {
			return nil, err
		}
		if d.created, err = d.s.insertParts(ctx, d.userID, d.parts); err != nil {
			return nil, err
		}
		if d.created != nil {
			d.first = d.created[0].ID
			return nil, nil
		}
		if d.first, d.later, err = d.s.storedParts(ctx, d.userID, d.hash); err != nil {
			return nil, err
		}
	}
	if len(d.later) == 0 {
		return &DividedResult{}, nil
	}
	return nil, nil
}

// begin settles what the activity of a part gets before its post-processing.
func (d *dividedImport) begin(ctx context.Context, i int, id string) (*ActivityResult, error) {
	recording, meta := d.parts[i].Recording, d.meta
	meta.StravaActivityID, meta.PlatformSport = d.parts[i].StravaActivityID, d.parts[i].PlatformSport
	if d.created == nil {
		return d.s.processDuplicate(ctx, d.userID, id, recording, meta)
	}
	_, err := d.s.settleSport(ctx, d.userID, id, nil, recording, meta, false)
	return &ActivityResult{ActivityID: id, Status: "created", PostProcessRequired: true, IDTaken: d.created[i].IDTaken}, err
}

// activityOf returns the activity of a later part, empty if it has none.
func (d *dividedImport) activityOf(i int) string {
	if d.created != nil {
		return d.created[i].ID
	}
	return partOf(d.later, d.parts[i])
}

// processLater imports all parts but the first one. One that fails does not
// stop the others.
func (d *dividedImport) processLater(ctx context.Context, result *DividedResult) (unfinished error) {
	for i := 1; i < len(d.parts); i++ {
		id := d.activityOf(i)
		if id == "" {
			continue
		}
		activity, err := d.begin(ctx, i, id)
		if err == nil && activity.ShouldPostProcess() {
			err = d.s.processLaterPart(ctx, d.userID, id, d.parts[i].Recording, d.format, d.filename, activity.Origin())
		}
		if err != nil && d.s.isDeleted(ctx, id) {
			continue
		}
		result.Parts[i] = PartResult{ActivityResult: activity, Err: err}
		unfinished = errors.Join(unfinished, err)
	}
	if d.created != nil || unfinished != nil {
		return unfinished
	}
	// A part can have no counterpart anymore. The gear is that of others.
	rest := *d.parts[0].Recording
	rest.ImportPendingHash = d.hash
	rest.ImportGearIDs, rest.ImportGearCandidates, rest.ImportGearUnavailable = nil, nil, false
	return d.s.finishLaterParts(ctx, d.userID, d.first, &rest, "", d.format, d.filename)
}

// storedParts returns the activity that holds the file of a recording, if any,
// and those that were split off it.
func (s *Service) storedParts(ctx context.Context, userID, hash string) (first string, later []database.RecordingPart, err error) {
	if later, err = s.DB.ListRecordingParts(ctx, userID, hash); err != nil {
		return "", nil, err
	}
	holder, err := s.DB.CheckDuplicate(ctx, userID, hash)
	if err != nil {
		return "", nil, err
	}
	if holder != nil {
		first = holder.ID
	}
	return first, later, nil
}

// recognizeDivided returns a result if the account has the recording from
// another file, or an activity the service made of it. It is nil for a new one.
func (s *Service) recognizeDivided(ctx context.Context, userID string, parts []DividedPart) (*DividedResult, error) {
	match, err := checkTier1(ctx, s.DB, userID, nil, parts[0].Recording, ImportMetadata{})
	if err != nil {
		return nil, fmt.Errorf("duplicate check: %w", err)
	}
	if match != nil {
		return &DividedResult{}, nil
	}
	ids := make([]int64, len(parts))
	for i, p := range parts {
		ids[i] = p.StravaActivityID
	}
	from, to := activityutil.RecordingBounds(parts[0].Recording.Streams)
	held, err := s.DB.StravaActivitiesDuring(ctx, userID, ids, from, to)
	if err != nil || len(held) == 0 {
		return nil, err
	}
	return &DividedResult{HeldBy: held}, nil
}

// insertParts creates the activities. It returns nil if another import stored
// the file at the same time.
func (s *Service) insertParts(ctx context.Context, userID string, parts []DividedPart) ([]activityedit.InsertedPart, error) {
	news := make([]activityedit.NewPart, len(parts))
	for i, p := range parts {
		// The insert and the pending marker commit together.
		p.Recording.ImportPendingHash = p.Recording.FileHash
		news[i] = p.NewPart
	}
	created, err := activityedit.InsertParts(ctx, s.DB, userID, news)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" && pgErr.ConstraintName == "activities_unique_file_hash" {
		for _, p := range parts {
			p.Recording.ImportPendingHash = ""
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("insert parts of the recording: %w", err)
	}
	s.DB.ActivityImported()
	return created, nil
}

// storeDivided stores and links the file of a recording if its first part is
// unfinished and has none. open reports whether it is unfinished.
func (s *Service) storeDivided(ctx context.Context, userID, first, hash, format, filename string, meta ImportMetadata) (fileID string, open bool, err error) {
	if first == "" {
		return "", false, nil
	}
	activity, err := s.DB.GetActivity(ctx, first)
	if err != nil {
		return "", false, fmt.Errorf("load first part of the recording: %w", err)
	}
	if activity == nil || activity.UserID != userID || activity.ImportPendingHash == nil || *activity.ImportPendingHash != hash {
		return "", false, nil
	}
	if activity.FileID != nil || meta.StoreOriginal == nil {
		return "", true, nil
	}
	if fileID, err = meta.StoreOriginal(ctx); err != nil {
		return "", true, fmt.Errorf("store original of the recording: %w", err)
	}
	// A concurrent retry may have linked the first part during storage.
	linked, err := s.linkFirstOriginal(ctx, userID, first, hash, fileID, format, filename)
	if !linked {
		return "", true, err
	}
	return fileID, true, err
}

// partOf returns the stored part that stands for p: the one with its ID, or an
// unfinished one without an ID that was split off at the same time.
func partOf(stored []database.RecordingPart, p DividedPart) string {
	i := slices.IndexFunc(stored, func(s database.RecordingPart) bool {
		return p.StravaActivityID > 0 && s.StravaActivityID != nil && *s.StravaActivityID == p.StravaActivityID
	})
	if i < 0 {
		i = slices.IndexFunc(stored, func(s database.RecordingPart) bool {
			return s.Pending && s.StravaActivityID == nil && p.Cut.From != nil && s.SplitAt.Equal(*p.Cut.From)
		})
	}
	if i < 0 {
		return ""
	}
	return stored[i].ID
}

// isDeleted reports whether the user has deleted an activity during its import.
func (s *Service) isDeleted(ctx context.Context, id string) bool {
	activity, err := s.DB.GetActivity(ctx, id)
	return err == nil && activity == nil
}

// rowsOfLaterPart returns what an activity stores that was split off recording.
func (s *Service) rowsOfLaterPart(ctx context.Context, activity *model.Activity, recording *model.ActivityData) (*model.ActivityData, error) {
	edits, err := s.DB.ListActivityWindowEdits(ctx, activity.ID, activity.UserID)
	if err != nil {
		return nil, err
	}
	cut, err := activityedit.SplitWindow(edits)
	if err != nil {
		return nil, fmt.Errorf("postprocess: %w", err)
	}
	return activityedit.LaterPart(recording, cut)
}

// finishLaterParts completes the import of the activities that were split off
// recording and are still unfinished. data can come from any source. Its title
// and the values it lists describe another activity or the whole recording, but
// the gear was used on all of it. The parts name the file of the recording, so
// it is linked to activityID first.
func (s *Service) finishLaterParts(ctx context.Context, userID, activityID string, data *model.ActivityData, fileID, format, filename string) error {
	parts, err := s.DB.ListRecordingParts(ctx, userID, data.ImportPendingHash)
	if err != nil {
		return err
	}
	open := parts[:0:0]
	ofPart := false
	for _, part := range parts {
		if part.ID == activityID {
			ofPart = true
		} else if part.Pending {
			open = append(open, part)
		}
	}
	if len(open) == 0 {
		return nil
	}
	if !ofPart {
		if _, err := s.linkFirstOriginal(ctx, userID, activityID, data.ImportPendingHash, fileID, format, filename); err != nil {
			return err
		}
	}
	var failed error
	for _, part := range open {
		recording := *data
		recording.Title, recording.Description, recording.Reported = "", "", nil
		recording.ImportGearOutcome = model.GearOutcome{}
		failed = errors.Join(failed, s.processLaterPart(ctx, userID, part.ID, &recording, format, filename, repeatImport))
	}
	return failed
}

// linkFirstOriginal reports whether this attempt linked the first part.
func (s *Service) linkFirstOriginal(ctx context.Context, userID, activityID, hash, fileID, format, filename string) (bool, error) {
	if s.ShadowFS == nil || fileID == "" {
		return false, nil
	}
	return s.DB.LinkActivityOriginalFileWithOptions(ctx, database.ActivityOriginalLink{
		UserID: userID, ActivityID: activityID, FileID: fileID, Format: format, Filename: filename,
		OnlyIfUnlinked: true, RequireFileHash: &hash, RequireNoParent: true,
	})
}

// processLaterPart runs the post-processing of an activity that was split off.
func (s *Service) processLaterPart(ctx context.Context, userID, id string, recording *model.ActivityData, format, filename string, options ...PostProcessOption) error {
	if err := s.postProcess(ctx, userID, id, recording, "", format, filename, options...); err != nil && !s.isDeleted(ctx, id) {
		return fmt.Errorf("process part of the recording: %w", err)
	}
	return nil
}

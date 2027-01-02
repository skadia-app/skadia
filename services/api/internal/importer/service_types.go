package importer

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ImportMetadata carries platform-specific identifiers from the platform importer.
type ImportMetadata struct {
	GarminActivityID int64
	StravaActivityID int64
	KomootTourID     int64
	RecordingTitle   string // Optional title of the whole multisport recording.
	// Keep the source identity for metadata comparisons after a collision.
	excludedStravaID int64
	// RecordingDescription is the optional text of the whole multisport recording.
	RecordingDescription string
	SourcePlatform       string           // "garmin" | "strava" | "komoot" | "webui" | "url" | "hotfolder" | "agent"
	ParentID             string           // non-empty for multisport child activities
	ConflictStrategy     ConflictStrategy // "enrich_missing" | "replace_all" | "skip" — empty = enrich_missing
	// ImportGearIDs are resolved for this owner and belong to the multisport
	// recording as a whole. They are applied under the parent lock.
	ImportGearIDs []string
	// ImportGearCandidates is gear of the whole recording that the source leaves open.
	ImportGearCandidates []string
	// ImportGearUnavailable marks the gear rule source unavailable on the multisport
	// parent when the platform assignment source could not be read.
	ImportGearUnavailable bool
	// SaveOriginal stores the recording for its owner, with quota credit
	// for the old original. A source without storage leaves it nil.
	SaveOriginal OriginalStore
	// SummaryOnly means the source had no readable recording.
	SummaryOnly bool
	// GeneratedOriginal distinguishes a row identity from its generated file hash.
	GeneratedOriginal bool
	// PrepareFirstImport writes source details after storage, before the
	// first link commits. An error keeps this step open for a retry.
	PrepareFirstImport func(context.Context, string) error
	// SkipDeleted leaves out a recording whose activity the account deleted.
	// The import then returns ErrDeletedRecording.
	SkipDeleted bool
	// SharedRecording says that the service made several activities of the
	// recording. A deleted one tells nothing about the others.
	SharedRecording bool
	// WantedSince is when the account asked for this recording again. Deletions
	// before that do not count.
	WantedSince time.Time
	// KeepExisting leaves an activity that already stands for the recording as
	// it is and only names it in the result. The interrupted import of the same
	// file is still completed.
	KeepExisting bool
	// CompareTimes also takes a recording for deleted that began and ended like a
	// deleted one. It is for a source that can list it again with another file.
	CompareTimes bool
	// Create stores a new activity in a transaction of the caller, who adds what
	// has to exist together with it. It can also refuse the activity. insert
	// returns the ID, and nothing else may use the transaction at the same time.
	// With Create, an activity that already stands for the recording ends the
	// import with a *RecordingExistsError and stays as it is.
	Create func(ctx context.Context, insert func(context.Context, pgx.Tx) (string, error)) error
	// TargetID is the activity whose interrupted import this one completes. The
	// import neither looks for another one nor creates any, and what the activity
	// says about itself stays. It fails with database.ErrRecordingChanged if the
	// activity does not wait for this file.
	TargetID string
	// legDeleted means that a leg without an activity was deleted.
	legDeleted bool
	// A recording that was originally imported unsplit must keep its identity.
	recordingID string
	// StoreOriginal is used only for the first part of a divided recording.
	StoreOriginal func(ctx context.Context) (string, error)
	// PreserveExistingSport keeps the specific sport of an already-stored
	// activity (even when sport_type_is_manual is false). Import data of the
	// same sport only adds a missing subtype and modifiers. Only
	// PlatformSport can correct a different sport.
	PreserveExistingSport bool
	// PlatformSport is the sport the service reports, already applied to the
	// data.
	PlatformSport *PlatformSport
	// Legs holds one entry per session of a multisport recording, or none.
	Legs []RecordingLeg
	// Trim is the part of the recording the service shows. A new activity is
	// trimmed to it. One that already exists keeps the part it has.
	Trim *editor.Window
}

// RecordingLeg is what a service says about one session of a multisport
// recording. Title, description and commute flag are in the data of the session,
// as for a single activity.
type RecordingLeg struct {
	PlatformSport    *PlatformSport
	StravaActivityID int64
	Trim             *editor.Window // the part of the leg the service shows, as in ImportMetadata
}

// ActivityResult is returned by ProcessActivity.
type ActivityResult struct {
	RecordingStored       bool // the linked original is active and contains this recording
	RecordingReplaced     bool // a different recording was accepted, including during enrichment
	Completed             bool // an interrupted import was completed
	ActivityID            string
	Status                string          // "created" | "enriched" | "replaced" | "skipped"
	PlatformIDsBackfilled []string        // e.g. ["strava_activity_id"]
	ResumeStorage         bool            // The original failed to link on the first attempt.
	ProtectedRecording    bool            // A derived result or recording container must remain unchanged.
	PostProcessRequired   bool            // true when imported child data must be written for this result
	EditsKept             bool            // The user trimmed or split the activity, so this other recording did not replace its own.
	IDTaken               bool            // Strava's ID of this leg belongs to an activity outside the recording and stayed there.
	Stored                *model.Activity // the activity as it was before this import, nil for a new one
}

func (r *ActivityResult) ShouldPostProcess() bool {
	return r != nil && r.PostProcessRequired
}

// StartedOrResumed reports whether the activity is new or was not completely
// imported yet.
func (r *ActivityResult) StartedOrResumed() bool {
	return r.Status == "created" || r.Status != "skipped" && r.Stored != nil && r.Stored.ImportPendingHash != nil
}

// Origin grants delivery only to a newly inserted, non-resumed recording.
// Missing provenance and legacy callers default to data changes only.
func (r *ActivityResult) Origin() PostProcessOption {
	if r.ShouldPostProcess() && r.Status == "created" && !r.ResumeStorage {
		return newImport
	}
	return repeatImport
}

// PhotoMetadata is what the source of a photo knows about it. The import reads
// the file itself, which counts before TakenAt, Lat and Lng.
type PhotoMetadata struct {
	OriginalFilename string
	ContentType      string // detected from the file and its name if empty
	TakenAt          *time.Time
	Lat              *float64 // only counts together with Lng
	Lng              *float64
	SourcePlatform   string
	IsVideo          bool
	DurationS        *float64
	VideoWidth       *int
	VideoHeight      *int
}

// PhotoResult is returned by ProcessPhoto.
type PhotoResult struct {
	PhotoID    string
	ActivityID string `json:"-"`
	Status     string // "created" | "replaced" | "duplicate_exact" | "duplicate_phash"
	PHash      int64  // 0 if computation failed (non-pointer, matches spec section 3.3)
	Moved      bool   `json:"-"` // see PhotoProcessOptions.ListedByService
}

// OrphanResult is returned by ProcessOrphanPhoto.
type OrphanResult struct {
	Status string // "matched" | "queued" | "duplicate" | "left_out"
	// ActivityID is the activity the photo is on, or the one a similar photo
	// is on.
	ActivityID    string
	ActivityTitle *string // only for uploads that are "matched"
	QueueEntryID  string  // only if "queued"
	QueueType     string  // only if "queued"
	Replaced      bool    // "matched" in place of a smaller similar photo
	similar       bool    // "duplicate" of a photo that only looks the same
}

package strava

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// sharedImport is a recording that was imported for all of its rows at once.
type sharedImport interface {
	// leaves reports whether the row is imported on its own, without the recording.
	leaves(row exportRow) bool
	// report counts one of the rows and tells the account about it.
	report(ctx context.Context, params ImportParams, result *ImportResult, tracker *database.ImportTracker, row exportRow, gearOpen bool)
}

// recordingFile is a decompressed file of the export.
type recordingFile struct {
	content            []byte
	hash, name, format string
}

// store returns a function that stores the file, for an import that only then
// knows whether it needs it, nil if files are not kept. failure tells what an
// error of that import means for the account.
func (f recordingFile) store(params ImportParams, tags shadowfs.ActivitySchemaTagsInput) (store func(context.Context) (string, error), failure func() string) {
	reason := importutil.FailedEntryNotSaved
	failure = func() string { return reason }
	if params.ShadowFS == nil {
		return nil, failure
	}
	contentType := "application/octet-stream"
	if f.format == "gpx" || f.format == "tcx" {
		contentType = "application/xml"
	}
	return func(ctx context.Context) (string, error) {
		rec, err := params.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID:      params.UserID,
			FileType:    "activity",
			ContentType: contentType,
			FileName:    f.name,
			SizeBytes:   int64(len(f.content)),
			FileHash:    f.hash,
			Tags:        shadowfs.ActivitySchemaTags(tags),
		}, bytes.NewReader(f.content))
		if err != nil {
			reason = importutil.FailedFileNotStored
			return "", err
		}
		return rec.ID, nil
	}, failure
}

// rowOutcome is what became of a row with an activity of its own.
type rowOutcome struct {
	activityID, status string
	created            bool // or its import was completed
	idTaken, editsKept bool
	plan               recordingPlan
	gear               model.GearOutcome
	gearOpen           bool
}

func (o rowOutcome) report(ctx context.Context, params ImportParams, result *ImportResult, tracker *database.ImportTracker, row exportRow) {
	label := row.label(ctx, params, o.activityID)
	tracker.KeptEdits(o.editsKept)
	importutil.AddEditsReview(&result.Review, label, o.editsKept)
	importutil.AddGearReview(&result.Review, label, o.status, o.gearOpen, o.gear)
	var warning error
	if o.idTaken {
		warning = importdiag.ErrIDTaken
	}
	if o.created {
		result.Imported++
		// The result tells it once, as a repeated import would only say it again.
		warning = cmp.Or(o.plan.tell(ctx, params, result, row, nil), warning)
		if o.idTaken {
			importutil.AddReview(&result.Review, importutil.ReviewIDTaken, label())
		}
	} else {
		result.Skipped++ // counts as "not newly created" for import stats
		if o.status == "skipped" && !o.idTaken {
			tracker.Skipped(ctx, "duplicate", &o.activityID)
			return
		}
	}
	tracker.CompletedWithWarning(ctx, o.activityID, warning)
}

// reportShared skips a row whose recording is stored without an activity of its
// own for it. The account is told once, when that was created.
func reportShared(ctx context.Context, params ImportParams, result *ImportResult, tracker *database.ImportTracker, row exportRow, activityID string, created bool) {
	result.Skipped++
	tracker.SharedRecording(true)
	var stored *string
	if activityID != "" {
		stored = &activityID
	}
	tracker.Skipped(ctx, "duplicate", stored)
	if created {
		importutil.AddReview(&result.Review, importutil.ReviewSameRecording, row.label(ctx, params, activityID)())
	}
}

// partsImport is a recording that was divided into the activities of its rows.
type partsImport struct {
	*importer.DividedResult
	rows  map[int]int // the part of each row, by its index
	parts []importer.DividedPart
	plans []recordingPart
	file  recordingFile
}

// importParts imports a recording as one activity per row. shared are all of
// its rows, by start, and plans their parts. imported is nil if the recording is
// already stored in another way. Then its rows are imported like any other.
func (r *activityRows) importParts(ctx context.Context, params ImportParams, file recordingFile, recording *model.ActivityData, shared []exportRow, plans []recordingPart) (imported sharedImport, failure string, err error) {
	p := &partsImport{rows: map[int]int{}, plans: plans, file: file}
	for i, row := range shared {
		part, err := r.dividedPart(row, recording, plans[i], file)
		if err != nil {
			return nil, importutil.FailedEntryNotSaved, err
		}
		p.rows[row.index] = i
		p.parts = append(p.parts, part)
	}
	first := p.parts[0].Recording
	store, failed := file.store(params, importer.ActivitySchemaTagsInputFromData(file.format, "strava", first))
	p.DividedResult, err = params.ImportService.ProcessDividedRecording(ctx, params.UserID, p.parts, file.format, file.name, importer.ImportMetadata{
		SourcePlatform: "strava", ConflictStrategy: params.Options.ConflictStrategy, PreserveExistingSport: true, StoreOriginal: store,
	})
	if err != nil {
		return nil, failed(), err
	}
	if p.Parts == nil && len(p.HeldBy) == 0 {
		return nil, "", nil
	}
	return p, "", nil
}

// leaves applies to a row whose activity is already there. It keeps what it has
// recorded. The other rows get none: the recording next to it would show its
// time twice. Neither does a row that no longer lists the period of its
// activity, as it says nothing about all of that.
func (p *partsImport) leaves(row exportRow) bool {
	known, found := p.HeldBy[row.id]
	return found && activityedit.SamePeriod(row.start, row.end(), known.Start, known.End)
}

// storedID returns an activity that shows the recording, if there is one.
func (p *partsImport) storedID() string {
	if p.Parts != nil && p.Parts[0].ActivityResult != nil {
		return p.Parts[0].ActivityID
	}
	for _, part := range p.parts {
		if known, found := p.HeldBy[part.StravaActivityID]; found {
			return known.ID
		}
	}
	return ""
}

// dividedPart returns the activity of a row.
func (r *activityRows) dividedPart(row exportRow, recording *model.ActivityData, part recordingPart, file recordingFile) (importer.DividedPart, error) {
	activity := r.activity(row.index)
	if activity.gearErr != nil {
		return importer.DividedPart{}, activity.gearErr
	}
	if activity.data == nil {
		// The import leaves the row out, but its part belongs to no other one.
		activity.data = &model.ActivityData{Source: "Strava", StartedAt: row.start, Title: row.title, SportType: "unknown", Reported: &model.ReportedValues{}}
	}
	divided := importer.DividedPart{PlatformSport: reportedSport(activity.data)}
	data := activity.withRecording(recording, file.format, part.plan, divided.PlatformSport)
	data.FileHash, data.OriginalName = file.hash, file.name
	divided.Recording, divided.Cut, divided.StravaActivityID = data, part.cut, row.id
	if part.plan.trim != nil {
		divided.Trim = part.plan.trim.window()
	}
	return divided, nil
}

func (p *partsImport) report(ctx context.Context, params ImportParams, result *ImportResult, tracker *database.ImportTracker, row exportRow, gearOpen bool) {
	if p.Parts == nil {
		reportShared(ctx, params, result, tracker, row, cmp.Or(p.HeldBy[row.id].ID, p.storedID()), false)
		return
	}
	i := p.rows[row.index]
	part, gear := p.Parts[i], p.parts[i].Recording.ImportGearOutcome
	switch {
	case part.Err != nil:
		slog.Warn("strava activities: part of a recording failed", "row", row.index+1, "reason", importutil.LogReason(part.Err))
		result.Fail(importutil.FailedProcessing, row.label(ctx, params, "")(), fmt.Sprintf("activity row %d (%s): %s", row.index+1, p.file.format, importutil.SafeErrorReason(part.Err)))
		tracker.Error(ctx, part.Err)
		if part.ActivityResult != nil {
			importutil.AddGearReview(&result.Review, row.label(ctx, params, part.ActivityID), part.Status, gearOpen, gear)
		}
	case part.ActivityResult == nil:
		reportShared(ctx, params, result, tracker, row, p.storedID(), false)
	default:
		rowOutcome{
			activityID: part.ActivityID, status: part.Status, created: part.StartedOrResumed(), idTaken: part.IDTaken, editsKept: part.EditsKept,
			plan: p.plans[i].plan, gear: gear, gearOpen: gearOpen,
		}.report(ctx, params, result, tracker, row)
	}
}

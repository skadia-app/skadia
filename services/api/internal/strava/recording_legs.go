package strava

import (
	"bytes"
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// legStartTolerances are how far the start of a row can be from that of its
// leg. The first one separates legs that follow each other within a minute.
var legStartTolerances = []time.Duration{5 * time.Second, time.Minute}

// matchLegs returns for each session of a recording the row that stands for it,
// as an index into rows, or -1. rows are all rows of the recording, by start.
// Row and session belong together if they start at the same time and neither has
// another partner. The last row without one can also be a leg that was cut at
// its start.
func matchLegs(rows []exportRow, sessions []*model.ActivityData) []int {
	legs := slices.Repeat([]int{-1}, len(sessions))
	var open []int
	for i, row := range rows {
		sameID := func(other exportRow) bool { return other.id == row.id && other.index != row.index }
		if row.id != 0 && !row.start.IsZero() && !slices.ContainsFunc(rows, sameID) && !row.coversAll(sessions) {
			open = append(open, i)
		}
	}
	if len(rows) < 2 {
		return legs // the row describes the recording
	}
	// match pairs what fits only each other.
	match := func(fits func(row exportRow, session *model.ActivityData) bool) {
		partners := func(i int) (free []int) {
			for leg, session := range sessions {
				if legs[leg] < 0 && fits(rows[i], session) {
					free = append(free, leg)
				}
			}
			return free
		}
		wanted := map[int][]int{} // the rows that fit each leg
		for _, i := range open {
			for _, leg := range partners(i) {
				wanted[leg] = append(wanted[leg], i)
			}
		}
		pairs := map[int]int{}
		for _, i := range open {
			if free := partners(i); len(free) == 1 && len(wanted[free[0]]) == 1 {
				pairs[free[0]] = i
			}
		}
		for leg, i := range pairs {
			legs[leg] = i
		}
		open = slices.DeleteFunc(open, func(i int) bool { return slices.Contains(legs, i) })
	}
	for _, tolerance := range legStartTolerances {
		match(func(row exportRow, session *model.ActivityData) bool {
			first, _ := recordedRange([]*model.ActivityData{session})
			return min(row.start.Sub(first).Abs(), row.start.Sub(session.StartedAt).Abs()) <= tolerance
		})
	}
	if len(open) == 1 {
		match(func(row exportRow, session *model.ActivityData) bool {
			return row.elapsed > 0 && row.within(recordedRange([]*model.ActivityData{session}))
		})
	}
	return legs
}

// coversAll reports whether the row stands for the whole recording. If a single
// leg is almost as long, the closer one counts.
func (r exportRow) coversAll(sessions []*model.ActivityData) bool {
	off := func(sessions ...*model.ActivityData) time.Duration {
		first, last := recordedRange(sessions)
		return r.start.Sub(first).Abs() + r.end().Sub(last).Abs()
	}
	first, last := recordedRange(sessions)
	return r.start.Sub(first) <= edgeTolerance && last.Sub(r.end()) <= edgeTolerance &&
		!slices.ContainsFunc(sessions, func(leg *model.ActivityData) bool { return off(leg) < off(sessions...) })
}

// describeLeg adds what the row says about a leg to its data.
func (a rowActivity) describeLeg(leg *model.ActivityData, row exportRow, plan recordingPlan) importer.RecordingLeg {
	if a.data == nil {
		return importer.RecordingLeg{} // the row fails when its turn comes
	}
	described := importer.RecordingLeg{StravaActivityID: row.id}
	if plan.trim != nil {
		described.Trim, leg.Reported = plan.trim.window(), reportedDuring(a.data, plan.trim)
	}
	leg.Title, leg.Description = a.data.Title, a.data.Description
	leg.IsCommute = leg.IsCommute || a.data.IsCommute
	if a.data.SportType != "multisport" {
		described.PlatformSport = reportedSport(a.data)
	}
	a.settleSport(described.PlatformSport, leg)
	a.gear.assignTo(leg)
	return described
}

// legImport is an imported recording with several sports. Rows of the export
// stand for its legs or for the recording as a whole.
type legImport struct {
	*importer.MultisportResult
	legs     map[int]int         // by index of the row
	plans    []recordingPlan     // of each leg
	gear     []model.GearOutcome // of each leg
	single   int                 // the row for a recording stored as one activity
	whole    int                 // the row for the recording as a whole, or -1
	gearOpen bool                // of the recording as a whole
}

// recordingFile is a decompressed file of the export.
type recordingFile struct {
	content    []byte
	hash, name string
}

// importLegs imports a FIT file with several sports. shared are all rows of the
// recording, by start. The first import creates all legs, so it takes the
// details of all rows, whatever row it is made for. failure tells why the
// account has no import if there is an error.
func (r *activityRows) importLegs(ctx context.Context, params ImportParams, account importutil.AccountGear, file recordingFile, sessions []*model.ActivityData, shared []exportRow) (imported *legImport, failure string, err error) {
	l := &legImport{legs: map[int]int{}, plans: make([]recordingPlan, len(sessions)), single: shared[0].index, whole: -1}
	meta := importer.ImportMetadata{
		SourcePlatform: "strava", ConflictStrategy: params.Options.ConflictStrategy, PreserveExistingSport: true,
		Legs: make([]importer.RecordingLeg, len(sessions)),
	}
	for _, session := range sessions {
		if session.Source == "" {
			session.Source = "Strava"
		}
	}
	for leg, i := range matchLegs(shared, sessions) {
		if i >= 0 {
			row := shared[i]
			l.legs[row.index], l.plans[leg] = leg, planRecording(row, []exportRow{row}, sessions[leg])
			meta.Legs[leg] = r.activity(row.index).describeLeg(sessions[leg], row, l.plans[leg])
		}
	}
	r.describeRecording(l, &meta, account, sessions, shared)
	if l.whole >= 0 {
		l.single = l.whole
	}
	// Stored only once the import is known to need the file.
	failure = importutil.FailedEntryNotSaved
	if params.ShadowFS != nil {
		meta.StoreOriginal = func(ctx context.Context) (string, error) {
			rec, err := params.ShadowFS.Put(ctx, shadowfs.FileEntry{
				UserID:      params.UserID,
				FileType:    "activity",
				ContentType: "application/octet-stream",
				FileName:    file.name,
				SizeBytes:   int64(len(file.content)),
				FileHash:    file.hash,
				Tags:        shadowfs.ActivitySchemaTags(importer.MultisportActivitySchemaTagsInput("fit", "strava", sessions)),
			}, bytes.NewReader(file.content))
			if err != nil {
				failure = importutil.FailedFileNotStored
				return "", err
			}
			return rec.ID, nil
		}
	}
	l.MultisportResult, err = params.ImportService.ProcessMultisport(ctx, params.UserID, sessions, file.content, file.hash, "", "fit", file.name, meta)
	if err != nil {
		return nil, failure, err
	}
	for _, session := range sessions {
		l.gear = append(l.gear, session.ImportGearOutcome)
	}
	return l, "", nil
}

// describeRecording adds what the rows without a leg say. The recording takes
// the ID of the one that covers it, or of the first one if no row has a leg.
func (r *activityRows) describeRecording(l *legImport, meta *importer.ImportMetadata, account importutil.AccountGear, sessions []*model.ActivityData, shared []exportRow) {
	covered := false
	for _, row := range shared {
		if _, isLeg := l.legs[row.index]; isLeg {
			continue
		}
		activity := r.activity(row.index)
		if activity.data == nil {
			continue // the row fails when its turn comes
		}
		covers := len(shared) == 1 || row.coversAll(sessions)
		if covers && !covered || l.whole < 0 && len(l.legs) == 0 {
			l.whole, meta.StravaActivityID, covered = row.index, row.id, covers
			if covers {
				meta.RecordingTitle, meta.RecordingDescription = activity.data.Title, activity.data.Description
			}
		}
		if len(shared) == 1 {
			for _, session := range sessions {
				session.IsCommute = session.IsCommute || activity.data.IsCommute
			}
		}
		named := activity.gear.named()
		if len(named) == 0 {
			l.gearOpen = l.gearOpen || activity.gear.open
			continue
		}
		// Gear that fits no leg belongs to the recording as a whole.
		certain := activity.gear.id != ""
		rest, open := importer.AssignRecordedGear(sessions, account.Select(named), certain, r.canAsk)
		if certain {
			meta.ImportGearIDs = append(meta.ImportGearIDs, rest...)
		} else {
			meta.ImportGearCandidates = append(meta.ImportGearCandidates, rest...)
			open = open || len(rest) > 0 && !r.canAsk
		}
		l.gearOpen = l.gearOpen || open
	}
}

// report counts one row of the recording and tells the account about it.
func (l *legImport) report(ctx context.Context, params ImportParams, result *ImportResult, tracker *database.ImportTracker, row exportRow, gearOpen bool) {
	created := l.ParentCreated || l.Completed
	activityID, status, taken, gear := l.ParentID, l.Status, l.IDTaken, l.Gear
	var plan recordingPlan
	leg, own := l.legs[row.index]
	switch {
	case l.Unsplit:
		own = row.index == l.single
	case own && len(l.Children) == 0: // the stored recording was left alone
	case own:
		child := l.Children[leg]
		plan = l.plans[leg]
		created = created || child.StartedOrResumed()
		activityID, status, taken, gear = child.ActivityID, child.Status, child.IDTaken, l.gear[leg]
	default:
		own, gearOpen = row.index == l.whole, l.gearOpen
	}
	label := row.label(ctx, params, activityID)
	if !own {
		result.Skipped++
		tracker.SharedRecording(true)
		tracker.Skipped(ctx, "duplicate", &activityID)
		if created {
			importutil.AddReview(&result.Review, importutil.ReviewSameRecording, label())
		}
		return
	}
	tracker.KeptEdits(l.EditsKept)
	importutil.AddEditsReview(&result.Review, label, l.EditsKept)
	importutil.AddGearReview(&result.Review, label, status, gearOpen, gear)
	var warning error
	if taken {
		warning = importdiag.ErrIDTaken
	}
	if created {
		result.Imported++
		// The result tells it once, as a repeated import would only say it again.
		warning = cmp.Or(plan.tell(ctx, params, result, row, nil), warning)
		if taken {
			importutil.AddReview(&result.Review, importutil.ReviewIDTaken, label())
		}
	} else {
		result.Skipped++ // counts as "not newly created" for import stats
		if status == "skipped" && !taken {
			tracker.Skipped(ctx, "duplicate", &activityID)
			return
		}
	}
	tracker.CompletedWithWarning(ctx, activityID, warning)
}

package importer

import (
	"context"
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// PlatformSport is the sport a connected service reports for a recording. The
// same rule applies to every service:
//   - Less detail is no contradiction. A recording without a specific sport
//     takes over the reported one, and a missing subtype and set modifiers are
//     filled in.
//   - Only two different disciplines or subtypes contradict each other. The
//     user is asked, and until then the recorded sport stays, or the reported
//     one if Corrects is set.
//   - A sport the user has chosen is neither changed nor questioned.
//
// Call Apply before the import and pass the value on in ImportMetadata.
type PlatformSport struct {
	Source   string // "garmin" | "strava" | "komoot"
	Reported SportSnapshot
	// Corrects lets the reported sport win a contradiction.
	Corrects bool
	// AlsoCovers is a further sport the service files under the reported one.
	AlsoCovers string
	// SummaryFormat is the original format of activities the service describes
	// without a recording.
	SummaryFormat string

	recorded SportSnapshot // as parsed, before Apply
	format   string
}

// Contradicts reports whether s is a different discipline than the reported one.
func (p *PlatformSport) Contradicts(s SportSnapshot) bool {
	return (p.AlsoCovers == "" || s.Sport != p.AlsoCovers) && contradict(p.Reported, s)
}

func contradict(a, b SportSnapshot) bool {
	if !a.IsSpecific() || !b.IsSpecific() {
		return false
	}
	if a.broaderThan(b) || b.broaderThan(a) {
		return false
	}
	a, b = a.discipline(), b.discipline()
	if a.Sport == b.Sport && !a.SubTypesDiffer(b) {
		return false
	}
	return !a.broaderThan(b) && !b.broaderThan(a)
}

// broaderThan reports whether other names the same sport in more detail.
func (s SportSnapshot) broaderThan(other SportSnapshot) bool {
	if s.Sport == other.Sport {
		return !s.HasSubType() && other.HasSubType() || sport.IsSubTypeRefinement(s.Sport, s.SubType, other.SubType)
	}
	return !s.HasSubType() && sport.IsRefinement(s.Sport, other.Sport)
}

// ContradictsRecording is Contradicts for the recorded sport.
func (p *PlatformSport) ContradictsRecording() bool {
	return p.Contradicts(p.recorded)
}

// discipline rewrites tuples that name the same discipline in a different way,
// so that they compare equal.
func (s SportSnapshot) discipline() SportSnapshot {
	switch {
	case s.Sport == "alpine_skiing" && s.SubType == "backcountry":
		s.Sport, s.SubType = "backcountry_skiing", ""
	case s.Sport == "fitness_equipment" && s.SubType == "indoor_rowing":
		s.Sport = "rowing"
	}
	return s
}

// reconcile returns the sport an activity with sport s has under the rule.
func (p *PlatformSport) reconcile(s SportSnapshot) SportSnapshot {
	contradiction := p.Contradicts(s)
	switch {
	case contradiction && !p.Corrects:
		return s
	case contradiction && s.Sport != p.Reported.Sport:
		// The other settings belong to the wrong sport. The positions of a
		// virtual activity stay virtual, and a machine stands indoors.
		corrected := p.Reported
		corrected.IsVirtual = corrected.IsVirtual || s.IsVirtual
		corrected.IsIndoor = corrected.IsIndoor || s.IsIndoor && s.Sport == "fitness_equipment" && sport.HasIndoorForm(corrected.Sport)
		return corrected
	case contradiction:
		s.SubType = p.Reported.SubType
	case sport.IsUnspecified(s.Sport) || s.broaderThan(p.Reported):
		s.Sport, s.SubType = p.Reported.Sport, p.Reported.SubType
	case s.Sport != p.Reported.Sport:
		return s
	}
	s.IsElectric = s.IsElectric || p.Reported.IsElectric
	s.IsIndoor = s.IsIndoor || p.Reported.IsIndoor
	s.IsVirtual = s.IsVirtual || p.Reported.IsVirtual
	return s
}

// Apply reconciles the recorded sport in data with the reported one. The
// moving time follows a changed sport, so data needs its file format.
func (p *PlatformSport) Apply(data *model.ActivityData) {
	if p == nil {
		return
	}
	p.recorded, p.format = SportSnapshotOf(data), data.FileFormat
	final := p.reconcile(p.recorded)
	changed := final.Sport != data.SportType || final.SubType != data.SubType
	data.SportType, data.SubType = final.Sport, final.SubType
	data.IsElectric, data.IsIndoor, data.IsVirtual = final.IsElectric, final.IsIndoor, final.IsVirtual
	if changed {
		activityutil.RecomputeMovingTimeForSport(data, data.SportType, data.SubType)
	}
}

// sportComparison is what the reported sport of an activity is compared with
// and the sport the activity gets.
type sportComparison struct {
	conflict SportConflict // the question, if both sides contradict each other
	final    SportSnapshot
	open     *model.SportConflictMeta // unanswered correction by the same service
	// takenOver is set if the activity has no sport of its own to compare.
	takenOver bool
	// follows is set if the stored sport gives way to the recorded one.
	follows bool
}

func (p *PlatformSport) compare(stored *model.Activity, data *model.ActivityData, replaces bool) sportComparison {
	c := sportComparison{
		conflict:  SportConflict{PlatformSource: p.Source, Platform: p.Reported, FileSource: p.format, File: p.recorded},
		final:     SportSnapshotOf(data),
		takenOver: true,
	}
	// A stored activity keeps its sport, so there the reported one is compared
	// with it, unless this import brings the sport or subtype.
	if stored != nil && !createdBy(stored, data) {
		c.open = p.openCorrection(stored)
		current, source := p.comparedSport(stored, c.open)
		if c.follows = p.comparesRecording(stored, data, c.open != nil, replaces); c.follows {
			current, source = p.recorded, p.format
		}
		c.takenOver = sport.IsUnspecified(current.Sport) ||
			(current.Sport == p.recorded.Sport && !current.HasSubType() && p.recorded.HasSubType())
		if !c.takenOver {
			c.conflict.File = current
			if source != "" {
				c.conflict.FileSource = source
			}
		}
		c.final = p.reconcile(current).keepModifiers(stored, c.open)
	}
	if replaces && p.ContradictsRecording() && (p.Corrects || !p.Contradicts(c.conflict.File)) {
		// The new recording is what the activity is measured by from now on.
		c.conflict.File, c.conflict.FileSource = p.recorded, p.format
	}
	return c
}

// settleSport asks the user about contradicting sports and, if the reported
// one wins, corrects the activity. stored is the activity before this import,
// nil if the import has just created it. replaces is set if the recording is
// about to take the place of the stored one. It reports whether the activity
// has changed.
func (s *Service) settleSport(ctx context.Context, userID, activityID string, stored *model.Activity, data *model.ActivityData, meta ImportMetadata, replaces bool) (bool, error) {
	p := meta.PlatformSport
	if p == nil || stored != nil && p.sportChosen(stored) {
		return false, nil
	}
	c := p.compare(stored, data, replaces)
	final := c.final.correction()
	if stored != nil && !replaces && !isDifferentFile(stored, data) {
		final.Recording = data
	}
	settle := s.DB.SettleReportedSport
	if p.Contradicts(c.conflict.File) {
		if c.open != nil && !replaces && platformSide(c.open) == p.Reported && fileSide(c.open) == c.conflict.File {
			return false, nil // nothing new since the question was asked
		}
		settle = s.DB.ReportSportConflict
		if c.takenOver || replaces {
			final.ParsedSportType, final.ParsedSubType = p.recorded.Sport, p.recorded.SubType
		}
		// Parsing the new recording again must not undo a sport it contradicts.
		keeps := replaces && !c.takenOver && contradict(p.recorded, c.final)
		if !p.Corrects && !keeps {
			final = nil
		}
		if final == nil && stored != nil && stored.SportConflictMeta != nil {
			return false, nil // the user is already being asked
		}
	} else {
		if c.open == nil && !c.follows {
			return false, nil
		}
		// Less detail than before is no reason to change the sport.
		if current, _ := StoredSport(stored); c.open == nil && !contradict(current, c.final) {
			return false, nil
		}
		// The reference names another sport if a rule had changed the stored one.
		if c.open == nil || replaces || stored.ParsedSportType != nil && *stored.ParsedSportType == c.final.Sport {
			final.ParsedSportType, final.ParsedSubType = c.final.Sport, c.final.SubType
		}
	}
	changed, err := settle(ctx, userID, activityID, c.conflict.metadata(activityID), final)
	if err != nil {
		if changed {
			s.reconcileStoredActivity(ctx, stored)
		}
		return changed, fmt.Errorf("settle %s sport: %w", p.Source, err)
	}
	return changed, nil
}

// settleAndEnrich settles the sport of a stored activity that keeps its
// recording and adds what it lacks. It reports whether the activity has changed.
func (s *Service) settleAndEnrich(ctx context.Context, userID string, stored *model.Activity, data *model.ActivityData, meta ImportMetadata) (bool, error) {
	corrected, err := s.settleSport(ctx, userID, stored.ID, stored, data, meta, false)
	if err != nil {
		return corrected, err
	}
	enriched, err := s.enrichStoredActivity(ctx, stored, data, meta.PreserveExistingSport)
	if err != nil && corrected && !enriched {
		s.reconcileStoredActivity(ctx, stored)
	}
	return corrected || enriched, err
}

// openCorrection returns the question of a correction by the same service that
// the user has not answered yet.
func (p *PlatformSport) openCorrection(stored *model.Activity) *model.SportConflictMeta {
	if q := stored.SportConflictMeta; p.Corrects && q != nil && q.Corrected && q.PlatformSource == p.Source {
		return q
	}
	return nil
}

// sportChosen reports whether the stored sport counts as chosen by the user. An
// open correction does not, but only a correcting service can replace it.
func (p *PlatformSport) sportChosen(stored *model.Activity) bool {
	return stored.SportTypeIsManual && (!p.Corrects || stored.SportConflictMeta == nil || !stored.SportConflictMeta.Corrected)
}

// sportAsImported reports whether neither the user nor a rule has changed the
// sport since it was imported.
func sportAsImported(stored *model.Activity) bool {
	if stored.SportTypeIsManual {
		return true // an open correction, see sportChosen
	}
	current, _ := StoredSport(stored)
	subType := ""
	if stored.ParsedSubType != nil {
		subType = *stored.ParsedSubType
	}
	return stored.ParsedSportType != nil && *stored.ParsedSportType == current.Sport &&
		sport.CanonicalSubTypeID(subType) == sport.CanonicalSubTypeID(current.SubType)
}

// comparedSport returns the sport of a stored activity that the reported one
// is compared with, and its source. While a correction by the same service is
// open, that is the sport from before the correction.
func (p *PlatformSport) comparedSport(stored *model.Activity, open *model.SportConflictMeta) (SportSnapshot, string) {
	if open != nil {
		return fileSide(open), open.FileSource
	}
	current, source := StoredSport(stored)
	if source == p.Source {
		// The service cannot contradict itself.
		source = ""
		if stored.OriginalFileFormat != nil {
			source = *stored.OriginalFileFormat
		}
	}
	return current, source
}

// comparesRecording reports whether a correcting service is compared with the
// recorded sport instead of the stored one. That needs the recording the
// activity is measured by, and a stored sport that says nothing of its own: it
// is an earlier report of the same service, or neither the recording nor the
// service supports it any longer.
func (p *PlatformSport) comparesRecording(stored *model.Activity, data *model.ActivityData, open, replaces bool) bool {
	if open {
		return replaces
	}
	if !p.Corrects || !sportAsImported(stored) || !replaces && !p.measures(stored, data) {
		return false
	}
	if slices.Equal(linkedServices(stored), []string{p.Source}) {
		return true
	}
	current, _ := StoredSport(stored)
	return contradict(current, p.recorded) && p.Contradicts(current)
}

// measures reports whether data comes from the original of the activity. An
// activity stored from a summary has no recording that could say otherwise.
func (p *PlatformSport) measures(stored *model.Activity, data *model.ActivityData) bool {
	return !isDifferentFile(stored, data) ||
		p.SummaryFormat != "" && stored.OriginalFileFormat != nil && *stored.OriginalFileFormat == p.SummaryFormat
}

// keepModifiers keeps modifiers that have been changed while a correction was
// open, and otherwise those of a sport that stays. The positions of a virtual
// activity stay virtual with any sport.
func (s SportSnapshot) keepModifiers(stored *model.Activity, open *model.SportConflictMeta) SportSnapshot {
	current, _ := StoredSport(stored)
	if open != nil {
		written := (&PlatformSport{Reported: platformSide(open), Corrects: true}).reconcile(fileSide(open))
		keep := func(modifier *bool, now, before bool) {
			if now != before {
				*modifier = now
			}
		}
		keep(&s.IsElectric, current.IsElectric, written.IsElectric)
		keep(&s.IsIndoor, current.IsIndoor, written.IsIndoor)
		keep(&s.IsVirtual, current.IsVirtual, written.IsVirtual)
		return s
	}
	if s.Sport == current.Sport {
		s.IsElectric = s.IsElectric || current.IsElectric
		s.IsIndoor = s.IsIndoor || current.IsIndoor
	}
	s.IsVirtual = s.IsVirtual || current.IsVirtual
	return s
}

func (s SportSnapshot) correction() *database.SportCorrection {
	return &database.SportCorrection{
		SportType: s.Sport, SubType: s.SubType,
		IsElectric: s.IsElectric, IsIndoor: s.IsIndoor, IsVirtual: s.IsVirtual,
	}
}

// createdBy reports whether an interrupted import of the same recording
// created the activity with the sport of data.
func createdBy(stored *model.Activity, data *model.ActivityData) bool {
	if stored.ImportPendingHash == nil || *stored.ImportPendingHash != data.FileHash {
		return false
	}
	current, _ := StoredSport(stored)
	return current == SportSnapshotOf(data)
}

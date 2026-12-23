package importer

import (
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// SportSnapshot is the sport one source reports for an activity.
type SportSnapshot struct {
	Sport      string
	SubType    string
	IsElectric bool
	IsIndoor   bool
	IsVirtual  bool
}

// SportSnapshotOf returns the sport currently set on parsed activity data.
func SportSnapshotOf(data *model.ActivityData) SportSnapshot {
	return SportSnapshot{
		Sport:      data.SportType,
		SubType:    data.SubType,
		IsElectric: data.IsElectric,
		IsIndoor:   data.IsIndoor,
		IsVirtual:  data.IsVirtual,
	}
}

// StoredSport returns the sport of a stored activity and the service or file
// format it came from, empty if unknown.
func StoredSport(a *model.Activity) (SportSnapshot, string) {
	stored := SportSnapshot{Sport: a.SportType, IsElectric: a.IsElectric, IsIndoor: a.IsIndoor, IsVirtual: a.IsVirtual}
	if a.SubType != nil {
		stored.SubType = *a.SubType
	}
	switch {
	case a.StravaActivityID != nil:
		return stored, "strava"
	case a.KomootTourID != nil:
		return stored, "komoot"
	case a.OriginalFileFormat != nil:
		return stored, *a.OriginalFileFormat
	}
	return stored, ""
}

// linkedServices returns the connected services that know a stored activity.
func linkedServices(a *model.Activity) []string {
	var services []string
	if a.GarminActivityID != nil {
		services = append(services, "garmin")
	}
	if a.StravaActivityID != nil {
		services = append(services, "strava")
	}
	if a.KomootTourID != nil {
		services = append(services, "komoot")
	}
	return services
}

// IsSpecific reports whether the snapshot names a single known sport.
func (s SportSnapshot) IsSpecific() bool {
	return !sport.IsUnspecified(s.Sport) && s.Sport != "multisport"
}

// SubTypesDiffer reports whether both sources name a specific subtype and the
// two are not the same.
func (s SportSnapshot) SubTypesDiffer(other SportSnapshot) bool {
	return s.HasSubType() && other.HasSubType() && s.SubType != other.SubType
}

// HasSubType reports whether the subtype says more than the sport.
func (s SportSnapshot) HasSubType() bool {
	return sport.CanonicalSubTypeID(s.SubType) != ""
}

// SportConflict is the question which of two reported sports an activity has.
type SportConflict struct {
	PlatformSource string // connected service that reported Platform
	Platform       SportSnapshot
	FileSource     string // file format or service that reported File
	File           SportSnapshot
}

func fileSide(q *model.SportConflictMeta) SportSnapshot {
	return SportSnapshot{
		Sport: q.FileSport, SubType: q.FileSubType,
		IsElectric: q.FileIsElectric, IsIndoor: q.FileIsIndoor, IsVirtual: q.FileIsVirtual,
	}
}

func platformSide(q *model.SportConflictMeta) SportSnapshot {
	return SportSnapshot{
		Sport: q.PlatformSport, SubType: q.PlatformSubType,
		IsElectric: q.PlatformIsElectric, IsIndoor: q.PlatformIsIndoor, IsVirtual: q.PlatformIsVirtual,
	}
}

func (c SportConflict) metadata(activityID string) map[string]any {
	return map[string]any{
		"activity_id":          activityID,
		"file_sport":           c.File.Sport,
		"file_sub_type":        c.File.SubType,
		"file_is_electric":     c.File.IsElectric,
		"file_is_indoor":       c.File.IsIndoor,
		"file_is_virtual":      c.File.IsVirtual,
		"file_source":          c.FileSource,
		"platform_sport":       c.Platform.Sport,
		"platform_sub_type":    c.Platform.SubType,
		"platform_is_electric": c.Platform.IsElectric,
		"platform_is_indoor":   c.Platform.IsIndoor,
		"platform_is_virtual":  c.Platform.IsVirtual,
		"platform_source":      c.PlatformSource,
	}
}

// normalized returns the snapshot with the current name of the sport and the
// modifiers the subtype implies. ok is false if the sport is not known.
func (s SportSnapshot) normalized() (snapshot SportSnapshot, ok bool) {
	if s.Sport == "" {
		return SportSnapshot{}, false
	}
	tuple, implied, err := sport.NormalizeSportTupleForImport(s.Sport, s.SubType)
	if err != nil {
		return SportSnapshot{}, false
	}
	set := func(modifier, implied *bool) {
		*modifier = *modifier || implied != nil && *implied
	}
	s.Sport, s.SubType = tuple.SportType, tuple.SubType
	set(&s.IsElectric, implied.IsElectric)
	set(&s.IsIndoor, implied.IsIndoor)
	set(&s.IsVirtual, implied.IsVirtual)
	return s, true
}

// SportQuestionsSettled reports whether none of the stored questions about the
// sport of an activity would be asked today: at least one side of each names a
// specific sport, both sides agree with each other and with the activity, the
// activity has every detail they name and no setting that neither of them
// names. Such questions can be closed without losing anything.
func SportQuestionsSettled(questions []*model.SportConflictMeta, activity *model.ActivitySummary) bool {
	for _, question := range questions {
		if !sportQuestionSettled(question, activity) {
			return false
		}
	}
	return len(questions) > 0
}

// namesModifierMissingIn reports whether the source s names a modifier that
// current lacks. The default of a broad sport, such as indoor for training, says
// nothing about a more specific one; only a machine always stands indoors.
func (s SportSnapshot) namesModifierMissingIn(current SportSnapshot) bool {
	named := s
	if s.Sport != current.Sport && s.Sport != "fitness_equipment" && s.broaderThan(current) {
		implied, _ := SportSnapshot{Sport: s.Sport}.normalized()
		named.IsElectric = s.IsElectric && !implied.IsElectric
		named.IsIndoor = s.IsIndoor && !implied.IsIndoor
		named.IsVirtual = s.IsVirtual && !implied.IsVirtual
	}
	return named.IsElectric && !current.IsElectric ||
		named.IsIndoor && !current.IsIndoor ||
		named.IsVirtual && !current.IsVirtual
}

func sportQuestionSettled(question *model.SportConflictMeta, activity *model.ActivitySummary) bool {
	if question == nil {
		return false
	}
	platform, platformOK := platformSide(question).normalized()
	file, fileOK := fileSide(question).normalized()
	current := SportSnapshot{
		Sport: activity.SportType, IsElectric: activity.IsElectric, IsIndoor: activity.IsIndoor, IsVirtual: activity.IsVirtual,
	}
	if activity.SubType != nil {
		current.SubType = sport.CanonicalSubTypeID(*activity.SubType)
	}
	if !platformOK || !fileOK || !current.IsSpecific() || !platform.IsSpecific() && !file.IsSpecific() || contradict(platform, file) {
		return false
	}
	if current.IsElectric && !platform.IsElectric && !file.IsElectric ||
		current.IsIndoor && !platform.IsIndoor && !file.IsIndoor ||
		current.IsVirtual && !platform.IsVirtual && !file.IsVirtual {
		return false
	}
	for _, side := range []SportSnapshot{platform, file} {
		reported := &PlatformSport{Reported: side}
		if reported.Contradicts(current) || reported.reconcile(current) != current || side.namesModifierMissingIn(current) {
			return false
		}
	}
	return true
}

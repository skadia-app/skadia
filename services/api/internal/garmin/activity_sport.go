package garmin

import (
	"context"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// resolveGarminPlatformSport maps Garmin Connect's activity type. Types that
// name no specific sport are not resolved.
func resolveGarminPlatformSport(rawActivityType string) (importer.SportSnapshot, bool) {
	normalized := strings.ToLower(strings.TrimSpace(rawActivityType))
	for _, raw := range []string{normalized, strings.TrimSuffix(normalized, "_v2")} {
		resolved, err := sport.ResolveSport(sport.ResolveInput{Source: sport.SourceGarminCourse, RawSport: raw})
		if err != nil || !resolved.Resolved {
			continue
		}
		if sport.IsUnspecified(resolved.Tuple.SportType) || resolved.Tuple.SportType == "multisport" {
			break
		}
		modifiers := sport.ApplyModifierPatch(sport.ModifierValues{}, resolved.Patch)
		return importer.SportSnapshot{
			Sport:      resolved.Tuple.SportType,
			SubType:    resolved.Tuple.SubType,
			IsElectric: modifiers.IsElectric,
			IsIndoor:   modifiers.IsIndoor,
			IsVirtual:  modifiers.IsVirtual,
		}, true
	}
	return importer.SportSnapshot{}, false
}

// equivalentGarminSport rewrites tuples that name the same discipline in a
// different way, so that they compare equal.
func equivalentGarminSport(s importer.SportSnapshot) importer.SportSnapshot {
	switch {
	case s.Sport == "alpine_skiing" && s.SubType == "backcountry":
		s.Sport, s.SubType = "backcountry_skiing", ""
	case s.Sport == "fitness_equipment" && s.SubType == "indoor_rowing":
		s.Sport = "rowing"
	}
	return s
}

// platformSport is the sport Garmin Connect reports for an imported recording.
type platformSport struct {
	platform importer.SportSnapshot
	file     importer.SportSnapshot // as recorded, before applyPlatformSport
	// Garmin Connect groups skiing and snowboarding in some types. A recorded
	// snowboard activity does not contradict those.
	snowboarding bool
}

// contradicts reports whether s names a different discipline than Garmin
// Connect. Less detail on either side, such as a missing subtype or electric
// setting, is no contradiction.
func (p *platformSport) contradicts(s importer.SportSnapshot) bool {
	if sport.IsUnspecified(s.Sport) || s.Sport == "multisport" || (p.snowboarding && s.Sport == "snowboarding") {
		return false
	}
	reported, s := equivalentGarminSport(p.platform), equivalentGarminSport(s)
	return reported.Sport != s.Sport || reported.SubTypesDiffer(s)
}

// applyPlatformSport completes the recorded sport with the one Garmin Connect
// reports and returns nil if that names no specific sport:
//   - A recording without a specific sport takes over the reported one.
//   - For the same sport, a missing subtype and set modifiers are taken over.
//   - A different sport or subtype keeps the recorded one, see queueConflict.
func applyPlatformSport(data *model.ActivityData, rawActivityType string) *platformSport {
	platform, ok := resolveGarminPlatformSport(rawActivityType)
	if !ok {
		return nil
	}
	report := &platformSport{
		platform:     platform,
		file:         importer.SportSnapshotOf(data),
		snowboarding: strings.Contains(strings.ToLower(rawActivityType), "skiing_snowboarding"),
	}
	broad := sport.IsUnspecified(report.file.Sport)
	if !broad && (platform.Sport != report.file.Sport || report.contradicts(report.file)) {
		return report
	}
	if broad || (!report.file.HasSubType() && platform.HasSubType()) {
		data.SportType, data.SubType = platform.Sport, platform.SubType
		activityutil.RecomputeMovingTimeForSport(data, data.SportType, data.SubType)
	}
	data.IsElectric = data.IsElectric || platform.IsElectric
	data.IsIndoor = data.IsIndoor || platform.IsIndoor
	data.IsVirtual = data.IsVirtual || platform.IsVirtual
	return report
}

// queueConflict asks the user when the sports disagree. An activity that was
// already stored keeps its sport, so there the reported sport is compared with
// the stored one, unless the import has just filled in the sport or subtype of
// the recording. A sport the user has chosen is not questioned, and neither are
// existing activities the import was told to skip.
func (p *platformSport) queueConflict(ctx context.Context, params ImportParams, activity *importer.ActivityResult, fileFormat string) error {
	if p == nil {
		return nil
	}
	conflict := importer.SportConflict{PlatformSource: "garmin", Platform: p.platform, FileSource: fileFormat, File: p.file}
	if activity.Stored != nil {
		if activity.Stored.SportTypeIsManual || params.Options.ConflictStrategy == importer.StrategySkip {
			return nil
		}
		stored, source := importer.StoredSport(activity.Stored)
		filledIn := sport.IsUnspecified(stored.Sport) ||
			(stored.Sport == p.file.Sport && !stored.HasSubType() && p.file.HasSubType())
		if !filledIn {
			conflict.File = stored
			if source != "" {
				conflict.FileSource = source
			}
		}
	}
	if !p.contradicts(conflict.File) {
		return nil
	}
	if err := importer.QueueSportConflict(ctx, params.DB, params.UserID, activity.ActivityID, conflict); err != nil {
		slog.Warn("garmin sport conflict: cannot queue", "activity_id", activity.ActivityID, "reason", importutil.LogReason(err))
		return err
	}
	return nil
}

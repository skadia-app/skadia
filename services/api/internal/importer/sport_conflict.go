package importer

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/database"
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

// DetailsDiffer reports whether two sources that agree on the sport name
// different specific subtypes or modifiers. A missing subtype is no difference.
func (s SportSnapshot) DetailsDiffer(other SportSnapshot) bool {
	if s.HasSubType() && other.HasSubType() && s.SubType != other.SubType {
		return true
	}
	return s.IsElectric != other.IsElectric || s.IsIndoor != other.IsIndoor || s.IsVirtual != other.IsVirtual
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

// QueueSportConflict adds the conflict to the user's import queue unless one is
// already pending for the activity.
func QueueSportConflict(ctx context.Context, db *database.DB, userID, activityID string, c SportConflict) error {
	return db.QueueSportConflict(ctx, userID, activityID, c.metadata(activityID))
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

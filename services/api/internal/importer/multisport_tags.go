package importer

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func ActivitySchemaTagsInputFromData(format, source string, data *model.ActivityData) shadowfs.ActivitySchemaTagsInput {
	input := shadowfs.ActivitySchemaTagsInput{
		Format: format,
		Source: source,
	}
	if data == nil {
		return input
	}
	input.StartedAt = data.StartedAt
	input.SportType = data.SportType
	input.SubType = data.SubType
	input.Title = data.Title
	input.DistanceM = data.DistanceM
	input.ElapsedTimeS = data.ElapsedTimeS
	input.ElevationGainM = data.ElevationGainM
	input.IsElectric = data.IsElectric
	input.IsIndoor = data.IsIndoor
	input.IsVirtual = data.IsVirtual
	input.IsCommute = data.IsCommute
	return input
}

func MultisportActivitySchemaTagsInput(format, source string, sessions []*model.ActivityData) shadowfs.ActivitySchemaTagsInput {
	input := shadowfs.ActivitySchemaTagsInput{
		Format:    format,
		Source:    source,
		SportType: "multisport",
		Title:     "Multisport",
	}
	var windows []activitytime.Window
	for _, session := range sessions {
		if session == nil {
			continue
		}
		end := session.EndedAt
		if end.IsZero() {
			end = session.StartedAt.Add(time.Duration(session.ElapsedTimeS) * time.Second)
		}
		windows = append(windows, activitytime.Window{Start: session.StartedAt, End: end})
		input.DistanceM += session.DistanceM

		input.ElevationGainM += session.ElevationGainM
		input.IsElectric = input.IsElectric || session.IsElectric
		input.IsIndoor = input.IsIndoor || session.IsIndoor
		input.IsVirtual = input.IsVirtual || session.IsVirtual
	}
	w := activitytime.Union(windows)
	input.StartedAt = w.Start
	input.ElapsedTimeS = w.Elapsed()
	return input
}

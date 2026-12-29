package database

import (
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

type segmentTimelineVersion struct {
	ID           string
	ValidFromAt  *time.Time
	ValidUntilAt *time.Time
	ChangeNote   *string
	segmentLineSummary
	Reversed                        bool
	EligibilitySegmentType          string
	EligibilitySportGroup           string
	EligibilityAllowedPredicates    []byte
	EligibilityAllowedPredicatesSet bool
	EligibilityBidirectional        bool
	EligibilityElevationKind        string
	ClimbType                       string
	TerrainType                     string
	SegmentTypeMeta                 []byte
	FromRoutePublication            bool
}

type parsedSegmentVersionUpdate struct {
	hasStart  bool
	startAt   time.Time
	noteSet   bool
	noteValue *string
}

func parseSegmentVersionUpdate(update *model.SegmentVersionUpdate) (parsedSegmentVersionUpdate, error) {
	if update == nil {
		return parsedSegmentVersionUpdate{}, fmt.Errorf("%w: update body is required", ErrSegmentValidation)
	}
	var parsed parsedSegmentVersionUpdate
	if update.ValidFromDay.Set || update.TimeZone.Set {
		if !update.ValidFromDay.Set || !update.TimeZone.Set || update.ValidFromDay.Value == nil || update.TimeZone.Value == nil {
			return parsedSegmentVersionUpdate{}, fmt.Errorf("%w: valid_from_day and time_zone must be provided together", ErrSegmentValidation)
		}
		startAt, err := parseSegmentVersionDay(*update.ValidFromDay.Value, *update.TimeZone.Value)
		if err != nil {
			return parsedSegmentVersionUpdate{}, fmt.Errorf("%w: %w", ErrSegmentValidation, err)
		}
		parsed.hasStart = true
		parsed.startAt = startAt
	}
	if update.Note.Set {
		note, err := normalizeSegmentVersionNote(update.Note.Value, "note")
		if err != nil {
			return parsedSegmentVersionUpdate{}, err
		}
		parsed.noteSet = true
		parsed.noteValue = note
	}
	if !parsed.hasStart && !parsed.noteSet {
		return parsedSegmentVersionUpdate{}, fmt.Errorf("%w: valid_from_day or note is required", ErrSegmentValidation)
	}
	return parsed, nil
}

func validateSegmentVersionStartMove(target segmentTimelineVersion, prev *segmentTimelineVersion, newStart, now time.Time) error {
	if target.ValidFromAt == nil {
		return fmt.Errorf("%w: start date of the first version without a start date cannot be changed", ErrSegmentValidation)
	}
	if newStart.After(now) {
		return &SegmentVersionStartInvalidError{Reason: SegmentVersionStartFuture}
	}
	if prev != nil && prev.ValidFromAt != nil && !newStart.After(*prev.ValidFromAt) {
		return &SegmentVersionStartInvalidError{Reason: SegmentVersionStartNotAfterPrevious}
	}
	if target.ValidUntilAt != nil && !newStart.Before(*target.ValidUntilAt) {
		return &SegmentVersionStartInvalidError{Reason: SegmentVersionStartNotBeforeEnd}
	}
	return nil
}

func affectedVersionStartChangeInterval(oldStart, newStart time.Time, prev *segmentTimelineVersion) (time.Time, time.Time) {
	from := oldStart
	if newStart.Before(from) {
		from = newStart
	}
	if prev != nil && prev.ValidUntilAt != nil && prev.ValidUntilAt.Before(from) {
		from = *prev.ValidUntilAt
	}
	until := oldStart
	if newStart.After(until) {
		until = newStart
	}
	return from, until
}

func findSegmentVersionInTimeline(timeline []segmentTimelineVersion, versionID string) (segmentTimelineVersion, *segmentTimelineVersion, bool) {
	for i := range timeline {
		if timeline[i].ID == versionID {
			var prev *segmentTimelineVersion
			if i > 0 {
				prev = &timeline[i-1]
			}
			return timeline[i], prev, true
		}
	}
	return segmentTimelineVersion{}, nil, false
}

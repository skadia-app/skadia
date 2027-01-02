package importer

import (
	"context"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/photofile"
	"github.com/skadia-app/skadia/services/api/internal/phototour"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// photoSearch is what the search for the tour of a photo led to.
type photoSearch struct {
	// takenAt is what a question shows as the time of the photo. Without an
	// offset it is read in the time zone of the account.
	takenAt *time.Time
	found   *phototour.Candidate // nil if only the user can tell
	// suggested are the tours to offer to the user, the most likely one first.
	suggested []phototour.Candidate
}

// searchPhotoTour looks for the tour of a photo by its time and place. This is
// the same for uploads and imports; package phototour has the rules.
func (s *Service) searchPhotoTour(ctx context.Context, userID string, file photoFile) (photoSearch, error) {
	captured := file.own.TakenAt
	if captured == nil && file.source.TakenAt != nil {
		captured = &photofile.CaptureTime{Time: *file.source.TakenAt}
	}
	if captured == nil {
		return photoSearch{}, nil
	}
	candidates, err := s.photoTourCandidates(ctx, userID, *captured)
	if err != nil {
		return photoSearch{}, err
	}
	if err := s.measurePhotoDistances(ctx, userID, file, candidates); err != nil {
		return photoSearch{}, err
	}
	takenAt := captured.Time
	if captured.Local {
		zone, err := s.DB.AccountTimeZone(ctx, userID)
		if err != nil {
			return photoSearch{}, err
		}
		_, loc := timezone.Resolve(zone)
		takenAt, _ = timezone.ClockTimes(captured.Time, loc)
	}
	return photoSearch{takenAt: &takenAt, found: phototour.Choose(candidates), suggested: phototour.Suggest(candidates)}, nil
}

// photoTourCandidates returns all tours that the time of the photo can lead to
// and those nearly equal to them.
func (s *Service) photoTourCandidates(ctx context.Context, userID string, captured photofile.CaptureTime) ([]phototour.Candidate, error) {
	around := time.Duration(phototour.SuggestWithin)
	if captured.Local {
		around += 24 * time.Hour // No time zone is further from UTC.
	}
	tours, err := s.DB.PhotoToursDuring(ctx, userID, phototour.Range{From: captured.Time.Add(-around), Until: captured.Time.Add(around)})
	if err != nil {
		return nil, err
	}
	var candidates []phototour.Candidate
	add := func(tours []phototour.Tour) {
		for _, tour := range tours {
			if slices.ContainsFunc(candidates, func(c phototour.Candidate) bool { return c.Main.ID == tour.Main.ID }) {
				continue
			}
			at := captured.Time
			if captured.Local {
				at = tour.ReadClock(at)
			}
			candidates = append(candidates, phototour.Candidate{Tour: tour, At: at})
		}
	}
	add(tours)
	var starts []phototour.Range
	for _, c := range phototour.InTime(candidates) {
		starts = append(starts, c.NearlyEqualStarts())
	}
	if len(starts) == 0 {
		return candidates, nil
	}
	if tours, err = s.DB.PhotoToursStarted(ctx, userID, starts...); err != nil {
		return nil, err
	}
	add(tours)
	return candidates, nil
}

// measurePhotoDistances sets how far the candidates were from the place that
// the photo or its source states, as far as their tracks tell.
func (s *Service) measurePhotoDistances(ctx context.Context, userID string, file photoFile, candidates []phototour.Candidate) error {
	lat, lng, _ := file.place()
	if lat == nil {
		return nil
	}
	for i, c := range candidates {
		if c.Gap(c.At) > phototour.SuggestWithin {
			continue
		}
		places, err := s.DB.PhotoPlacesAround(ctx, userID, c.TrackIDs(), c.At, phototour.PlaceWithin)
		if err != nil {
			return err
		}
		for _, place := range places {
			if away := geo.DistanceHaversine(*lat, *lng, place.Lat, place.Lng); c.AwayM == nil || away < *c.AwayM {
				c.AwayM = &away
			}
		}
		candidates[i].AwayM = c.AwayM
	}
	return nil
}

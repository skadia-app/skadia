package routing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/paulmach/orb"
)

var (
	// ErrNoRouter means that this process has no routing graph loaded.
	ErrNoRouter = errors.New("no routing graph loaded")
	// ErrUnknownProfile means that no cost configuration exists for a profile.
	ErrUnknownProfile = errors.New("unknown routing profile")
	// ErrInvalidBand marks a time band whose nodes or limits are not usable
	// numbers. It is not the same as a band without an outline.
	ErrInvalidBand = errors.New("unusable numbers in time band")
)

// IsochroneRequest asks how far a profile gets from a start point. Minutes
// holds one or more time limits.
type IsochroneRequest struct {
	Lat, Lon float64
	Profile  string
	Minutes  []int
}

// IsochroneBand is the outline of the nodes reached within Minutes. Ring is
// nil when there are too few nodes for an outline. Err reports unusable
// numbers and does not remove the ring.
type IsochroneBand struct {
	Minutes int
	Ring    orb.Ring
	Err     error
}

// Isochrone is the result of one search. Bands run from the longest to the
// shortest time limit and are empty when no node was reached.
type Isochrone struct {
	Bands      []IsochroneBand
	Reachable  []ReachableNode
	MaxMinutes int
	Budget     float32
	Truncated  bool
}

// Isochrone runs one search on the graph loaded right now and outlines each
// time band. The time starts at the network node nearest to the start point.
func (m *GraphManager) Isochrone(ctx context.Context, req IsochroneRequest) (*Isochrone, error) {
	if m == nil {
		return nil, ErrNoRouter
	}
	router := m.UnifiedRouter()
	if router == nil {
		return nil, ErrNoRouter
	}
	return router.isochrone(ctx, req)
}

func (r *UnifiedRouter) isochrone(ctx context.Context, req IsochroneRequest) (*Isochrone, error) {
	if len(req.Minutes) == 0 {
		return nil, errors.New("isochrone: no time limit")
	}
	// The bands turn the cost of a path into a time at a riding or walking speed. That
	// says nothing about a ship, so they stay on this side of the water.
	cfg, err := BuildCostConfig(ProfileConfig{Profile: req.Profile, AllowFerries: new(false)})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnknownProfile, err)
	}

	minutes := slices.Clone(req.Minutes)
	slices.SortFunc(minutes, func(a, b int) int { return cmp.Compare(b, a) })
	result := &Isochrone{MaxMinutes: minutes[0]}
	radiusKm := (float64(minutes[0]) / 60.0) * isochroneSpeed(req.Profile)
	result.Budget = float32(radiusKm) * cfg.AvgCostPerKm

	result.Reachable, _, result.Truncated, err = r.FindReachableWithCoords(ctx, req.Lat, req.Lon, cfg, result.Budget)
	if err != nil {
		return nil, err
	}
	if len(result.Reachable) == 0 {
		return result, nil
	}
	awayFromOrigin := math.Abs(req.Lat) > 1 || math.Abs(req.Lon) > 1
	for _, mins := range minutes {
		// The outline of a large band takes longer than the check.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result.Bands = append(result.Bands, isochroneBand(result, mins, awayFromOrigin))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func isochroneBand(iso *Isochrone, minutes int, awayFromOrigin bool) IsochroneBand {
	band := IsochroneBand{Minutes: minutes}
	limit := iso.Budget * (float32(minutes) / float32(iso.MaxMinutes))
	if !finite(float64(limit)) {
		band.Err = ErrInvalidBand
	}
	points := make([]orb.Point, 0, len(iso.Reachable)/2)
	for _, node := range iso.Reachable {
		cost, point := node.States[0].Cost, orb.Point{node.Lon, node.Lat}
		// The graph reader answers 0, 0 for a node whose tile is gone.
		lost := awayFromOrigin && node.Lat == 0 && node.Lon == 0
		if !finite(float64(cost)) || lost || !onGlobe(point) {
			band.Err = ErrInvalidBand
		}
		if cost <= limit {
			points = append(points, point)
		}
	}
	if len(points) < 3 {
		return band
	}
	band.Ring = AlphaShape(points, 0) // auto-alpha
	if band.Ring == nil {
		band.Ring = ConvexHull(points)
	}
	return band
}

// isochroneSpeed returns the expected average speed (km/h) for a profile.
func isochroneSpeed(profile string) float64 {
	switch profile {
	case "road":
		return 25.0
	case "gravel", "trekking":
		return 20.0
	case "mtb":
		return 12.0
	default: // hiking
		return 5.0
	}
}

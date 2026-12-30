package enrichment

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/edgetags"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

// measureLandscapeShares returns the forest and the protected-area share of
// the points of the SQL fallback: the share of the points on a forest cell,
// and of those on a cell with a protection class. Every point asks the
// coverage cell it lies in and counts the same.
//
// A share is nil when it was not measured. Both are, when the process has no
// coverage reader, the track has no length, or no point lies on a way. The
// last condition stands for a track where no ways were imported: an empty
// cell says nothing there. It also leaves a track unmeasured that crosses
// mapped terrain far from every way. Each one is, when a single point has no value
// in its layer (no directory, no file, an unreadable file, a point outside of
// the grid, a value the layer does not know); the share is not projected
// from the other points. A measured share may be zero.
//
// No answer of the reader fails the analysis; only a cancelled context does.
// The context is looked at before every point, since the file accesses of the
// reader do not look at it.
func measureLandscapeShares(ctx context.Context, reader LandscapeReader, activityID string, points []matchedPoint) (forest, protected *landscapeShare, err error) {
	if reader == nil || !matchedTrackHasLength(points) || !anyPointOnWay(points) {
		return nil, nil, nil
	}

	forestSample := layerSample{name: coverage.LayerForest}
	protectedSample := layerSample{name: coverage.LayerProtected}
	for _, p := range points {
		if err := ctx.Err(); err != nil {
			return nil, nil, fmt.Errorf("track_analysis: sample coverage: %w", err)
		}
		forestSample.add(ctx, reader, activityID, p.Lat, p.Lon)
		protectedSample.add(ctx, reader, activityID, p.Lat, p.Lon)
		if forestSample.unknown && protectedSample.unknown {
			break
		}
	}
	return forestSample.share(len(points)), protectedSample.share(len(points)), nil
}

// layerSample counts the track points on a cell of one coverage layer that
// holds a value other than zero.
type layerSample struct {
	name    string
	hits    int
	unknown bool // a point had no value: the share is not measured
}

// add asks the layer at a track point. One point without a value settles the
// layer: it is not read further, and the reason is logged once.
func (s *layerSample) add(ctx context.Context, reader LandscapeReader, activityID string, lat, lon float64) {
	if s.unknown {
		return
	}
	v, err := reader.ValueAt(s.name, lat, lon)
	if err != nil {
		s.unknown = true
		logUnmeasuredShare(ctx, activityID, s.name, err)
		return
	}
	if v != 0 {
		s.hits++
	}
}

// share returns the share of the hits in all points, nil when not measured.
func (s *layerSample) share(points int) *landscapeShare {
	if s.unknown {
		return nil
	}
	return &landscapeShare{Pct: float64(s.hits) / float64(points) * 100.0}
}

// matchedTrackHasLength reports whether the points span a distance: at least
// two of them, not all at the same place.
func matchedTrackHasLength(points []matchedPoint) bool {
	for _, p := range points {
		if p.Lat != points[0].Lat || p.Lon != points[0].Lon {
			return true
		}
	}
	return false
}

// anyPointOnWay reports whether the way search placed a point on a way. It
// reads the points before smoothing, which may move a point to a farther way.
func anyPointOnWay(points []matchedPoint) bool {
	for _, p := range points {
		if p.onWay() {
			return true
		}
	}
	return false
}

// logUnmeasuredShare reports why a share stays unknown. A region without
// coverage files is regular; a file that cannot be read or holds an unknown
// value is not.
func logUnmeasuredShare(ctx context.Context, activityID, layer string, err error) {
	level := slog.LevelWarn
	if errors.Is(err, coverage.ErrNotLoaded) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, coverage.ErrOutsideGrid) {
		level = slog.LevelDebug
	}
	slog.Log(ctx, level, "track_analysis: share not measured, a track point has no coverage value",
		"activity_id", activityID, "layer", layer, "error", err)
}

// landscapeShare is a measured forest or protected-area share of a track in
// percent, with the stretches it lies on where the analysis knows them.
type landscapeShare struct {
	Pct    float64
	Ranges []edgetags.CoordRange
}

// writeLandscapeSharesTx stores the forest and the protected-area share. A
// nil share was not measured and gets no entry: readers take the missing
// entry for unknown, a stored zero for "none along the track".
func writeLandscapeSharesTx(ctx context.Context, tx pgx.Tx, activityID string, forest, protected *landscapeShare) error {
	batch := &pgx.Batch{}
	for _, entry := range []struct {
		category string
		share    *landscapeShare
	}{
		{"forest_pct", forest},
		{"protected_pct", protected},
	} {
		if entry.share == nil {
			continue
		}
		batch.Queue(`
			INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m, ranges)
			VALUES ($1, $2, '', $3, NULL, $4)
		`, activityID, entry.category, entry.share.Pct, rangesToJSON(entry.share.Ranges))
	}
	if batch.Len() == 0 {
		return nil
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("track_analysis: write forest/protected enrichments: %w", err)
	}
	return nil
}

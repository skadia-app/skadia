package handler

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

// errOriginalWithoutStreams reports that the stored original of an activity
// is a format without stream points (a sidecar such as a manual entry).
var errOriginalWithoutStreams = errors.New("original file carries no stream points")

// originalCarriesStreams reports whether an original file format carries
// stream points (the formats parseOriginalStreams reads).
func originalCarriesStreams(format string) bool {
	switch format {
	case "fit", "gpx", "tcx":
		return true
	}
	return false
}

// parseOriginalStreams parses a stored original that carries stream points
// (fit, gpx, tcx) as the reprocess does; any other format returns
// errOriginalWithoutStreams.
func parseOriginalStreams(info *database.ReprocessInfo, raw []byte) (*model.ActivityData, error) {
	switch info.FileFormat {
	case "fit":
		return parseFITForReprocess(raw, info.OriginalFilename)
	case "gpx":
		return gpximport.ParseGPX(bytes.NewReader(raw), info.OriginalFilename)
	case "tcx":
		return tcximport.ParseTCX(bytes.NewReader(raw), info.OriginalFilename)
	}
	return nil, fmt.Errorf("%w (format %q)", errOriginalWithoutStreams, info.FileFormat)
}

// replaceStreamsAndTrackTx stores the parsed stream points and track of an
// activity in tx: the stream rows, the track geometry and, for a track of
// at least two points, the public track copy. The caller holds the
// activity's stream lock in tx.
func (h *Handler) replaceStreamsAndTrackTx(ctx context.Context, tx pgx.Tx, activityID, userID string, data *model.ActivityData) error {
	if err := h.DB.ReplaceStreamsTx(ctx, tx, activityID, data.Streams); err != nil {
		return fmt.Errorf("replace streams: %w", err)
	}
	if err := h.DB.DeleteTrackTx(ctx, tx, activityID); err != nil {
		return err
	}
	if err := h.DB.InsertTrackWithRateTx(ctx, tx, activityID, data.TrackPoints, data.HasHighRateTrack); err != nil {
		return err
	}
	if len(data.TrackPoints) >= 2 {
		if err := h.DB.SyncTrackPublicIfNeededTx(ctx, tx, activityID, userID); err != nil {
			return err
		}
	}
	return nil
}

// rebuildActivityHeatmap replaces the heatmap rows of an activity from its
// parsed track, best effort: heatmap rows are derived data, failures are
// logged and change nothing else.
func (h *Handler) rebuildActivityHeatmap(ctx context.Context, userID, activityID, sport, subType string, data *model.ActivityData) {
	if err := h.DB.DeleteHeatmapData(ctx, activityID); err != nil {
		slog.Error("heatmap rebuild: delete heatmap data failed", "id", activityID, "error", err)
	}
	var excludeHeatmap bool
	_ = h.DB.Pool.QueryRow(ctx, "SELECT exclude_from_heatmap FROM activities WHERE id = $1", activityID).Scan(&excludeHeatmap)
	if excludeHeatmap || len(data.TrackPoints) < 2 {
		return
	}
	var subTypePtr *string
	if subType != "" {
		subTypePtr = &subType
	}
	interval, _ := h.DB.GetUserHeatmapInterval(ctx, userID)
	if err := h.DB.InsertHeatmapData(ctx, userID, activityID, sport, subTypePtr, data.StartedAt, interval); err != nil {
		slog.Error("heatmap rebuild: insert heatmap data failed", "id", activityID, "error", err)
	}
	h.DB.InvalidateTerraIncognitaCache(ctx, userID)
}

// altitudeRestoreMaxUnmatchedPct is the share of the stored rows that carry
// or carried altitude which may stay without a parsed point before the
// switch-back from the elevation model replaces the streams with the parsed
// ones instead of restoring the altitude row by row.
const altitudeRestoreMaxUnmatchedPct = 1.0

// altitudeRestoreResult is the outcome of restoreAltitudeFromParsed.
type altitudeRestoreResult struct {
	// Points are the stored rows with their altitude restored.
	Points []model.StreamPoint
	// Considered counts the stored rows that carry altitude or have no
	// position (their altitude was cleared under the elevation model).
	Considered int
	// Unmatched counts the considered rows without a parsed point.
	Unmatched int
}

// exact reports whether the restore may be stored: at most
// altitudeRestoreMaxUnmatchedPct of the considered rows stayed unmatched.
func (r altitudeRestoreResult) exact() bool {
	return float64(r.Unmatched)*100 <= altitudeRestoreMaxUnmatchedPct*float64(r.Considered)
}

// altitudeRowKey identifies a positioned stream row: the elevation model
// rewrite changes the altitude only, so time and position find the parsed
// point the row was imported from.
type altitudeRowKey struct {
	us       int64
	lat, lng float64
}

// restoreAltitudeFromParsed returns copies of the stored rows whose altitude
// is taken from the parsed original; every other column stays as stored.
// A row with a position takes the altitude of the parsed point with the same
// time (µs) and position. The rows left over at one timestamp (a row an
// editor moved, a row without a position) pair with the left-over parsed
// points of that timestamp in distance_m order, NULLs last, ties in stored
// and file order. A parsed point without altitude restores NULL. A row that
// finds no parsed point takes the altitude of the parsed point nearest in
// time that has one (NULL without any); it counts as unmatched when it
// carries altitude or has no position.
func restoreAltitudeFromParsed(stored, parsed []model.StreamPoint) altitudeRestoreResult {
	out := altitudeRestoreResult{Points: slices.Clone(stored)}
	used := make([]bool, len(parsed))
	exact := make(map[altitudeRowKey][]int, len(parsed))
	byTime := make(map[int64][]int, len(parsed))
	for i, p := range parsed {
		us := p.Time.UnixMicro()
		byTime[us] = append(byTime[us], i)
		if p.Lat != nil && p.Lng != nil {
			k := altitudeRowKey{us: us, lat: *p.Lat, lng: *p.Lng}
			exact[k] = append(exact[k], i)
		}
	}
	setAltitude := func(row *model.StreamPoint, src *float64) {
		if src == nil {
			row.AltitudeM = nil
			return
		}
		row.AltitudeM = new(*src)
	}

	matched := make([]bool, len(stored))
	for i, s := range stored {
		if s.Lat == nil || s.Lng == nil {
			continue
		}
		k := altitudeRowKey{us: s.Time.UnixMicro(), lat: *s.Lat, lng: *s.Lng}
		for _, pi := range exact[k] {
			if !used[pi] {
				used[pi], matched[i] = true, true
				setAltitude(&out.Points[i], parsed[pi].AltitudeM)
				break
			}
		}
	}

	// Left-over rows per timestamp, in stored order.
	var leftTimes []int64
	leftRows := map[int64][]int{}
	for i, s := range stored {
		if matched[i] {
			continue
		}
		us := s.Time.UnixMicro()
		if _, seen := leftRows[us]; !seen {
			leftTimes = append(leftTimes, us)
		}
		leftRows[us] = append(leftRows[us], i)
	}
	byDistance := func(pts []model.StreamPoint) func(a, b int) int {
		return func(a, b int) int {
			da, dist := pts[a].DistanceM, pts[b].DistanceM
			switch {
			case da == nil && dist == nil:
				return 0
			case da == nil:
				return 1
			case dist == nil:
				return -1
			}
			return cmp.Compare(*da, *dist)
		}
	}
	var unmatchedRows []int
	for _, us := range leftTimes {
		rows := leftRows[us]
		var free []int
		for _, pi := range byTime[us] {
			if !used[pi] {
				free = append(free, pi)
			}
		}
		slices.SortStableFunc(rows, byDistance(stored))
		slices.SortStableFunc(free, byDistance(parsed))
		for j, i := range rows {
			if j < len(free) {
				used[free[j]], matched[i] = true, true
				setAltitude(&out.Points[i], parsed[free[j]].AltitudeM)
				continue
			}
			unmatchedRows = append(unmatchedRows, i)
		}
	}

	for _, s := range stored {
		if s.AltitudeM != nil || s.Lat == nil || s.Lng == nil {
			out.Considered++
		}
	}
	if len(unmatchedRows) == 0 {
		return out
	}
	nearest := nearestParsedAltitude(parsed)
	for _, i := range unmatchedRows {
		s := stored[i]
		if s.AltitudeM != nil || s.Lat == nil || s.Lng == nil {
			out.Unmatched++
		}
		setAltitude(&out.Points[i], nearest(s.Time))
	}
	return out
}

// nearestParsedAltitude returns a lookup of the altitude of the parsed point
// nearest in time to t among the points with altitude (the earlier one on a
// tie); nil when no parsed point has altitude.
func nearestParsedAltitude(parsed []model.StreamPoint) func(t time.Time) *float64 {
	type sample struct {
		t   time.Time
		alt *float64
	}
	var samples []sample
	for _, p := range parsed {
		if p.AltitudeM != nil {
			samples = append(samples, sample{p.Time, p.AltitudeM})
		}
	}
	slices.SortStableFunc(samples, func(a, b sample) int { return a.t.Compare(b.t) })
	return func(t time.Time) *float64 {
		if len(samples) == 0 {
			return nil
		}
		j, _ := slices.BinarySearchFunc(samples, t, func(s sample, t time.Time) int { return s.t.Compare(t) })
		switch {
		case j == 0:
			return samples[0].alt
		case j == len(samples):
			return samples[j-1].alt
		}
		if t.Sub(samples[j-1].t) <= samples[j].t.Sub(t) {
			return samples[j-1].alt
		}
		return samples[j].alt
	}
}

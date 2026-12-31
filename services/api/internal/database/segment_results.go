package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// segmentRefreshGrace is how long a refresh goes on after its context ended. It
// has to fit into the time that running jobs get when the process stops.
const segmentRefreshGrace = 5 * time.Second

// RefreshSegmentResults updates what is stored per segment about its efforts:
// counts and target observations. It belongs after every change of the
// efforts of a segment. A failed segment does not hold back the others. The
// efforts are already stored, and apart from recalculation runs nothing repeats
// a refresh that was cut off, so it goes on for a moment after ctx ended.
//
// Of the target observations it adds one batch at most. That covers the efforts
// of a single activity; RefreshSegmentResultsFully belongs after changes of many.
func (db *DB) RefreshSegmentResults(ctx context.Context, segmentIDs ...string) error {
	return db.refreshSegmentResults(ctx, false, segmentIDs...)
}

// RefreshSegmentResultsFully does the same after the efforts of many activities
// have changed, and adds all missing target observations.
func (db *DB) RefreshSegmentResultsFully(ctx context.Context, segmentIDs ...string) error {
	return db.refreshSegmentResults(ctx, true, segmentIDs...)
}

func (db *DB) refreshSegmentResults(ctx context.Context, allObservations bool, segmentIDs ...string) error {
	// The results of a segment come from the efforts of everybody. An account
	// alone does not see them all and may not write the notes of the others.
	work, cancel := context.WithCancel(dbaccount.System(context.WithoutCancel(ctx), dbaccount.Compare))
	defer cancel()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(segmentRefreshGrace, cancel) })()

	// The observations of one segment can take longer, so the counts of all of
	// them come first.
	var result error
	for _, id := range segmentIDs {
		if err := db.UpdateSegmentCounts(work, id); err != nil {
			result = errors.Join(result, fmt.Errorf("counts of segment %s: %w", id, err))
		}
	}
	for _, id := range segmentIDs {
		if _, err := db.RebuildTargetObservationsFromSegmentEfforts(work, id, allObservations); err != nil {
			result = errors.Join(result, fmt.Errorf("target observations of segment %s: %w", id, err))
		}
	}
	return result
}

// SegmentCollector gathers the segments whose efforts change during a run over
// many activities, so that each is refreshed once at the end. The zero value is
// ready to use, also by several goroutines.
type SegmentCollector struct {
	ids sync.Map
}

// Add notes segments for the refresh.
func (c *SegmentCollector) Add(segmentIDs ...string) {
	for _, id := range segmentIDs {
		c.ids.Store(id, struct{}{})
	}
}

// Refresh updates the stored results of the gathered segments. It belongs at
// every end of the run, also when the run was cancelled.
func (c *SegmentCollector) Refresh(ctx context.Context, db *DB) error {
	var ids []string
	c.ids.Range(func(id, _ any) bool {
		ids = append(ids, id.(string))
		return true
	})
	slices.Sort(ids)
	return db.RefreshSegmentResultsFully(ctx, ids...)
}

// SegmentEffortsChanged refreshes the stored results of the segments, or leaves
// that to the end of the run if there is a collector.
func (db *DB) SegmentEffortsChanged(ctx context.Context, collector *SegmentCollector, segmentIDs ...string) error {
	if collector != nil {
		collector.Add(segmentIDs...)
		return nil
	}
	return db.RefreshSegmentResults(ctx, segmentIDs...)
}

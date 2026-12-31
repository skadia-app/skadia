package database

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// CheckpointBoundary retains the complete supporting edge even if no fix
// lies between the measured times. Fraction is the unrounded path fraction.
type CheckpointBoundary struct {
	At                    time.Time
	LeftAt, RightAt       time.Time
	LeftIndex, RightIndex int
	Fraction              float64
}

// CheckpointPassageHit uses the exit as Boundary for the start and the entry
// elsewhere. StartEntry is only set for an observed entry into the start.
// With StartInside, EnteredAt denotes the first observed position instead.
type CheckpointPassageHit struct {
	model.CheckpointControlHit
	Role        model.CheckpointControlRole
	Boundary    CheckpointBoundary
	StartEntry  *CheckpointBoundary
	StartInside bool
}

type CheckpointPassage struct {
	StartedAt, FinishedAt     time.Time
	ElapsedTimeS              int
	DistanceM, ElevationGainM *float64
	ControlHits               []CheckpointPassageHit
	OccurrenceHash            string
}

// A mark is on the incoming edge of points[right]. The piece changes at
// each interruption, so an attempt can keep its time without inventing a path.
type checkpointMark struct {
	right, piece int
	fraction     float64
}

func (m checkpointMark) boundary(p []checkpointFix) CheckpointBoundary {
	a, b := p[m.right-1], p[m.right]
	micros := math.Round(float64(b.Time.Sub(a.Time).Microseconds()) * m.fraction)
	return CheckpointBoundary{
		At:     a.Time.Add(time.Duration(micros) * time.Microsecond),
		LeftAt: a.Time, RightAt: b.Time, LeftIndex: a.Index, RightIndex: b.Index, Fraction: m.fraction,
	}
}

type checkpointEvent struct {
	control     int
	mark, entry checkpointMark
	startInside bool
}

type checkpointVisit struct {
	side               checkpointSide
	lastOutside, entry checkpointMark
	startInside        bool
}

// Ignore border spans: an entry uses the end of the last outside span,
// an exit the beginning of the next. An isolated touch never changes side.
func (v *checkpointVisit) observe(events []checkpointEvent, control int, edge checkpointMark, span checkpointSpan) []checkpointEvent {
	if span.side == checkpointBorder {
		return events
	}
	edge.fraction = span.from
	if span.side == checkpointOutside {
		if v.side == checkpointInside && control == 0 {
			events = append(events, checkpointEvent{control: control, mark: edge, entry: v.entry, startInside: v.startInside})
		}
		edge.fraction = span.to
		v.lastOutside = edge
	} else if v.side != checkpointInside {
		if v.side == checkpointBorder {
			v.entry = edge
		} else {
			v.startInside = false
			v.entry = v.lastOutside
			if control != 0 {
				events = append(events, checkpointEvent{control: control, mark: v.entry})
			}
		}
	}
	v.side = span.side
	return events
}

// MeasureCheckpointPassages measures one ordered course. For a return trip
// pass the reversed course with its roles and indices reassigned, using the
// same recording. An optional filter can only remove complete edges, e.g.
// for a stricter jump limit or a masked section of a map.
func MeasureCheckpointPassages(ctx context.Context, recording CheckpointRecording, controls []model.CheckpointControl, allowEdge func(from, to CheckpointPosition) bool) ([]CheckpointPassage, error) {
	return measureCheckpointPassages(ctx, recording, controls, allowEdge, nil)
}

// Optional for callers with a working memory limit. The sweep can emit
// multiple events per edge, while only complete attempts retain their hits.
type checkpointPassageLimit func(events, passages int) error

func measureCheckpointPassages(ctx context.Context, recording CheckpointRecording, controls []model.CheckpointControl, allowEdge func(from, to CheckpointPosition) bool, limit checkpointPassageLimit) ([]CheckpointPassage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	geometries, err := checkpointControlGeometries(controls, true)
	if err != nil {
		return nil, err
	}
	for _, g := range geometries {
		if !checkpointFinite(g.radiusM) {
			return nil, fmt.Errorf("%w: non-finite checkpoint radius", ErrSegmentValidation)
		}
	}
	events, err := recording.events(ctx, geometries, allowEdge, limit)
	if err != nil {
		return nil, err
	}
	return recording.passages(ctx, controls, events, limit)
}

type checkpointSweep struct {
	geometries []checkpointEffectiveGeometry
	areas      []checkpointArea
	visits     []checkpointVisit
	spans      []checkpointSpan
}

func (s *checkpointSweep) classify(ctx context.Context, j int, a, b checkpointFix) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g := s.geometries[j]; g.kind == "circle" {
		s.spans = g.circleSpans(a, b, s.spans[:0])
		return nil
	}
	var err error
	s.spans, err = s.areas[j].spans(ctx, a, b, s.spans[:0])
	return err
}

func (s *checkpointSweep) observe(ctx context.Context, events []checkpointEvent, edge checkpointMark, a, b checkpointFix) ([]checkpointEvent, error) {
	if s.visits[0].side == checkpointBorder {
		// Distinguish an observed initial interior fix from an inward
		// crossing on the very first edge (which may start on the rim).
		initial := a
		initial.meters = 0
		if err := s.classify(ctx, 0, initial, initial); err != nil {
			return nil, err
		}
		s.visits[0].startInside = s.spans[0].side == checkpointInside
	}
	for j := range s.geometries {
		if err := s.classify(ctx, j, a, b); err != nil {
			return nil, err
		}
		for _, span := range s.spans {
			events = s.visits[j].observe(events, j, edge, span)
		}
	}
	return events, nil
}

// A restart splits the path but still allows the outgoing edge.
func checkpointEdgeBreak(a, b checkpointFix, allowEdge func(CheckpointPosition, CheckpointPosition) bool) (gap, split bool) {
	gap = b.gap || allowEdge != nil && !allowEdge(a.CheckpointPosition, b.CheckpointPosition)
	return gap, gap || a.restart
}

func (r CheckpointRecording) events(ctx context.Context, geometries []checkpointEffectiveGeometry, allowEdge func(CheckpointPosition, CheckpointPosition) bool, limit checkpointPassageLimit) ([]checkpointEvent, error) {
	sweep := checkpointSweep{geometries: geometries, areas: make([]checkpointArea, len(geometries)), visits: make([]checkpointVisit, len(geometries))}
	for j, g := range geometries {
		area, err := prepareCheckpointArea(ctx, g)
		if err != nil {
			return nil, err
		}
		sweep.areas[j] = area
	}
	var events []checkpointEvent
	piece := 0
	for i := 1; i < len(r.points); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a, b := r.points[i-1], r.points[i]
		gap, split := checkpointEdgeBreak(a, b, allowEdge)
		if split {
			clear(sweep.visits)
			piece++
			if gap {
				continue
			}
		}
		edge := checkpointMark{right: i, piece: piece}
		var err error
		events, err = sweep.observe(ctx, events, edge, a, b)
		if err != nil {
			return nil, err
		}
		if limit != nil {
			if err := limit(len(events), 0); err != nil {
				return nil, err
			}
		}
	}
	// Entries can be confirmed after a stretch on the boundary. Replay at
	// the original crossing, in path order even within a single edge.
	slices.SortFunc(events, func(a, b checkpointEvent) int {
		return cmp.Or(cmp.Compare(a.mark.right, b.mark.right), cmp.Compare(a.mark.fraction, b.mark.fraction), cmp.Compare(a.control, b.control))
	})
	return events, nil
}

func (r CheckpointRecording) passages(ctx context.Context, controls []model.CheckpointControl, events []checkpointEvent, limit checkpointPassageLimit) ([]CheckpointPassage, error) {
	var out []CheckpointPassage
	var start checkpointMark
	var last time.Time
	var hits []CheckpointPassageHit
	for _, e := range events {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		boundary := e.mark.boundary(r.points)
		if e.control == 0 {
			start = e.mark
			hits = hits[:0]
		} else if e.control != len(hits) || !boundary.At.After(last) {
			continue
		}
		hits = append(hits, e.hit(controls[e.control], boundary, r.points))
		last = boundary.At
		if len(hits) == len(controls) {
			if limit != nil {
				if err := limit(len(events), len(out)+1); err != nil {
					return nil, err
				}
			}
			out = append(out, r.passage(start, e.mark, hits))
			hits = nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (e checkpointEvent) hit(c model.CheckpointControl, boundary CheckpointBoundary, p []checkpointFix) CheckpointPassageHit {
	hit := CheckpointPassageHit{
		ControlID: c.ID, SequenceIndex: c.SequenceIndex, ActivityStreamIndex: boundary.RightIndex, EnteredAt: boundary.At,
		Role: c.Role, Boundary: boundary, StartInside: e.startInside,
	}
	if e.control == 0 {
		hit.ExitedAt = new(boundary.At)
		if e.startInside {
			hit.EnteredAt = p[e.entry.right-1].Time
		} else {
			hit.StartEntry = new(e.entry.boundary(p))
			hit.EnteredAt = hit.StartEntry.At
		}
	}
	// The course version, owner and recording scope the occurrence at the
	// caller. No lap ordinal or rounded duration enters the evidence.
	sum := sha256.Sum256([]byte(fmt.Sprintf("checkpoint:2:%q:%s:%d:%t:%d:%s:%s",
		c.ID, c.Role, c.SequenceIndex, e.startInside, hit.EnteredAt.UnixMicro(), boundary.key(), hit.StartEntry.key())))
	hit.EvidenceHash = fmt.Sprintf("sha256:%x", sum)
	return hit
}

func (b *CheckpointBoundary) key() string {
	if b == nil {
		return "-"
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d", b.LeftIndex, b.LeftAt.UnixMicro(), b.RightIndex, b.RightAt.UnixMicro(), b.At.UnixMicro())
}

func (r CheckpointRecording) passage(start, end checkpointMark, hits []CheckpointPassageHit) CheckpointPassage {
	hash := sha256.New()
	for _, hit := range hits {
		hash.Write([]byte(hit.EvidenceHash))
	}
	result := CheckpointPassage{
		StartedAt: hits[0].Boundary.At, FinishedAt: hits[len(hits)-1].Boundary.At,
		ControlHits: hits, OccurrenceHash: fmt.Sprintf("sha256:%x", hash.Sum(nil)),
	}
	result.ElapsedTimeS = max(1, int(result.FinishedAt.Sub(result.StartedAt).Round(time.Second)/time.Second))
	if start.piece == end.piece {
		result.DistanceM, result.ElevationGainM = r.metrics(start, end)
	}
	return result
}

func checkpointEdgeFractions(i int, start, end checkpointMark) (from, to float64) {
	from, to = 0, 1
	if i == start.right {
		from = start.fraction
	}
	if i == end.right {
		to = end.fraction
	}
	return from, to
}

// Completed attempts in one direction do not overlap. Sum each measured
// portion directly to avoid subtracting large cumulative totals.
func (r CheckpointRecording) metrics(start, end checkpointMark) (*float64, *float64) {
	var distance, gain float64
	known := true
	for i := start.right; i <= end.right; i++ {
		from, to := checkpointEdgeFractions(i, start, end)
		a, b := r.points[i-1], r.points[i]
		distance += b.meters * (to - from)
		if a.altitude == nil || b.altitude == nil {
			known = false
		} else if *b.altitude > *a.altitude {
			gain += (*b.altitude - *a.altitude) * (to - from)
		}
	}
	if !known || !checkpointFinite(gain) {
		return &distance, nil
	}
	return &distance, &gain
}

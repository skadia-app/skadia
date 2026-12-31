package database

import (
	"cmp"
	"context"
	"math/bits"
	"slices"
	"sort"
	"time"
)

type mapPassageCandidate struct {
	ActivityID, DeviceID string // Measured recording and its unsplit recording.
	DeviceStart          time.Time
	Passage              CheckpointPassage
}

// selectMapPassages takes only eligible measurements for one outing and direction.
// Keep all occurrences of one device, even when another device measured more.
func selectMapPassages(ctx context.Context, outingID string, candidates []mapPassageCandidate) ([]mapPassageCandidate, error) {
	if err := ctx.Err(); err != nil || len(candidates) == 0 {
		return nil, err
	}
	ordered, err := mapPassagesForDevice(ctx, outingID, candidates)
	if err != nil {
		return nil, err
	}
	var parents, legs []*mapPassageCandidate
	unique := ordered[:0]
	seen := make(map[[2]time.Time]bool)
	for _, c := range ordered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if c.ActivityID == c.DeviceID {
			parents = append(parents, c)
		} else {
			// In this order the lowest recording ID owns an exact leg copy.
			key := [2]time.Time{c.Passage.StartedAt.UTC(), c.Passage.FinishedAt.UTC()}
			if seen[key] {
				continue
			}
			seen[key] = true
			legs = append(legs, c)
		}
		unique = append(unique, c)
	}

	paired, err := pairMapPassages(ctx, parents, legs)
	if err != nil {
		return nil, err
	}
	out := make([]mapPassageCandidate, 0, len(unique)-len(paired))
	for _, c := range unique {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !paired[c] {
			out = append(out, *c)
		}
	}
	return out, nil
}

// The primary need only have a passage in this direction. For a secondary
// device, even when only a leg qualified, compare the unsplit recording.
func mapPassagesForDevice(ctx context.Context, outingID string, candidates []mapPassageCandidate) ([]*mapPassageCandidate, error) {
	device := &candidates[0]
	for i := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c := &candidates[i]
		if c.DeviceID == outingID {
			device = c
			break
		}
		if cmp.Or(c.DeviceStart.Compare(device.DeviceStart), cmp.Compare(c.DeviceID, device.DeviceID)) < 0 {
			device = c
		}
	}

	var ordered []*mapPassageCandidate
	for i := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if candidates[i].DeviceID == device.DeviceID {
			ordered = append(ordered, &candidates[i])
		}
	}
	slices.SortFunc(ordered, func(a, b *mapPassageCandidate) int {
		return cmp.Or(a.Passage.StartedAt.Compare(b.Passage.StartedAt), cmp.Compare(a.ActivityID, b.ActivityID),
			cmp.Compare(a.Passage.OccurrenceHash, b.Passage.OccurrenceHash))
	})
	return ordered, nil
}

type mapPassagePair struct {
	parent, leg int // leg == -1 asks for the first leg covering the whole parent passage.
	start       time.Time
	overlap     time.Duration
}

// One direction on the parent recording has disjoint passages. A leg can
// partially overlap at most the two passages containing its endpoints. All
// other overlaps cover a whole parent and can be resolved once per parent,
// even if many legs span many passages. O(n log n) time and O(n) space.
func pairMapPassages(ctx context.Context, parents, legs []*mapPassageCandidate) (map[*mapPassageCandidate]bool, error) {
	if len(parents) == 0 || len(legs) == 0 {
		return nil, nil
	}
	available := make(mapLegEnds, 2<<bits.Len(uint(len(legs)-1)))
	pairs, err := available.rankPairs(ctx, parents, legs)
	if err != nil {
		return nil, err
	}
	paired := make(map[*mapPassageCandidate]bool)
	for _, pair := range pairs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parent := parents[pair.parent]
		if paired[parent] {
			continue
		}
		j := pair.leg
		if j < 0 {
			j = available.coveringEnd(pair.parent)
			if j < 0 || legs[j].Passage.StartedAt.After(pair.start) {
				continue
			}
		} else if available.used(j) {
			continue
		}
		paired[parent] = true
		available.set(j, -1)
	}
	return paired, nil
}

func (ends mapLegEnds) rankPairs(ctx context.Context, parents, legs []*mapPassageCandidate) ([]mapPassagePair, error) {
	pairs := make([]mapPassagePair, 0, len(parents)+2*len(legs))
	for i, parent := range parents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := &parent.Passage
		pairs = append(pairs, mapPassagePair{i, -1, p.StartedAt, p.FinishedAt.Sub(p.StartedAt)})
	}
	firstFinishingAfter := func(at time.Time) int {
		return sort.Search(len(parents), func(i int) bool { return parents[i].Passage.FinishedAt.After(at) })
	}
	for j, leg := range legs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		l := &leg.Passage
		first, after := firstFinishingAfter(l.StartedAt), firstFinishingAfter(l.FinishedAt)
		ends.set(j, after)
		if first < after && parents[first].Passage.StartedAt.Before(l.StartedAt) {
			pairs = append(pairs, mapPassagePair{first, j, l.StartedAt, parents[first].Passage.FinishedAt.Sub(l.StartedAt)})
		}
		if after < len(parents) && parents[after].Passage.StartedAt.Before(l.FinishedAt) {
			start := parents[after].Passage.StartedAt
			if l.StartedAt.After(start) {
				start = l.StartedAt
			}
			pairs = append(pairs, mapPassagePair{after, j, start, l.FinishedAt.Sub(start)})
		}
	}

	// Equal overlaps go to the earlier intersection, then the earlier leg
	// and its stable recording ID (the order of legs).
	slices.SortFunc(pairs, func(a, b mapPassagePair) int {
		return cmp.Or(cmp.Compare(b.overlap, a.overlap), a.start.Compare(b.start), cmp.Compare(a.leg, b.leg))
	})
	return pairs, nil
}

// Leaves in chronological leg order store the number of parent finishes
// reached by that leg's end, or -1 once paired. Each subtree stores its
// maximum so a search can skip all legs ending too early in one step.
type mapLegEnds []int

func (ends mapLegEnds) used(leg int) bool {
	return ends[len(ends)/2+leg] < 0
}

func (ends mapLegEnds) set(leg, count int) {
	i := len(ends)/2 + leg
	ends[i] = count
	for i /= 2; i > 0; i /= 2 {
		ends[i] = max(ends[2*i], ends[2*i+1])
	}
}

func (ends mapLegEnds) coveringEnd(parent int) int {
	if ends[1] <= parent {
		return -1
	}
	i := 1
	for i < len(ends)/2 {
		i *= 2
		if ends[i] <= parent {
			i++
		}
	}
	return i - len(ends)/2
}

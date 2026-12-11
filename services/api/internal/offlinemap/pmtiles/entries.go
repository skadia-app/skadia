// Copied from github.com/protomaps/go-pmtiles v1.31.2 (pmtiles/extract.go:
// RelevantEntries, reencodeEntries, mergeRanges), trimmed. Copyright 2021
// Protomaps LLC; BSD-3-Clause, see LICENSE.

package pmtiles

import (
	"container/list"
	"math"
	"sort"

	"github.com/RoaringBitmap/roaring/roaring64"
)

// SrcDstRange is a byte range of the source archive's tile data and where it
// lands in the new archive.
type SrcDstRange struct {
	SrcOffset uint64
	DstOffset uint64
	Length    uint64
}

// intersectsRange reports whether the bitmap holds an id in [lo, hi). It
// asks the bitmap for its first member at or above lo, so a leaf spanning
// billions of ids costs no more than a small one.
func intersectsRange(bitmap *roaring64.Bitmap, lo, hi uint64) bool {
	if lo >= hi {
		return false
	}
	it := bitmap.Iterator()
	it.AdvanceIfNeeded(lo)
	return it.HasNext() && it.PeekNext() < hi
}

// RelevantEntries finds the intersection of a bitmap and a directory
// return sorted slice of entries, and slice of all leaf entries
// any runlengths > 1 will be "trimmed" to the relevance bitmap.
// maxzoom is the archive's highest zoom (at most MaxSupportedZoom); it
// bounds the last leaf pointer of the directory.
func RelevantEntries(bitmap *roaring64.Bitmap, maxzoom uint8, dir []EntryV3) ([]EntryV3, []EntryV3) {
	if maxzoom > MaxSupportedZoom {
		maxzoom = MaxSupportedZoom
	}
	lastTile := ZxyToID(maxzoom+1, 0, 0)
	leaves := make([]EntryV3, 0)
	tiles := make([]EntryV3, 0)
	for idx, entry := range dir {
		if entry.RunLength == 0 {
			// a leaf covers the ids up to the next entry; the last one is
			// bounded by the end of the archive's highest zoom
			end := lastTile
			if idx < len(dir)-1 {
				end = dir[idx+1].TileID
			}
			if intersectsRange(bitmap, entry.TileID, end) {
				leaves = append(leaves, entry)
			}
		} else if entry.RunLength == 1 {
			if bitmap.Contains(entry.TileID) {
				tiles = append(tiles, entry)
			}
		} else {
			// runlength > 1: emit the maximal consecutive stretches of the
			// run that the bitmap holds, walking only the bitmap's members.
			end := entry.TileID + uint64(entry.RunLength)
			it := bitmap.Iterator()
			it.AdvanceIfNeeded(entry.TileID)
			currentID := uint64(0)
			currentRunLength := uint32(0)
			for it.HasNext() {
				y := it.Next()
				if y >= end {
					break
				}
				if currentRunLength > 0 && y == currentID+uint64(currentRunLength) {
					currentRunLength++
					continue
				}
				if currentRunLength > 0 {
					tiles = append(tiles, EntryV3{currentID, entry.Offset, entry.Length, currentRunLength})
				}
				currentID = y
				currentRunLength = 1
			}
			if currentRunLength > 0 {
				tiles = append(tiles, EntryV3{currentID, entry.Offset, entry.Length, currentRunLength})
			}
		}
	}
	return tiles, leaves
}

// ReencodeEntries takes tile entries of a source archive, sorted in TileID
// order, and returns:
//   - re-encoded tile entries with their offsets changed to contiguous
//     (clustered) order in a new archive;
//   - the byte ranges to read from the source and where they land in the new
//     archive (each range is one or more tiles; the output holds no
//     contiguous ranges; sorted by new offset, not necessarily by source
//     offset);
//   - the total size of the tile section of the new archive;
//   - the number of addressed tiles (sum over RunLength);
//   - the number of unique offsets ("tile contents").
func ReencodeEntries(dir []EntryV3) ([]EntryV3, []SrcDstRange, uint64, uint64, uint64) {
	reencoded := make([]EntryV3, 0, len(dir))
	seenOffsets := make(map[uint64]uint64)
	ranges := make([]SrcDstRange, 0)
	addressedTiles := uint64(0)

	dstOffset := uint64(0)
	for _, entry := range dir {
		if val, ok := seenOffsets[entry.Offset]; ok {
			reencoded = append(reencoded, EntryV3{entry.TileID, val, entry.Length, entry.RunLength})
		} else {
			if len(ranges) > 0 {
				lastRange := ranges[len(ranges)-1]
				if lastRange.SrcOffset+lastRange.Length == entry.Offset {
					ranges[len(ranges)-1].Length += uint64(entry.Length)
				} else {
					ranges = append(ranges, SrcDstRange{entry.Offset, dstOffset, uint64(entry.Length)})
				}
			} else {
				ranges = append(ranges, SrcDstRange{entry.Offset, dstOffset, uint64(entry.Length)})
			}

			reencoded = append(reencoded, EntryV3{entry.TileID, dstOffset, entry.Length, entry.RunLength})
			seenOffsets[entry.Offset] = dstOffset
			dstOffset += uint64(entry.Length)
		}

		addressedTiles += uint64(entry.RunLength)
	}
	return reencoded, ranges, dstOffset, addressedTiles, uint64(len(seenOffsets))
}

// CopyDiscard reads "want the next Wanted bytes, then discard Discard bytes".
type CopyDiscard struct {
	Wanted  uint64
	Discard uint64
}

// OverfetchRange is one request that covers one or more source ranges and
// the bytes between them that are read and thrown away.
type OverfetchRange struct {
	Rng          SrcDstRange
	CopyDiscards []CopyDiscard
}

// A single request, where only some of the bytes
// in the requested range we want
type overfetchListItem struct {
	Rng          SrcDstRange
	CopyDiscards []CopyDiscard
	BytesToNext  uint64 // the "priority"
	prev         *overfetchListItem
	next         *overfetchListItem
}

// MergeRanges takes a slice of SrcDstRanges, that:
//   - is non-contiguous, and is sorted by DstOffset
//   - an overfetch parameter: 0.2 means we can request an extra 20%,
//     1.00 means we can double our total transfer size
//
// It returns a list of OverfetchRange values and the total number of bytes
// they transfer. Each OverfetchRange is one or more input ranges; input
// ranges are merged in order of smallest byte distance to next range until
// the overfetch budget is consumed. The list is sorted by length.
func MergeRanges(ranges []SrcDstRange, overfetch float32) (*list.List, uint64) {
	if overfetch < 0 {
		overfetch = 0
	}
	totalSize := 0

	shortest := make([]*overfetchListItem, len(ranges))

	// create the heap items
	for i, rng := range ranges {
		var bytesToNext int64
		if i == len(ranges)-1 {
			bytesToNext = math.MaxInt64
		} else {
			bytesToNext = int64(ranges[i+1].SrcOffset) - (int64(rng.SrcOffset) + int64(rng.Length))
			if bytesToNext < 0 {
				bytesToNext = math.MaxInt64
			}
		}

		shortest[i] = &overfetchListItem{
			Rng:          rng,
			BytesToNext:  uint64(bytesToNext),
			CopyDiscards: []CopyDiscard{{uint64(rng.Length), 0}},
		}
		totalSize += int(rng.Length)
	}

	// make the list doubly-linked
	for i, item := range shortest {
		if i > 0 {
			item.prev = shortest[i-1]
		}
		if i < len(shortest)-1 {
			item.next = shortest[i+1]
		}
	}

	overfetchBudget := int(float32(totalSize) * overfetch)

	// sort by ascending distance to next range
	sort.Slice(shortest, func(i, j int) bool {
		return shortest[i].BytesToNext < shortest[j].BytesToNext
	})

	// while we haven't consumed the budget, merge ranges
	for (len(shortest) > 1) && (overfetchBudget-int(shortest[0].BytesToNext) >= 0) {
		item := shortest[0]

		// merge this item into item.next
		newLength := item.Rng.Length + item.BytesToNext + item.next.Rng.Length
		item.next.Rng = SrcDstRange{item.Rng.SrcOffset, item.Rng.DstOffset, newLength}
		item.next.prev = item.prev
		if item.prev != nil {
			item.prev.next = item.next
		}
		item.CopyDiscards[len(item.CopyDiscards)-1].Discard = item.BytesToNext
		item.next.CopyDiscards = append(item.CopyDiscards, item.next.CopyDiscards...)

		shortest = shortest[1:]

		overfetchBudget -= int(item.BytesToNext)
	}

	sort.Slice(shortest, func(i, j int) bool {
		return shortest[i].Rng.Length > shortest[j].Rng.Length
	})

	totalBytes := uint64(0)
	result := list.New()
	for _, x := range shortest {
		result.PushBack(OverfetchRange{
			Rng:          x.Rng,
			CopyDiscards: x.CopyDiscards,
		})
		totalBytes += x.Rng.Length
	}

	return result, totalBytes
}

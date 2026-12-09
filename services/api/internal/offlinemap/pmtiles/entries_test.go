package pmtiles

import (
	"math/rand"
	"testing"

	"github.com/RoaringBitmap/roaring/roaring64"
)

func TestRelevantEntries(t *testing.T) {
	bitmap := roaring64.New()
	bitmap.Add(0)

	tiles, leaves := RelevantEntries(bitmap, 4, []EntryV3{{0, 0, 0, 1}})
	equal(t, 1, len(tiles))
	equal(t, 0, len(leaves))
}

func TestRelevantEntriesRunLength(t *testing.T) {
	bitmap := roaring64.New()
	bitmap.Add(1)
	bitmap.Add(2)
	bitmap.Add(4)

	tiles, leaves := RelevantEntries(bitmap, 4, []EntryV3{{0, 7, 9, 5}})
	equal(t, []EntryV3{{1, 7, 9, 2}, {4, 7, 9, 1}}, tiles)
	equal(t, 0, len(leaves))
}

func TestRelevantEntriesLeaf(t *testing.T) {
	bitmap := roaring64.New()
	bitmap.Add(1)

	tiles, leaves := RelevantEntries(bitmap, 4, []EntryV3{{0, 0, 0, 0}})
	equal(t, 0, len(tiles))
	equal(t, 1, len(leaves))
}

func TestRelevantEntriesNotLeaf(t *testing.T) {
	entries := []EntryV3{{0, 0, 0, 0}, {2, 0, 0, 1}, {4, 0, 0, 0}}
	bitmap := roaring64.New()
	bitmap.Add(3)

	tiles, leaves := RelevantEntries(bitmap, 4, entries)
	equal(t, 0, len(tiles))
	equal(t, 0, len(leaves))
}

func TestRelevantEntriesMaxZoom(t *testing.T) {
	bitmap := roaring64.New()
	bitmap.Add(6)
	_, leaves := RelevantEntries(bitmap, 1, []EntryV3{{0, 0, 0, 0}})
	equal(t, 0, len(leaves))

	_, leaves = RelevantEntries(bitmap, 2, []EntryV3{{0, 0, 0, 0}})
	equal(t, 1, len(leaves))

	// an absurd zoom is clamped, not wrapped around
	_, leaves = RelevantEntries(bitmap, 255, []EntryV3{{0, 0, 0, 0}})
	equal(t, 1, len(leaves))
}

// A bitmap that holds ids on both sides of a leaf boundary selects exactly
// the leaves it touches.
func TestRelevantEntriesLeafBoundary(t *testing.T) {
	// three leaves: ids [0,100), [100,200), [200, end of zoom 4)
	dir := []EntryV3{{0, 0, 10, 0}, {100, 10, 10, 0}, {200, 20, 10, 0}}

	bitmap := roaring64.New()
	bitmap.Add(99)
	bitmap.Add(100)
	_, leaves := RelevantEntries(bitmap, 4, dir)
	equal(t, []EntryV3{dir[0], dir[1]}, leaves)

	bitmap = roaring64.New()
	bitmap.Add(100)
	_, leaves = RelevantEntries(bitmap, 4, dir)
	equal(t, []EntryV3{dir[1]}, leaves)

	// the last leaf is bounded by the end of the archive's highest zoom
	bitmap = roaring64.New()
	bitmap.Add(ZxyToID(4, 15, 15))
	_, leaves = RelevantEntries(bitmap, 4, dir)
	equal(t, []EntryV3{dir[2]}, leaves)
	bitmap = roaring64.New()
	bitmap.Add(ZxyToID(5, 0, 0))
	_, leaves = RelevantEntries(bitmap, 4, dir)
	equal(t, 0, len(leaves))
}

// relevantRunReference is the plain per-id walk over a run.
func relevantRunReference(bitmap *roaring64.Bitmap, entry EntryV3) []EntryV3 {
	var tiles []EntryV3
	currentID := entry.TileID
	currentRunLength := uint32(0)
	for y := entry.TileID; y < entry.TileID+uint64(entry.RunLength); y++ {
		if bitmap.Contains(y) {
			if currentRunLength == 0 {
				currentRunLength = 1
				currentID = y
			} else {
				currentRunLength++
			}
		} else {
			if currentRunLength > 0 {
				tiles = append(tiles, EntryV3{currentID, entry.Offset, entry.Length, currentRunLength})
			}
			currentRunLength = 0
		}
	}
	if currentRunLength > 0 {
		tiles = append(tiles, EntryV3{currentID, entry.Offset, entry.Length, currentRunLength})
	}
	return tiles
}

func TestRelevantEntriesRunsMatchReference(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for round := 0; round < 200; round++ {
		bitmap := roaring64.New()
		for i := 0; i < r.Intn(60); i++ {
			bitmap.Add(uint64(r.Intn(300)))
		}
		start := uint64(r.Intn(250))
		entry := EntryV3{start, uint64(r.Intn(1000)), uint32(1 + r.Intn(50)), uint32(2 + r.Intn(80))}

		want := relevantRunReference(bitmap, entry)
		got, leaves := RelevantEntries(bitmap, 4, []EntryV3{entry})
		equal(t, 0, len(leaves))
		if len(want) == 0 {
			equal(t, 0, len(got))
		} else {
			equal(t, want, got)
		}
	}
}

func TestReencodeEntries(t *testing.T) {
	entries := []EntryV3{{0, 400, 10, 1}, {1, 500, 20, 2}}

	reencoded, result, datalen, addressed, contents := ReencodeEntries(entries)

	equal(t, []SrcDstRange{{400, 0, 10}, {500, 10, 20}}, result)
	equal(t, []EntryV3{{0, 0, 10, 1}, {1, 10, 20, 2}}, reencoded)
	equal(t, uint64(30), datalen)
	equal(t, uint64(3), addressed)
	equal(t, uint64(2), contents)
}

func TestReencodeEntriesDuplicate(t *testing.T) {
	entries := []EntryV3{{0, 400, 10, 1}, {1, 500, 20, 1}, {2, 400, 10, 1}}

	reencoded, result, datalen, addressed, contents := ReencodeEntries(entries)

	equal(t, []SrcDstRange{{400, 0, 10}, {500, 10, 20}}, result)
	equal(t, []EntryV3{{0, 0, 10, 1}, {1, 10, 20, 1}, {2, 0, 10, 1}}, reencoded)
	equal(t, uint64(30), datalen)
	equal(t, uint64(3), addressed)
	equal(t, uint64(2), contents)
}

func TestReencodeContiguous(t *testing.T) {
	_, result, _, _, _ := ReencodeEntries([]EntryV3{{0, 400, 10, 0}, {1, 410, 20, 0}})
	equal(t, []SrcDstRange{{400, 0, 30}}, result)
}

func TestMergeRanges(t *testing.T) {
	result, totalTransferBytes := MergeRanges([]SrcDstRange{{0, 0, 50}, {60, 60, 60}}, 0.1)

	equal(t, 1, result.Len())
	equal(t, uint64(120), totalTransferBytes)
	front := result.Front().Value.(OverfetchRange)
	equal(t, SrcDstRange{0, 0, 120}, front.Rng)
	equal(t, []CopyDiscard{{50, 10}, {60, 0}}, front.CopyDiscards)
}

func TestMergeRangesMultiple(t *testing.T) {
	result, totalTransferBytes := MergeRanges([]SrcDstRange{{0, 0, 50}, {60, 60, 10}, {80, 80, 10}}, 0.3)
	front := result.Front().Value.(OverfetchRange)
	equal(t, uint64(90), totalTransferBytes)
	equal(t, 1, result.Len())
	equal(t, SrcDstRange{0, 0, 90}, front.Rng)
	equal(t, 3, len(front.CopyDiscards))
}

func TestMergeRangesNonSrcOrdered(t *testing.T) {
	result, _ := MergeRanges([]SrcDstRange{{20, 0, 50}, {0, 60, 50}}, 0.1)
	equal(t, 2, result.Len())
}

func TestMergeRangesEdgeCases(t *testing.T) {
	result, total := MergeRanges(nil, 0.5)
	equal(t, 0, result.Len())
	equal(t, uint64(0), total)

	// a negative budget merges nothing and does not panic
	result, _ = MergeRanges([]SrcDstRange{{0, 0, 50}, {60, 50, 60}}, -1)
	equal(t, 2, result.Len())
}

func TestRelevantEntriesLeavesMatchReference(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	lastTile := ZxyToID(5, 0, 0)
	for round := 0; round < 200; round++ {
		bitmap := roaring64.New()
		for i := 0; i < r.Intn(40); i++ {
			bitmap.Add(uint64(r.Intn(int(lastTile))))
		}
		var dir []EntryV3
		id := uint64(r.Intn(20))
		for id < lastTile && len(dir) < 30 {
			dir = append(dir, EntryV3{TileID: id, Offset: uint64(len(dir)), Length: 1})
			id += uint64(1 + r.Intn(60))
		}

		var want []EntryV3
		for idx, e := range dir {
			tmp := roaring64.New()
			if idx == len(dir)-1 {
				tmp.AddRange(e.TileID, lastTile)
			} else {
				tmp.AddRange(e.TileID, dir[idx+1].TileID)
			}
			if bitmap.Intersects(tmp) {
				want = append(want, e)
			}
		}
		_, got := RelevantEntries(bitmap, 4, dir)
		if len(want) == 0 {
			equal(t, 0, len(got))
		} else {
			equal(t, want, got)
		}
	}
}

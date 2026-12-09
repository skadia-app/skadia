package pmtiles

import "testing"

func TestZxyToID(t *testing.T) {
	equal(t, uint64(0), ZxyToID(0, 0, 0))
	equal(t, uint64(1), ZxyToID(1, 0, 0))
	equal(t, uint64(2), ZxyToID(1, 0, 1))
	equal(t, uint64(3), ZxyToID(1, 1, 1))
	equal(t, uint64(4), ZxyToID(1, 1, 0))
	equal(t, uint64(5), ZxyToID(2, 0, 0))
}

func TestIDToZxy(t *testing.T) {
	z, x, y := IDToZxy(0)
	equal(t, [3]uint32{0, 0, 0}, [3]uint32{uint32(z), x, y})
	z, x, y = IDToZxy(1)
	equal(t, [3]uint32{1, 0, 0}, [3]uint32{uint32(z), x, y})
	z, x, y = IDToZxy(19078479)
	equal(t, [3]uint32{12, 3423, 1763}, [3]uint32{uint32(z), x, y})
}

func TestManyTileIDs(t *testing.T) {
	for z := uint8(0); z < 10; z++ {
		for x := uint32(0); x < 1<<z; x++ {
			for y := uint32(0); y < 1<<z; y++ {
				rz, rx, ry := IDToZxy(ZxyToID(z, x, y))
				if z != rz || x != rx || y != ry {
					t.Fatalf("fail on %d %d %d", z, x, y)
				}
			}
		}
	}
}

func TestExtremes(t *testing.T) {
	for tz := uint8(0); tz < 32; tz++ {
		dim := uint32(1)<<tz - 1
		for _, c := range [][2]uint32{{0, 0}, {dim, 0}, {0, dim}, {dim, dim}} {
			z, x, y := IDToZxy(ZxyToID(tz, c[0], c[1]))
			equal(t, [3]uint32{uint32(tz), c[0], c[1]}, [3]uint32{uint32(z), x, y})
		}
	}
}

func TestParentID(t *testing.T) {
	equal(t, ZxyToID(0, 0, 0), ParentID(ZxyToID(1, 0, 0)))

	for _, c := range []struct {
		pz     uint8
		px, py uint32
	}{{1, 0, 0}, {1, 0, 1}, {1, 1, 0}, {1, 1, 1}, {18, 500, 1}, {18, 1, 500}, {18, 2, 500}} {
		for dx := uint32(0); dx < 2; dx++ {
			for dy := uint32(0); dy < 2; dy++ {
				child := ZxyToID(c.pz+1, c.px*2+dx, c.py*2+dy)
				equal(t, ZxyToID(c.pz, c.px, c.py), ParentID(child))
			}
		}
	}
}

// The descendants of one tile form one contiguous id range per zoom; the
// partition of the offline map relies on it.
func TestDescendantsAreContiguous(t *testing.T) {
	const cx, cy = 33, 21 // a z6 tile
	for z := uint8(7); z <= 11; z++ {
		shift := z - 6
		lo, hi := ^uint64(0), uint64(0)
		count := uint64(0)
		for x := uint32(cx) << shift; x < uint32(cx+1)<<shift; x++ {
			for y := uint32(cy) << shift; y < uint32(cy+1)<<shift; y++ {
				id := ZxyToID(z, x, y)
				lo, hi = min(lo, id), max(hi, id)
				count++
			}
		}
		equal(t, count, hi-lo+1)
	}
}

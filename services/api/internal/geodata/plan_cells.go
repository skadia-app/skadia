package geodata

import (
	"slices"
)

// planCells follows, through the steps of a preview, which desired cells of
// the area the derived steps would build: the missing, failed and outdated
// cells read before the run, grown by what earlier steps change (an import
// outdates every cell its data feeds, a new elevation cell the routing tiles
// that read it, a rebuilt coverage cell its routing tile).
type planCells struct {
	a       Area
	in      areaInputs
	sets    map[CellKind]map[string]bool
	whole   map[CellKind]bool // every desired cell of the bbox
	policy  Policy
	claimed claimedCells
}

// claimedCells are, per kind, the cells that areas earlier in a preview
// build or download. The areas of one preview are applied by one run: the
// first of them that builds a shared cell builds it from the map data of all
// of them (the grid pass runs after every import), a later one finds it
// current, and an elevation cell or a segment downloaded once is present for
// the next. Only a forced rebuild builds a claimed cell again.
type claimedCells map[CellKind]map[string]bool

func newPlanCells(a Area, in areaInputs, claimed claimedCells) *planCells {
	if claimed == nil {
		claimed = claimedCells{}
	}
	c := &planCells{a: a, in: in, sets: map[CellKind]map[string]bool{}, whole: map[CellKind]bool{}, policy: in.policy,
		claimed: claimed}
	for kind, st := range in.build {
		set := map[string]bool{}
		for _, id := range st.All() {
			set[id] = true
		}
		c.sets[kind] = set
	}
	return c
}

// count returns the number of cells of kind the step builds; all: every
// desired cell (forced rebuild). Without cell ids read (no version
// environment), the missing and failed cells of the counts stand in.
func (c *planCells) count(kind CellKind, all bool) int {
	total := c.in.cells[kind].Total
	if all || c.whole[kind] {
		return total
	}
	cc := c.in.cells[kind]
	return min(max(len(c.sets[kind]), cc.Total-cc.Present-cc.Empty), total)
}

// ids returns the cells of kind that count counts, when they are known by
// id: every desired cell for all or after an import, else the cells read
// before the run grown by the earlier steps. nil when only the counts are
// known (no cell status of the kind).
func (c *planCells) ids(kind CellKind, all bool) map[string]bool {
	if all || c.whole[kind] {
		set := map[string]bool{}
		for _, id := range CellIDsFor(kind, c.a.BBox) {
			set[id] = true
		}
		return set
	}
	if _, ok := c.in.build[kind]; !ok {
		return nil
	}
	if c.sets[kind] == nil {
		return map[string]bool{}
	}
	return c.sets[kind]
}

// missingIDs returns the desired cells of kind that are missing or failed
// (the cells a download asks for); nil without a cell status of the kind.
func (c *planCells) missingIDs(kind CellKind) map[string]bool {
	st, ok := c.in.build[kind]
	if !ok {
		return nil
	}
	set := map[string]bool{}
	for _, id := range slices.Concat(st.Missing, st.Failed) {
		set[id] = true
	}
	return set
}

// take leaves out of a step over the cells ids (n of them, added not on disk
// yet) those an earlier area of the preview builds or downloads already, and
// claims the others for the areas after. It returns the cells the step works
// on and adds. A forced rebuild (all) works on the claimed cells again but
// adds none of them, as they are on disk by then. skip reports that every
// cell was claimed: a download step has nothing left. Without ids nothing is
// left out.
func (c *planCells) take(kind CellKind, ids map[string]bool, n, added int, all bool) (int, int, bool) {
	if ids == nil {
		return n, added, false
	}
	claimed := c.claimed[kind]
	if claimed == nil {
		claimed = map[string]bool{}
		c.claimed[kind] = claimed
	}
	notOnDisk := c.missingIDs(kind)
	dup, dupAdded := 0, 0
	for id := range ids {
		if !claimed[id] {
			claimed[id] = true
			continue
		}
		dup++
		if notOnDisk[id] {
			dupAdded++
		}
	}
	if dup == 0 {
		return n, added, false
	}
	if !all {
		n = max(n-dup, 0)
	}
	added = min(n, max(added-dupAdded, 0))
	return n, added, n == 0
}

func (c *planCells) imported() {
	for _, kind := range importFedKinds(c.policy) {
		c.whole[kind] = true
	}
}

// demAdded adds the routing tiles that read the n elevation cells the
// download adds (a tile reads its cell and the eight neighbours).
func (c *planCells) demAdded(n int) {
	if n <= 0 {
		return
	}
	st, ok := c.in.build[KindDEMCell]
	if !ok {
		c.whole[KindRoutingTile] = true
		return
	}
	var added []Cell
	for _, id := range append(slices.Clone(st.Missing), st.Failed...) {
		if cell, err := ParseCell(KindDEMCell, id); err == nil {
			added = append(added, cell)
		}
	}
	c.addTilesNear(added)
}

// coverageBuilt adds the routing tiles of the coverage cells built.
func (c *planCells) coverageBuilt(all bool) {
	if all || c.whole[KindCoverageTile] {
		c.whole[KindRoutingTile] = true
		return
	}
	set := c.tileSet()
	for id := range c.sets[KindCoverageTile] {
		set[id] = true // coverage and routing tiles share ids
	}
}

func (c *planCells) tileSet() map[string]bool {
	set := c.sets[KindRoutingTile]
	if set == nil {
		set = map[string]bool{}
		c.sets[KindRoutingTile] = set
	}
	return set
}

// addTilesNear adds the desired routing tiles that lie within one degree of
// one of the given 1° cells.
func (c *planCells) addTilesNear(near []Cell) {
	set := c.tileSet()
	for _, cell := range CellsFor(KindRoutingTile, c.a.BBox) {
		for _, n := range near {
			if abs(cell.Lat-n.Lat) <= 1 && abs(cell.Lon-n.Lon) <= 1 {
				set[cell.ID()] = true
				break
			}
		}
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

package geodata

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// offlineWorkKind is the category of a unit of work, in the order of the
// work list: (e) and (f) spend the download budget, (c) and (d) are built
// beyond it.
type offlineWorkKind int

const (
	offlineRemove   offlineWorkKind = iota // (a) a cell no offline area touches, the overview without areas
	offlineShrink                          // (b) cut from the cell's own archive
	offlineOverview                        // (c) the overview when missing or part of the move
	offlineChange                          // (d) cause change, or a pending area refresh
	offlineRefresh                         // (e) cause refresh (app update), budgeted
	offlineMove                            // (f) move work, budgeted
)

// offlineBuildRule says which build a unit downloads from.
type offlineBuildRule int

const (
	offlineFromTarget offlineBuildRule = iota // rule 3: the target while served, else Resolve
	offlineFromLatest                         // rule 1: the newest served build
	offlineFromMove                           // rule 2: the move's target, re-resolved when expired
	offlineFromOwn                            // rule 4: the cell's own archive
)

// offlineWork is one unit of the work list.
type offlineWork struct {
	kind        offlineWorkKind
	target      offlinemap.Target
	spec        offlinemap.CellSpec // desired inputs (cells only)
	refs        []offlinemap.InputRef
	fingerprint string
	rule        offlineBuildRule
	// rowKey is the key the row had when the list was made; a claimed row
	// with another key was changed by someone else and is left alone.
	rowKey *string
}

func (w offlineWork) budgeted() bool { return w.kind == offlineRefresh || w.kind == offlineMove }

func (w offlineWork) downloads() bool { return w.kind != offlineRemove && w.rule != offlineFromOwn }

// overviewFingerprint is the fingerprint of the overview: it has no inputs,
// so only the schema major changes it.
func overviewFingerprint() string { return offlinemap.FingerprintOf(nil, offlinemap.SchemaMajor) }

// offlinePlan is what a run decides from the rows it read.
type offlinePlan struct {
	desired   OfflineDesired
	areas     map[string]OfflineArea
	state     offlineState
	rows      map[string]*offlineCellRow
	automatic bool
}

func newOfflinePlan(desired OfflineDesired, st offlineState, rows map[string]*offlineCellRow, automatic bool) *offlinePlan {
	p := &offlinePlan{desired: desired, areas: map[string]OfflineArea{}, state: st, rows: rows, automatic: automatic}
	for _, a := range desired.Areas {
		p.areas[a.ID] = a
	}
	return p
}

// skipped reports whether an automatic run leaves the row alone: it waits
// for a decision or for its retry time.
func (p *offlinePlan) skipped(r *offlineCellRow) bool {
	if !p.automatic || r == nil || r.Err == nil {
		return false
	}
	return waitsForDecision(r.Err) || (r.NextAttemptAt != nil && r.NextAttemptAt.After(p.state.Now))
}

// anyAutoUpdate reports whether one of the inputs is an area with
// auto_update.
func (p *offlinePlan) anyAutoUpdate(spec *offlinemap.CellSpec) bool {
	if spec == nil {
		return false
	}
	for _, in := range spec.Inputs {
		if p.areas[in.ID].AutoUpdate {
			return true
		}
	}
	return false
}

// inMove reports whether a published cell (spec nil: the overview) is work
// of the current move: built before the move started, not on the target,
// and a member of the move. Every cell joins a move an admin asked for and
// a cell of another schema major joins any move; otherwise a cell joins
// only when one of its areas has auto_update (an age move).
func (p *offlinePlan) inMove(r *offlineCellRow, spec *offlinemap.CellSpec) bool {
	st := p.state
	if st.MoveSince == nil || r == nil || r.Key == nil {
		return false
	}
	if r.BuiltAt != nil && !r.BuiltAt.Before(*st.MoveSince) {
		return false
	}
	if st.TargetBuild != nil && r.Build != nil && *r.Build == *st.TargetBuild && onSchemaMajor(r.Schema) {
		return false
	}
	if spec == nil {
		return true
	}
	return st.MoveRequestedAt != nil || !onSchemaMajor(r.Schema) || p.anyAutoUpdate(spec)
}

// pendingRefresh reports whether a published cell was built before the
// "Aktualisieren" of one of its areas.
func (p *offlinePlan) pendingRefresh(r *offlineCellRow, spec offlinemap.CellSpec) bool {
	if r == nil || r.Key == nil {
		return false
	}
	for _, in := range spec.Inputs {
		at := p.areas[in.ID].RefreshRequestedAt
		if at != nil && (r.BuiltAt == nil || r.BuiltAt.Before(*at)) {
			return true
		}
	}
	return false
}

// sameAreaZooms reports whether two input lists hold the same
// (area_id, max_zoom) pairs: a fingerprint change between them is caused by
// geometry hashes or the schema major only (cause refresh).
func sameAreaZooms(a, b []offlinemap.InputRef) bool {
	key := func(refs []offlinemap.InputRef) []string {
		out := make([]string, len(refs))
		for i, r := range refs {
			out[i] = r.AreaID + "\x00" + strconv.Itoa(r.MaxZoom)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(key(a), key(b))
}

// workList returns the units of the run in the order they are worked. A
// cell whose fingerprint and build are what they should be and that has no
// pending area refresh is never in it.
func (p *offlinePlan) workList() []offlineWork {
	var work []offlineWork
	for name, r := range p.rows {
		if name == offlinemap.OverviewID {
			if !p.desired.Overview {
				work = append(work, offlineWork{kind: offlineRemove, target: offlinemap.OverviewTarget, rowKey: r.Key})
			}
			continue
		}
		c, err := offlinemap.ParseCellID(name)
		if err != nil {
			continue // the table's check forbids it
		}
		if _, ok := p.desired.Cells[c]; !ok {
			work = append(work, offlineWork{kind: offlineRemove, target: offlinemap.CellTarget(c), rowKey: r.Key})
		}
	}
	if p.desired.Overview {
		r := p.rows[offlinemap.OverviewID]
		moving := p.inMove(r, nil)
		if (r == nil || r.Key == nil || moving) && !p.skipped(r) {
			w := offlineWork{kind: offlineOverview, target: offlinemap.OverviewTarget, fingerprint: overviewFingerprint(),
				refs: []offlinemap.InputRef{}, rule: offlineFromTarget}
			if r != nil {
				w.rowKey = r.Key
			}
			if moving {
				w.rule = offlineFromMove
			}
			work = append(work, w)
		}
	}
	for c, spec := range p.desired.Cells {
		r := p.rows[c.String()]
		if p.skipped(r) {
			continue
		}
		refs := spec.InputRefs()
		w := offlineWork{target: offlinemap.CellTarget(c), spec: spec, refs: refs,
			fingerprint: offlinemap.FingerprintOf(refs, offlinemap.SchemaMajor)}
		if r != nil {
			w.rowKey = r.Key
		}
		if r == nil || r.Key == nil {
			w.kind, w.rule = offlineChange, offlineFromTarget
			work = append(work, w)
			continue
		}
		moving := p.inMove(r, &spec)
		moveRule := offlineFromTarget
		if moving {
			moveRule = offlineFromMove
		}
		switch {
		case p.pendingRefresh(r, spec):
			// Rule 1: the newest served build, never a shrink.
			w.kind, w.rule = offlineChange, offlineFromLatest
		case r.Fingerprint == nil || *r.Fingerprint != w.fingerprint:
			switch {
			case !moving && onSchemaMajor(r.Schema) && r.Build != nil && offlinemap.ShrinkableFrom(refs, r.Inputs):
				w.kind, w.rule = offlineShrink, offlineFromOwn
			case sameAreaZooms(refs, r.Inputs):
				w.kind, w.rule = offlineRefresh, moveRule
			default:
				w.kind, w.rule = offlineChange, moveRule
			}
		case moving:
			w.kind, w.rule = offlineMove, offlineFromMove
		default:
			continue
		}
		work = append(work, w)
	}
	slices.SortFunc(work, func(a, b offlineWork) int {
		if c := cmp.Compare(a.kind, b.kind); c != 0 {
			return c
		}
		if a.target.Overview != b.target.Overview {
			if a.target.Overview {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.target.Cell.TileID(), b.target.Cell.TileID())
	})
	return work
}

// moveTrigger returns why a move starts at this run: "admin" (POST /offline/update after the current move started),
// "schema" (published cells of another major while no move toward the
// supported major runs), "age" (no move; the oldest build of the cells of
// auto-update areas is older than refreshDays), or "". A cell that waits
// for a decision triggers nothing: it does not hold a move open either, so
// it would start a move of the whole map at every run.
func (p *offlinePlan) moveTrigger(refreshDays int) string {
	st := p.state
	if !p.desired.Overview {
		return ""
	}
	if st.MoveRequestedAt != nil && (st.MoveSince == nil || st.MoveRequestedAt.After(*st.MoveSince)) {
		return "admin"
	}
	present := func(r *offlineCellRow) bool { return r != nil && r.Key != nil && !waitsForDecision(r.Err) }
	if st.MoveSince == nil || !onSchemaMajor(st.TargetSchema) {
		oldMajor := false
		if r := p.rows[offlinemap.OverviewID]; present(r) && !onSchemaMajor(r.Schema) {
			oldMajor = true
		}
		for c := range p.desired.Cells {
			if r := p.rows[c.String()]; present(r) && !onSchemaMajor(r.Schema) {
				oldMajor = true
				break
			}
		}
		if oldMajor {
			return "schema"
		}
	}
	if st.MoveSince != nil {
		return ""
	}
	limit := st.Now.AddDate(0, 0, -refreshDays)
	for c, spec := range p.desired.Cells {
		r := p.rows[c.String()]
		if !present(r) || r.Build == nil || !p.anyAutoUpdate(&spec) {
			continue
		}
		day, err := time.Parse("20060102", *r.Build)
		if err == nil && day.Before(limit) {
			return "age"
		}
	}
	return ""
}

// moveOpen reports whether the current move still has a cell an automatic
// run may build for it: cells that wait for a decision or failed with
// schema_mismatch do not hold it open.
func (p *offlinePlan) moveOpen() bool {
	if p.state.MoveSince == nil {
		return false
	}
	open := func(r *offlineCellRow, spec *offlinemap.CellSpec) bool {
		if !p.inMove(r, spec) {
			return false
		}
		return !waitsForDecision(r.Err) && (r.Err == nil || r.Err.Code != CodeSchemaMismatch)
	}
	if p.desired.Overview && open(p.rows[offlinemap.OverviewID], nil) {
		return true
	}
	for c, spec := range p.desired.Cells {
		if open(p.rows[c.String()], &spec) {
			return true
		}
	}
	return false
}

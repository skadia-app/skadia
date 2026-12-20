package geodata

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// planRules is what the admin actions read from the database besides the
// area row, for the stored areas a preview changes.
type planRules struct {
	running   map[string]*Attempt // attempt of the run applying the area
	ownSource map[string]bool     // a source file of its own is on disk
	// rects are the hypothetical rectangle areas of the preview's adds, by
	// index of their change (rectangleAdds).
	rects map[int]Area
	// buildsSegments is the segment mode of the policy (the rebuild rule
	// and the features an add or an edit may have, CheckSegmentMode).
	buildsSegments bool
}

// segmentMode returns the segment mode of the policy.
func (r planRules) segmentMode() string {
	if r.buildsSegments {
		return BRouterModeBuild
	}
	return BRouterModeDownload
}

// rectangleAdds validates the rectangle adds of a preview and chooses their
// sources. It returns the hypothetical areas by change index, with ids
// new-<n> (n counts the rectangle adds from 1), and the warnings of the
// source choice with param area. Errors: *AreaError CodeBBoxInvalid or
// CodeNoSource, ErrInvalidArea for the label, the feature and category
// errors.
func (e PlanEnv) rectangleAdds(ctx context.Context, changes []PlanChange) (map[int]Area, []PlanWarning, error) {
	out := map[int]Area{}
	var warns []PlanWarning
	n := 0
	for i, c := range changes {
		if c.Op != ChangeAdd || c.Area == nil || c.Area.Kind != AreaKindBBox {
			continue
		}
		n++
		id := fmt.Sprintf("new-%d", n)
		if c.Area.BBox == nil {
			return nil, nil, &AreaError{Code: CodeBBoxInvalid,
				Params:  map[string]any{"rule": RectangleRuleRange, "max_sq_deg": e.maxBBoxSqDeg()},
				Message: "rectangle: bbox is required"}
		}
		b := *c.Area.BBox
		if err := b.ValidateRectangle(e.maxBBoxSqDeg()); err != nil {
			return nil, nil, err
		}
		if err := validLabel(c.Area.Label); err != nil {
			return nil, nil, err
		}
		fs, cats, err := parseAreaInput(c.Area)
		if err != nil {
			return nil, nil, err
		}
		choice, err := ChooseSources(ctx, e.DB, b)
		if err != nil {
			return nil, nil, err
		}
		warns = append(warns, warningsOfArea(id, choice.Warnings)...)
		a := Area{
			ID: id, Kind: AreaKindBBox, Label: c.Area.Label, BBox: b, Features: fs, Categories: cats,
			SourceIDs: choice.Sources, AutoUpdate: true, DesiredRev: 1,
		}
		if err := setNewAreaDetail(&a, c.Area.OfflineDetail); err != nil {
			return nil, nil, err
		}
		out[i] = a
	}
	return out, warns, nil
}

// warningsOfArea returns copies of the warnings with param area set to id.
func warningsOfArea(id string, ws []PlanWarning) []PlanWarning {
	out := make([]PlanWarning, 0, len(ws))
	for _, w := range ws {
		params := maps.Clone(w.Params)
		if params == nil {
			params = map[string]any{}
		}
		params["area"] = id
		out = append(out, PlanWarning{Code: w.Code, Params: params})
	}
	return out
}

func (e PlanEnv) maxBBoxSqDeg() float64 {
	if e.MaxBBoxSqDeg > 0 {
		return e.MaxBBoxSqDeg
	}
	return DefaultMaxBBoxSqDeg
}

// loadPlanRules reads the rules for the stored areas named by changes.
func loadPlanRules(ctx context.Context, q Querier, areas []Area, changes []PlanChange) (planRules, error) {
	r := planRules{running: map[string]*Attempt{}, ownSource: map[string]bool{}}
	for _, a := range areas {
		if !slices.ContainsFunc(changes, func(c PlanChange) bool { return c.Op != ChangeAdd && c.ID == a.ID }) {
			continue
		}
		running, err := runningAttempt(ctx, q, a)
		if err != nil {
			return planRules{}, err
		}
		if running != nil {
			r.running[a.ID] = running
		}
		if r.ownSource[a.ID], err = ownSourcePresent(ctx, q, a); err != nil {
			return planRules{}, err
		}
	}
	return r, nil
}

// applyChanges returns the areas as they would be after the changes, keyed
// by id, and the ids of the changed areas in the order of their first change.
func applyChanges(areas []Area, changes []PlanChange, now time.Time, rules planRules) (map[string]Area, []string, error) {
	byID := map[string]Area{}
	for _, a := range areas {
		byID[a.ID] = a
	}
	out := map[string]Area{}
	var order []string
	get := func(id string) (Area, error) {
		if a, ok := out[id]; ok {
			return a, nil
		}
		a, ok := byID[id]
		if !ok {
			return Area{}, ErrNotFound
		}
		return cloneArea(a), nil
	}
	for i, c := range changes {
		id := c.ID
		rect, isRect := rules.rects[i]
		if c.Op == ChangeAdd {
			if c.Area == nil {
				return nil, nil, fmt.Errorf("%w: add without area", ErrInvalidArea)
			}
			id = c.Area.RegionID
			if isRect {
				id = rect.ID
			}
		}
		var (
			a   Area
			err error
		)
		if c.Op == ChangeAdd {
			if _, ok := byID[id]; ok {
				return nil, nil, ErrAreaExists
			}
			if _, ok := out[id]; ok {
				return nil, nil, ErrAreaExists
			}
			if isRect {
				a = rect
			} else {
				a, err = hypotheticalNewArea(c.Area)
			}
			if err == nil {
				// As CreateArea refuses it.
				err = CheckSegmentMode(a.Features, rules.segmentMode())
			}
		} else {
			a, err = get(id)
			if err == nil {
				err = applyChange(&a, c, now, rules)
			}
		}
		if err != nil {
			return nil, nil, err
		}
		if _, ok := out[id]; !ok {
			order = append(order, id)
		}
		out[id] = a
	}
	return out, order, nil
}

func cloneArea(a Area) Area {
	a.Features = slices.Clone(a.Features)
	a.Categories = slices.Clone(a.Categories)
	a.SourceIDs = slices.Clone(a.SourceIDs)
	a.RequestedOps = slices.Clone(a.RequestedOps)
	return a
}

func hypotheticalNewArea(in *PlanAreaInput) (Area, error) {
	if in.Kind != "" && in.Kind != AreaKindCatalog {
		return Area{}, fmt.Errorf("%w: kind %q", ErrInvalidArea, in.Kind)
	}
	r, ok := osm.RegionByID(in.RegionID)
	if !ok || !ValidID(in.RegionID) {
		return Area{}, fmt.Errorf("%w: %q", ErrUnknownRegion, in.RegionID)
	}
	fs, cats, err := parseAreaInput(in)
	if err != nil {
		return Area{}, err
	}
	a := Area{
		ID: r.ID, Kind: AreaKindCatalog, Label: r.Label, BBox: RegionBBox(r), Features: fs, Categories: cats,
		SourceIDs: []string{r.ID}, AutoUpdate: true, DesiredRev: 1,
	}
	if err := setNewAreaDetail(&a, in.OfflineDetail); err != nil {
		return Area{}, err
	}
	return a, nil
}

// setNewAreaDetail sets the offline detail of a hypothetical new area as
// CreateArea does, and a map-only area applied at once (CreateArea inserts
// it so: geodata.reconcile has nothing to do for it).
func setNewAreaDetail(a *Area, requested *int) error {
	if err := checkOfflineDetail(requested); err != nil {
		return err
	}
	detail, err := offlineDetail(a.Features, requested, nil)
	if err != nil {
		return err
	}
	a.OfflineMaxZoom = detail
	if err := checkOfflineCells(*a); err != nil {
		return err
	}
	if IsMapOnly(a.Features) {
		a.AppliedRev = a.DesiredRev
	}
	return nil
}

// parseAreaInput returns the features and the normalized categories of an
// add.
func parseAreaInput(in *PlanAreaInput) ([]Feature, []string, error) {
	fs, err := ParseFeatures(in.Features)
	if err != nil {
		return nil, nil, err
	}
	if len(fs) == 0 {
		return nil, nil, &FeatureError{Code: CodeNoFeature}
	}
	if err := CheckRequirements(fs); err != nil {
		return nil, nil, err
	}
	cats := []string{}
	if in.Categories != nil {
		if cats, err = NormalizeCategories(*in.Categories); err != nil {
			return nil, nil, err
		}
	}
	return fs, cats, nil
}

// applyChange applies one change to a hypothetical area by the rules of the
// admin actions.
func applyChange(a *Area, c PlanChange, now time.Time, rules planRules) error {
	if a.HasOp(OpDelete) && c.Op != ChangeRemove && c.Op != ChangeRetry {
		return ErrAreaDeleting
	}
	running := rules.running[a.ID]
	addOp := func(op Op) { a.RequestedOps = SortOps(append(a.RequestedOps, op)) }
	switch c.Op {
	case ChangeUpdate:
		if c.Area == nil {
			return nil
		}
		next := a.Features
		if c.Area.Features != nil {
			fs, err := ParseFeatures(c.Area.Features)
			if err != nil {
				return err
			}
			next = fs
		}
		if err := checkOfflineDetail(c.Area.OfflineDetail); err != nil {
			return err
		}
		detail, err := offlineDetail(next, c.Area.OfflineDetail, a.OfflineMaxZoom)
		if err != nil {
			return err
		}
		hadOffline, oldDetail := a.HasFeature(FeatureOfflineMap), a.OfflineMaxZoom
		if c.Area.Features != nil {
			fs, err := ParseFeatures(c.Area.Features)
			if err != nil {
				return err
			}
			if len(fs) == 0 {
				return &FeatureError{Code: CodeNoFeature}
			}
			if err := CheckRequirements(fs); err != nil {
				return err
			}
			if !SameFeatures(a.Features, fs) {
				// As PatchArea refuses it.
				if err := CheckSegmentMode(fs, rules.segmentMode()); err != nil {
					return err
				}
				had, wants := a.HasFeature(FeatureOSMData), slices.Contains(fs, FeatureOSMData)
				if had && !wants && removeOSMNeeded(*a, running != nil, rules.ownSource[a.ID]) {
					addOp(OpRemoveOSM)
				}
				if wants && !had {
					if reRequested(running, OpRemoveOSM, false) {
						return ErrAreaWorking
					}
					a.RequestedOps = slices.DeleteFunc(a.RequestedOps, func(op Op) bool { return op == OpRemoveOSM })
				}
				// As EditArea: offline_map is built by geodata.offline_map,
				// a change of it alone leaves the area run nothing to do.
				if !SameFeatures(withoutOfflineMap(a.Features), withoutOfflineMap(fs)) {
					a.DesiredRev++
				}
				a.Features = SortFeatures(fs)
			}
		}
		a.OfflineMaxZoom = detail
		if offlineCellsChange(hadOffline, oldDetail, a.Features, detail) {
			// As PatchArea refuses it.
			if err := checkOfflineCells(*a); err != nil {
				return err
			}
		}
		if c.Area.Categories != nil {
			cats, err := NormalizeCategories(*c.Area.Categories)
			if err != nil {
				return err
			}
			if !SameCategories(a.Categories, cats) {
				a.DesiredRev++
			}
			a.Categories = cats
		}
	case ChangeRemove:
		if !a.HasOp(OpDelete) {
			addOp(OpDelete)
			a.DesiredRev++
		}
	case ChangeRefresh:
		// As RequestRefresh: split per feature.
		osmData, offline := a.HasFeature(FeatureOSMData), a.HasFeature(FeatureOfflineMap)
		if !osmData && !offline {
			return ErrNoOSMData
		}
		t := now
		if osmData {
			if reRequested(running, OpRedownload, true) {
				return ErrAreaWorking
			}
			a.RefreshRequestedAt = &t
		}
		if offline {
			a.OfflineRefreshRequestedAt = &t
		}
	case ChangeRedownload:
		if !a.HasFeature(FeatureOSMData) {
			return ErrNoOSMData
		}
		if reRequested(running, OpRedownload, false) {
			return ErrAreaWorking
		}
		t := now
		a.RefreshRequestedAt = &t
		addOp(OpRedownload)
	case ChangeRebuild:
		if !HasDerivedData(*a, rules.buildsSegments) {
			return ErrNothingToBuild
		}
		if reRequested(running, OpRebuild, false) {
			return ErrAreaWorking
		}
		addOp(OpRebuild)
		a.DesiredRev++
	case ChangeReimport:
		if !a.HasFeature(FeatureOSMData) {
			return ErrNoOSMData
		}
		if reRequested(running, OpReimport, false) {
			return ErrAreaWorking
		}
		addOp(OpReimport)
		a.DesiredRev++
	case ChangeRetry:
		if !a.Pending() {
			return ErrNothingPending
		}
	default:
		return fmt.Errorf("%w: change %q", ErrInvalidArea, c.Op)
	}
	return nil
}

package geodata

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// AreaPatch is an admin edit of an area; nil fields stay unchanged.
type AreaPatch struct {
	Features   []Feature // nil = unchanged; validated by the caller
	Categories *[]string // requested list; empty = all
	AutoUpdate *bool
	Label      *string
	// ConfirmRemoveOSM confirms that removing osm_data deletes the area's
	// map data; without it such a patch fails with ErrConfirmRequired.
	ConfirmRemoveOSM bool
	// OfflineMaxZoom is the new detail level of offline_map; nil keeps the
	// stored one (DefaultOfflineDetail when the area gains the feature).
	// Refused when the area has not and does not gain offline_map.
	OfflineMaxZoom *int
	// ConfirmLegacyReplace confirms that the managed offline map replaces
	// the manually placed archive when the area gains offline_map
	// (checkOfflineGain).
	ConfirmLegacyReplace bool
}

// PatchArea edits an area. A change of features or of the effective
// categories bumps the revision; removing osm_data also adds remove_osm
// (and needs ConfirmRemoveOSM) unless there is nothing to delete (never
// imported, no run applying the area, no source file of its own on disk);
// selecting osm_data again takes a waiting remove_osm back, and is refused
// with ErrAreaWorking while a running attempt already removes the data.
// Changed features must fit the stored segment mode (CheckSegmentMode).
// Label and auto_update never bump and never set the manual marker. Adding
// or removing offline_map, or changing its detail, does not bump either when
// it is the only change; it gives geodata.offline_map work (ActionEffect)
// and, when the area gains the feature, is checked with opts.Offline
// (checkOfflineGain). Gaining the feature or changing its detail is refused
// for an area whose geometry has no cells (CodeOfflineNoCells) and clears
// the errors of the area's cells (clearOfflineErrorsOf).
// Low-level: it does not check whether added features are offered; the API
// and planned changes edit areas through EditArea.
func PatchArea(ctx context.Context, db DB, id string, p AreaPatch, opts ActionOptions) (Area, error) {
	cats, err := checkPatch(p)
	if err != nil {
		return Area{}, err
	}
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		return patchLocked(ctx, tx, a, p, cats, opts.Offline)
	})
}

// checkPatch validates the parts of a patch that do not depend on the
// stored area and returns the normalized categories (nil when unchanged).
func checkPatch(p AreaPatch) ([]string, error) {
	var cats []string
	if p.Categories != nil {
		var err error
		if cats, err = NormalizeCategories(*p.Categories); err != nil {
			return nil, err
		}
	}
	if p.Label != nil {
		if err := validLabel(*p.Label); err != nil {
			return nil, err
		}
	}
	if p.Features != nil {
		if len(p.Features) == 0 {
			return nil, &FeatureError{Code: CodeNoFeature}
		}
		if err := CheckRequirements(p.Features); err != nil {
			return nil, err
		}
	}
	if err := checkOfflineDetail(p.OfflineMaxZoom); err != nil {
		return nil, err
	}
	return cats, nil
}

// patchLocked applies p (checked by checkPatch, cats its normalized
// categories) to the locked area a and returns the change for applyAction.
// gate is ActionOptions.Offline.
func patchLocked(ctx context.Context, tx pgx.Tx, a *Area, p AreaPatch, cats []string, gate *OfflineGate) (actionResult, error) {
	var res actionResult
	next := a.Features
	if p.Features != nil {
		next = p.Features
	}
	detail, err := offlineDetail(next, p.OfflineMaxZoom, a.OfflineMaxZoom)
	if err != nil {
		return actionResult{}, err
	}
	if p.Label != nil {
		a.Label = strings.TrimSpace(*p.Label)
	}
	if p.AutoUpdate != nil {
		a.AutoUpdate = *p.AutoUpdate
	}
	if p.Features != nil && !SameFeatures(a.Features, p.Features) {
		mode, err := lockedSegmentMode(ctx, tx)
		if err != nil {
			return actionResult{}, err
		}
		if err := CheckSegmentMode(p.Features, mode); err != nil {
			return actionResult{}, err
		}
		had, wants := a.HasFeature(FeatureOSMData), slices.Contains(p.Features, FeatureOSMData)
		if had != wants {
			running, err := runningAttempt(ctx, tx, *a)
			if err != nil {
				return actionResult{}, err
			}
			if had {
				own, err := ownSourcePresent(ctx, tx, *a)
				if err != nil {
					return actionResult{}, err
				}
				if removeOSMNeeded(*a, running != nil, own) {
					if !p.ConfirmRemoveOSM {
						return actionResult{}, ErrConfirmRequired
					}
					res.addOps = append(res.addOps, OpRemoveOSM)
				}
			} else {
				if reRequested(running, OpRemoveOSM, false) {
					return actionResult{}, ErrAreaWorking
				}
				res.removeOps = append(res.removeOps, OpRemoveOSM)
			}
		}
		hadOffline, wantsOffline := a.HasFeature(FeatureOfflineMap), slices.Contains(p.Features, FeatureOfflineMap)
		if wantsOffline && !hadOffline {
			if err := checkOfflineGain(ctx, tx, gate, p.ConfirmLegacyReplace); err != nil {
				return actionResult{}, err
			}
		}
		// offline_map is built by geodata.offline_map: a change of it alone
		// leaves geodata.reconcile nothing to do.
		if !SameFeatures(withoutOfflineMap(a.Features), withoutOfflineMap(p.Features)) {
			res.bump, res.work = true, true
		}
		res.offline = hadOffline != wantsOffline
		a.Features = SortFeatures(p.Features)
	}
	if !sameDetail(a.OfflineMaxZoom, detail) {
		res.offline = true
		a.OfflineMaxZoom = detail
	}
	if p.Categories != nil {
		if !SameCategories(a.Categories, cats) {
			res.bump, res.work = true, true
		}
		a.Categories = cats
	}
	if res.offline && a.HasFeature(FeatureOfflineMap) {
		// Gained or detail changed: its cells are to be built for it.
		if err := checkOfflineCells(*a); err != nil {
			return actionResult{}, err
		}
		if err := clearOfflineErrorsOf(ctx, tx, *a); err != nil {
			return actionResult{}, err
		}
	}
	return res, nil
}

// EditRequest is an edit of an area as the API and planned changes ask for
// it; nil fields stay unchanged. The features are given either as the new
// set (Features) or as a change of the stored set (AddFeatures,
// RemoveFeatures), never both.
type EditRequest struct {
	// Features is the new feature set (feature keys); nil = unchanged.
	Features []string
	// AddFeatures and RemoveFeatures change the stored set: the new set is
	// (stored ∪ AddFeatures) \ RemoveFeatures, computed on the locked row.
	// A feature the area has already, or lacks already, is no change.
	AddFeatures    []string
	RemoveFeatures []string
	Categories     *[]string // requested list; empty = all
	AutoUpdate     *bool
	Label          *string
	// ConfirmRemoveOSM confirms that removing osm_data deletes the area's
	// map data (AreaPatch.ConfirmRemoveOSM).
	ConfirmRemoveOSM bool
	// OfflineMaxZoom is the new detail level of offline_map
	// (AreaPatch.OfflineMaxZoom); given alone it changes the detail of an
	// area that has the feature.
	OfflineMaxZoom *int
	// ConfirmLegacyReplace is AreaPatch.ConfirmLegacyReplace.
	ConfirmLegacyReplace bool
}

// featureChange reports whether the request asks for a change of features.
func (r EditRequest) featureChange() bool {
	return r.Features != nil || len(r.AddFeatures) > 0 || len(r.RemoveFeatures) > 0
}

// ChangesFeatures reports whether the request touches the features or the
// categories, so that work may be pending after it (label and auto_update
// alone never leave work).
func (r EditRequest) ChangesFeatures() bool { return r.featureChange() || r.Categories != nil }

// EditArea is the one path that edits an area for the API (PATCH) and for a
// planned change. It parses the feature keys and, on the locked row,
// computes the new feature set, checks that every feature the area gains is
// offered by this server (configured is capabilities' Configured lookup;
// nil skips the check), that the set is not empty and its requirements are
// complete, and then applies the edit as PatchArea does: the desired_rev and
// requested_ops rules, the confirmation for removing osm_data, the segment
// mode, the offline detail and the checks of an area gaining offline_map
// (opts.Offline). Features the area keeps are accepted although no longer
// offered. Errors: ErrNotFound, ErrAreaDeleting, ErrAreaWorking,
// ErrConfirmRequired, *FeatureError, *CategoryError, *AreaError (the
// offline codes), ErrInvalidArea (label; both a set and a change of
// features).
func EditArea(ctx context.Context, db DB, id string, r EditRequest, configured func(capability string) bool,
	opts ActionOptions) (Area, error) {
	var set, add, remove []Feature
	var err error
	if r.Features != nil {
		if len(r.AddFeatures) > 0 || len(r.RemoveFeatures) > 0 {
			return Area{}, fmt.Errorf("%w: features given both as a set and as a change", ErrInvalidArea)
		}
		if set, err = ParseFeatures(r.Features); err != nil {
			return Area{}, err
		}
	}
	if add, err = ParseFeatures(r.AddFeatures); err != nil {
		return Area{}, err
	}
	if remove, err = ParseFeatures(r.RemoveFeatures); err != nil {
		return Area{}, err
	}
	for _, f := range add {
		if slices.Contains(remove, f) {
			return Area{}, &FeatureError{Code: CodeDuplicateFeature, Feature: f}
		}
	}
	// The stored set is not known yet: a given set is checked here as
	// PatchArea checks it, a change after the row is locked.
	p := AreaPatch{Features: set, Categories: r.Categories, AutoUpdate: r.AutoUpdate, Label: r.Label,
		ConfirmRemoveOSM: r.ConfirmRemoveOSM, OfflineMaxZoom: r.OfflineMaxZoom,
		ConfirmLegacyReplace: r.ConfirmLegacyReplace}
	cats, err := checkPatch(p)
	if err != nil {
		return Area{}, err
	}
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if len(add) > 0 || len(remove) > 0 {
			next := slices.DeleteFunc(append(slices.Clone(a.Features), add...),
				func(f Feature) bool { return slices.Contains(remove, f) })
			p.Features = SortFeatures(next)
			if len(p.Features) == 0 {
				return actionResult{}, &FeatureError{Code: CodeNoFeature}
			}
			if err := CheckRequirements(p.Features); err != nil {
				return actionResult{}, err
			}
		}
		if p.Features != nil && configured != nil {
			var gained []Feature
			for _, f := range p.Features {
				if !a.HasFeature(f) {
					gained = append(gained, f)
				}
			}
			if err := CheckOffered(gained, configured); err != nil {
				return actionResult{}, err
			}
		}
		return patchLocked(ctx, tx, a, p, cats, opts.Offline)
	})
}

package handler

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// planAreaRequest is the area part of a plan change: the body of POST
// /areas for add, of PATCH /areas/{id} for update. Fields that do not
// change the work (auto_update, ignore_disk_check, the label of a
// catalogue area or of an update) are accepted and ignored; the label of a
// rectangle add is checked as the add would check it.
type planAreaRequest struct {
	Kind            string        `json:"kind"`
	RegionID        string        `json:"region_id"`
	Label           *string       `json:"label"`
	BBox            *geodata.BBox `json:"bbox"`
	Features        []string      `json:"features"`
	Categories      *[]string     `json:"categories"`
	AutoUpdate      *bool         `json:"auto_update"`
	IgnoreDiskCheck bool          `json:"ignore_disk_check"`
	// OfflineDetail is planned as the write would take it.
	OfflineDetail *int `json:"offline_detail"`
	// ConfirmLegacyReplace is accepted and ignored: a preview stores
	// nothing (the warning offline_legacy_archive says what saving needs).
	ConfirmLegacyReplace bool `json:"confirm_legacy_replace"`
}

type planChangeRequest struct {
	Op   geodata.ChangeOp `json:"op"`
	ID   string           `json:"id"`
	Area *planAreaRequest `json:"area"`
}

type planRequest struct {
	Changes []planChangeRequest `json:"changes"`
}

// maxPlanChanges bounds one plan request.
const maxPlanChanges = 100

// Plan previews hypothetical changes: the steps per area with estimates,
// the totals per file system and whether they fit.
// POST /api/v1/admin/geodata/plan → 200 Plan; 404 unknown area; 409/422 as
// the actions would answer.
func (g *GeodataHandler) Plan(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req planRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	if len(req.Changes) == 0 || len(req.Changes) > maxPlanChanges {
		writeGeodataInvalid(w, fmt.Sprintf("changes must hold 1 to %d entries", maxPlanChanges))
		return
	}
	ctx := r.Context()
	changes := make([]geodata.PlanChange, 0, len(req.Changes))
	for _, c := range req.Changes {
		pc := geodata.PlanChange{Op: c.Op, ID: c.ID}
		if c.Area != nil {
			pc.Area = &geodata.PlanAreaInput{
				Kind: c.Area.Kind, RegionID: c.Area.RegionID, Features: c.Area.Features, Categories: c.Area.Categories,
				OfflineDetail: c.Area.OfflineDetail,
			}
		}
		switch c.Op {
		case geodata.ChangeAdd:
			if pc.Area == nil {
				writeGeodataInvalid(w, "an add change needs area")
				return
			}
			switch pc.Area.Kind {
			case geodata.AreaKindBBox:
				// The plan names a new rectangle new-<n>; an id or a region
				// of the request plays no part.
				pc.Area.RegionID = ""
				pc.Area.BBox = c.Area.BBox
				if c.Area.Label != nil {
					pc.Area.Label = *c.Area.Label
				}
			case "", geodata.AreaKindCatalog:
				if pc.Area.RegionID == "" {
					pc.Area.RegionID = c.ID
				}
				if _, err := offeredRegion(pc.Area.RegionID); err != nil {
					writeGeodataError(w, r, err)
					return
				}
			default:
				httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrInvalidArea,
					fmt.Sprintf("kind must be %q or %q", geodata.AreaKindCatalog, geodata.AreaKindBBox), nil)
				return
			}
			pc.ID = ""
			if err := g.checkPlanFeatures(ctx, pc.Area.Features, ""); err != nil {
				writeGeodataError(w, r, err)
				return
			}
		case geodata.ChangeUpdate:
			if pc.Area != nil && pc.Area.Features != nil {
				if err := g.checkPlanFeatures(ctx, pc.Area.Features, c.ID); err != nil {
					writeGeodataError(w, r, err)
					return
				}
			}
		case geodata.ChangeRemove, geodata.ChangeRefresh, geodata.ChangeRedownload,
			geodata.ChangeRebuild, geodata.ChangeReimport, geodata.ChangeRetry:
		default:
			writeGeodataInvalid(w, fmt.Sprintf("unknown change %q", c.Op))
			return
		}
		if c.Op != geodata.ChangeAdd && !geodata.ValidID(pc.ID) {
			writeGeodataError(w, r, geodata.ErrNotFound)
			return
		}
		changes = append(changes, pc)
	}
	plan, err := geodata.BuildPlan(ctx, g.planEnv(), changes)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, plan)
}

// checkPlanFeatures refuses features this server does not offer, as adding
// or editing the area would: for an existing area only the features it does
// not have yet.
func (g *GeodataHandler) checkPlanFeatures(ctx context.Context, keys []string, areaID string) error {
	fs, err := geodata.ParseFeatures(keys)
	if err != nil {
		return err
	}
	if g.Configured == nil {
		return nil
	}
	if areaID != "" {
		cur, err := geodata.GetArea(ctx, g.DB, areaID)
		if err != nil {
			return err
		}
		fs = slices.DeleteFunc(fs, cur.HasFeature)
	}
	return geodata.CheckOffered(fs, g.Configured)
}

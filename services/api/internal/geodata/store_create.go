package geodata

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// NewArea is an area an admin adds.
type NewArea struct {
	ID         string
	Kind       string // AreaKindCatalog or AreaKindBBox (NewRectangleID, CreateRectangleArea)
	Label      string
	BBox       BBox
	Features   []Feature // validated by the caller (ValidateFeatures with the server's capabilities)
	Categories []string  // requested list; normalized here (empty = all)
	AutoUpdate bool
	// Sources are the source files of the area; a catalogue area has one,
	// itself. A missing geo_sources row is created in state 'known'.
	Sources []NewSource
	// OfflineMaxZoom is the detail level of offline_map; nil takes
	// DefaultOfflineDetail. Refused without offline_map.
	OfflineMaxZoom *int
	// ConfirmLegacyReplace is the admin's confirmation that the managed
	// offline map replaces the manually placed archive (checkOfflineGain).
	ConfirmLegacyReplace bool
	// Approve, when set, approves a pending area request with the new area
	// in the same transaction (approveLocked); a request that is not
	// pending fails the add with ErrRequestNotPending and nothing is
	// created.
	Approve *RequestApproval
}

// NewSource names a source file and where it is downloaded from.
type NewSource struct {
	ID     string
	PBFURL string
}

// CreateArea adds an area: desired_rev 1, nothing applied, and the manual
// marker (adding is an admin action that leaves work pending). A map-only
// area (IsMapOnly) leaves geodata.reconcile nothing to do: it is inserted
// applied (applied_rev = desired_rev) and without the manual marker. Missing
// geo_sources rows are created; a map-only area keeps its sources too. The
// sources must fit the kind (ValidateAreaSources, every source an offered
// catalogue entry; else an *AreaError CodeSourcesInvalid), and the features
// must fit the stored segment mode (CheckSegmentMode: in build mode
// routing_brouter needs osm_data; else a *FeatureError
// CodeRequirementMissing). With offline_map the detail is checked
// (CodeOfflineDetailInvalid; CodeOfflineDetailWithoutFeature without the
// feature) and the area must be allowed to gain the feature
// (checkOfflineGain with opts.Offline, in the transaction that inserts the
// area, which also clears the errors of the area's cells:
// clearOfflineErrorsOf); an area whose geometry has no cells is refused
// (CodeOfflineNoCells). ErrAreaExists when the id is taken. With n.Approve the request is
// approved with the area (ErrRequestNotFound, ErrRequestNotPending,
// *AreaError CodeRequestNoteTooLong for its note).
func CreateArea(ctx context.Context, db DB, n NewArea, opts ActionOptions) (Area, error) {
	cats, err := NormalizeCategories(n.Categories)
	if err != nil {
		return Area{}, err
	}
	var approval RequestApproval
	if n.Approve != nil {
		approval = *n.Approve
		if approval.Note, err = requestNote(approval.Note); err != nil {
			return Area{}, err
		}
	}
	if len(n.Features) == 0 {
		return Area{}, &FeatureError{Code: CodeNoFeature}
	}
	if err := checkOfflineDetail(n.OfflineMaxZoom); err != nil {
		return Area{}, err
	}
	detail, err := offlineDetail(n.Features, n.OfflineMaxZoom, nil)
	if err != nil {
		return Area{}, err
	}
	if err := checkOfflineCells(Area{ID: n.ID, Kind: n.Kind, BBox: n.BBox, Features: n.Features,
		OfflineMaxZoom: detail}); err != nil {
		return Area{}, err
	}
	sourceIDs := make([]string, 0, len(n.Sources))
	for _, s := range n.Sources {
		if !ValidID(s.ID) || s.PBFURL == "" {
			return Area{}, fmt.Errorf("%w: source %q", ErrInvalidArea, s.ID)
		}
		if !slices.Contains(sourceIDs, s.ID) {
			sourceIDs = append(sourceIDs, s.ID)
		}
	}
	if err := validateNewAreaSources(n, sourceIDs); err != nil {
		return Area{}, err
	}
	var out Area
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if n.Approve != nil {
			if err := lockPendingRequest(ctx, tx, approval.RequestID); err != nil {
				return err
			}
		}
		mode, err := lockedSegmentMode(ctx, tx)
		if err != nil {
			return err
		}
		if err := CheckSegmentMode(n.Features, mode); err != nil {
			return err
		}
		if detail != nil {
			if err := checkOfflineGain(ctx, tx, opts.Offline, n.ConfirmLegacyReplace); err != nil {
				return err
			}
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return err
		}
		a := Area{
			ID: n.ID, Kind: n.Kind, Label: n.Label, BBox: n.BBox, Features: n.Features, Categories: cats,
			SourceIDs: sourceIDs, AutoUpdate: n.AutoUpdate, DesiredRev: 1, AppliedRev: 0,
			ManualRequestedAt: &now, ManualIgnoreDisk: opts.IgnoreDisk, OfflineMaxZoom: detail,
		}
		if IsMapOnly(SortFeatures(n.Features)) {
			// Nothing for geodata.reconcile: the offline map is built by its
			// own task.
			a.AppliedRev, a.ManualRequestedAt, a.ManualIgnoreDisk = a.DesiredRev, nil, false
		}
		if err := InsertAreaRow(ctx, tx, a); err != nil {
			return err
		}
		if detail != nil {
			if err := clearOfflineErrorsOf(ctx, tx, a); err != nil {
				return err
			}
		}
		// The new area may need cells an admin asked to delete.
		if _, err := ClearDesiredCleanupRequests(ctx, tx); err != nil {
			return err
		}
		for _, s := range n.Sources {
			if err := EnsureSource(ctx, tx, s.ID, s.PBFURL); err != nil {
				return err
			}
		}
		out, err = GetArea(ctx, tx, n.ID)
		if err != nil || n.Approve == nil {
			return err
		}
		_, err = approveLocked(ctx, tx, approval.RequestID, approval.AdminID, approval.Note, out)
		return err
	})
	if err == nil && opts.Effect != nil {
		*opts.Effect = ActionEffect{Reconcile: out.Pending(), Offline: out.HasFeature(FeatureOfflineMap)}
	}
	return out, err
}

// NewRectangle is a rectangle area an admin adds.
type NewRectangle struct {
	Label      string
	BBox       BBox
	Features   []Feature // validated by the caller (ValidateFeatures with the server's capabilities)
	Categories []string  // requested list; normalized by CreateArea (empty = all)
	AutoUpdate bool
	// OfflineMaxZoom and ConfirmLegacyReplace as in NewArea.
	OfflineMaxZoom       *int
	ConfirmLegacyReplace bool
	// Approve approves a pending area request with the new area
	// (NewArea.Approve).
	Approve *RequestApproval
}

// rectangleIDAttempts bounds the retries of CreateRectangleArea when a
// random id is taken.
const rectangleIDAttempts = 5

// CreateRectangleArea adds a rectangle area: it validates the rectangle
// (ValidateRectangle with maxSqDeg, the setting geodata.max_bbox_sq_deg) and
// the label, chooses the sources (ChooseSources) and creates the area under
// a new rectangle id (CreateArea). It returns the area and the warnings the
// change preview shows for the rectangle, with param area set to the new id:
// those of the source choice, then WarnInsideArea against the stored areas
// not being deleted. Errors: *AreaError with CodeBBoxInvalid or
// CodeNoSource, ErrInvalidArea for the label, the errors of CreateArea.
func CreateRectangleArea(ctx context.Context, db DB, n NewRectangle, maxSqDeg float64, opts ActionOptions) (Area, []PlanWarning, error) {
	if err := n.BBox.ValidateRectangle(maxSqDeg); err != nil {
		return Area{}, nil, err
	}
	if err := validLabel(n.Label); err != nil {
		return Area{}, nil, err
	}
	choice, err := ChooseSources(ctx, db, n.BBox)
	if err != nil {
		return Area{}, nil, err
	}
	stored, err := ListAreas(ctx, db)
	if err != nil {
		return Area{}, nil, err
	}
	stored = slices.DeleteFunc(stored, func(a Area) bool { return a.HasOp(OpDelete) })
	// Decided before the area exists, so it never counts itself.
	inside, err := insideAreaWarnings(ctx, db, n.BBox, "", stored)
	if err != nil {
		return Area{}, nil, err
	}
	sources := make([]NewSource, 0, len(choice.Sources))
	for _, id := range choice.Sources {
		r, _ := osm.RegionByID(id)
		sources = append(sources, NewSource{ID: id, PBFURL: r.URL})
	}
	for range rectangleIDAttempts {
		a, err := CreateArea(ctx, db, NewArea{
			ID: NewRectangleID(), Kind: AreaKindBBox, Label: n.Label, BBox: n.BBox, Features: n.Features,
			Categories: n.Categories, AutoUpdate: n.AutoUpdate, Sources: sources,
			OfflineMaxZoom: n.OfflineMaxZoom, ConfirmLegacyReplace: n.ConfirmLegacyReplace,
			Approve: n.Approve,
		}, opts)
		if errors.Is(err, ErrAreaExists) {
			continue
		}
		if err != nil {
			return Area{}, nil, err
		}
		return a, warningsOfArea(a.ID, append(slices.Clone(choice.Warnings), inside...)), nil
	}
	return Area{}, nil, ErrAreaExists
}

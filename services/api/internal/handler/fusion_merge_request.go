package handler

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// Only verified recordings may supply metadata or stream fields. Keep their
// original IDs even when the stream merge will expand a multisport recording.
type fusionMergeInput struct {
	userID         string
	req            FusionMergeRequest
	activities     map[string]*model.Activity
	metadataSource *model.Activity
	inheritedSport *database.FusionGroupSport
}

func (req FusionMergeRequest) hasGroup() bool {
	return req.GroupID != nil && *req.GroupID != ""
}

// A group always supplies a sport, either explicitly or via its primary.
func (req FusionMergeRequest) appliesSport() bool {
	return req.Sport != nil || req.hasGroup()
}

func (req FusionMergeRequest) validateShape() error {
	if len(req.Sources) < 2 {
		return errors.New("at least 2 sources required")
	}
	if len(req.Sources) > 6 {
		return errors.New("max 6 sources")
	}
	if len(req.FieldMap) == 0 {
		return errors.New("field_map must not be empty")
	}
	if req.TagsMerge && req.TagsSource != nil {
		return errors.New("tags_merge and tags_source are mutually exclusive")
	}
	return nil
}

func (req FusionMergeRequest) validateSelections() error {
	for field, sourceID := range req.FieldMap {
		if _, ok := validStreamFields[field]; !ok {
			return fmt.Errorf("unknown field: %s", field)
		}
		if sourceID != "fuse" && !slices.Contains(req.Sources, sourceID) {
			return fmt.Errorf("source %s not in sources list", sourceID)
		}
		if sourceID == "fuse" && field != "gps" {
			return errors.New("fuse only allowed for gps field")
		}
	}

	// tagsSource / titleSource / gearSource must reference one of the authorized sources.
	if req.TagsSource != nil && !slices.Contains(req.Sources, *req.TagsSource) {
		return errors.New("tags_source not in sources list")
	}
	if req.TitleSource != nil && !slices.Contains(req.Sources, *req.TitleSource) {
		return errors.New("title_source not in sources list")
	}
	if req.GearSource != nil && !slices.Contains(req.Sources, *req.GearSource) {
		return errors.New("gear_source not in sources list")
	}
	return nil
}

// Check the request shape before fetching activities, then validate the
// selections against the authorized set before opening the transaction.
func (h *Handler) prepareFusionMerge(w http.ResponseWriter, r *http.Request, userID string) (*fusionMergeInput, bool) {
	req, ok := httputil.DecodeJSON[FusionMergeRequest](w, r)
	if !ok {
		return nil, false
	}
	if err := req.validateShape(); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return nil, false
	}
	activities, ok := h.loadAndVerifyActivities(w, r, userID, req.Sources)
	if !ok {
		return nil, false
	}
	if err := req.validateSelections(); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return nil, false
	}

	// Validate group_id if provided.
	if req.hasGroup() {
		group, err := h.DB.GetRecordingGroup(r.Context(), *req.GroupID)
		if err != nil || group == nil {
			httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "recording group not found", fusionCodeSourceMissing, r.URL.Path)
			return nil, false
		}
		if group.UserID != userID {
			httputil.WriteError(w, http.StatusForbidden, "Forbidden", "not your recording group", r.URL.Path)
			return nil, false
		}
		req.GroupID = &group.ID
		if req.Sport != nil {
			// A legacy client can still send this. It is not part of the choice or audit.
			req.Sport.IsVirtual = nil
		}
	}

	return selectFusionSources(w, r, userID, req, activities)
}

func selectFusionSources(w http.ResponseWriter, r *http.Request, userID string, req FusionMergeRequest, activities map[string]*model.Activity) (*fusionMergeInput, bool) {
	// A merged recording owns its streams directly. Inheriting the
	// multisport container type would make clients look for nonexistent legs.
	var singleSources []string
	for _, id := range req.Sources {
		if activities[id].SportType != "multisport" {
			singleSources = append(singleSources, id)
		}
	}
	if len(singleSources) == 0 {
		if req.Sport == nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "choose a sport for the merged recording", r.URL.Path)
			return nil, false
		}
		singleSources = req.Sources
	}
	return &fusionMergeInput{
		userID:         userID,
		req:            req,
		activities:     activities,
		metadataSource: pickRichestSource(activities, singleSources),
	}, true
}

func (h *Handler) loadAndVerifyActivities(w http.ResponseWriter, r *http.Request, userID string, ids []string) (map[string]*model.Activity, bool) {
	activities := make(map[string]*model.Activity, len(ids))
	for _, id := range ids {
		act, err := h.DB.GetActivity(r.Context(), id)
		if err != nil || act == nil {
			httputil.WriteProblem(w, http.StatusNotFound, "Not Found", fmt.Sprintf("activity %s not found", id), fusionCodeSourceMissing, r.URL.Path)
			return nil, false
		}
		if act.UserID != userID {
			httputil.WriteError(w, http.StatusForbidden, "Forbidden", "not your activity", r.URL.Path)
			return nil, false
		}
		activities[id] = act
	}
	return activities, true
}

// checkSourcesTx rechecks mutable source state while holding the per-user
// fusion lock. A pending split has its own response with the split details.
func (m *fusionMergeInput) checkSourcesTx(w http.ResponseWriter, r *http.Request, tx pgx.Tx) bool {
	ctx := r.Context()
	req, userID := m.req, m.userID

	// Lock activities before touching gear, and lock any recording groups
	// first because membership changes update their activity flags.
	missing := "one or more source activities no longer exist"
	busy := "a source recording group or activity is being updated; retry fusion"
	var lockErr error
	if req.hasGroup() {
		missing = "recording group not found"
		busy = "a recording group member is being updated; retry fusion"
		lockErr = database.LockRecordingGroupForFusionTx(ctx, tx, userID, *req.GroupID)
	} else {
		lockErr = database.LockAdHocFusionSourcesTx(ctx, tx, userID, req.Sources, len(m.activities))
	}
	if lockErr != nil {
		if errors.Is(lockErr, database.ErrNotFound) {
			httputil.WriteProblem(w, http.StatusNotFound, "Not Found", missing, fusionCodeSourceMissing, r.URL.Path)
		} else if errors.Is(lockErr, database.ErrFusionSourceGroupChanged) {
			writeFusionConflict(w, r, fusionCodeSourcesChanged, publicerr.Text(lockErr))
		} else if dbErr, ok := errors.AsType[*pgconn.PgError](lockErr); ok && dbErr.Code == "55P03" {
			writeFusionConflict(w, r, fusionCodeBusy, busy)
		} else {
			slog.Error("fusion-merge: lock source activities failed", "error", lockErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "preflight failed", r.URL.Path)
		}
		return false
	}

	// A concurrent merge may have committed between loading the sources
	// and acquiring the lock.
	var alreadyFused, hasChild bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activity_fusion_memberships WHERE source_id = ANY($1)),
		        EXISTS(SELECT 1 FROM activities WHERE id = ANY($1) AND user_id = $2 AND parent_id IS NOT NULL)`,
		req.Sources, userID,
	).Scan(&alreadyFused, &hasChild); err != nil {
		slog.Error("fusion-merge: preflight query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "preflight failed", r.URL.Path)
		return false
	}
	if alreadyFused {
		writeFusionConflict(w, r, fusionCodeAlreadyMerged, ErrAlreadyFused.Error())
		return false
	}
	// Legacy fusion also uses parent_id, so check memberships first to keep
	// returning a conflict for a source already hidden by an earlier merge.
	if hasChild {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "select the whole recording instead of an individual leg", fusionCodeSourceIsLeg, r.URL.Path)
		return false
	}
	// A source that is being split in one step changes its window and
	// altitude meanwhile: merge it once the split is done.
	for _, id := range req.Sources {
		ps, err := database.PendingSplitTransition(ctx, tx, id)
		if err != nil {
			slog.Error("fusion-merge: pending split check failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "preflight failed", r.URL.Path)
			return false
		}
		if ps != nil {
			writeSplitInProgress(w, r, *ps)
			return false
		}
	}

	// Group mode: every source must be a member of the given group. The group
	// primary moves to the merged activity, and the post-commit group refresh
	// relies on the sources belonging to that group.
	if req.hasGroup() {
		var allMembers bool
		if err := tx.QueryRow(ctx,
			`SELECT bool_and(rgm.activity_id IS NOT NULL)
			   FROM unnest($2::uuid[]) AS src(id)
			   LEFT JOIN recording_group_members rgm
			     ON rgm.group_id = $1 AND rgm.activity_id = src.id`,
			*req.GroupID, req.Sources,
		).Scan(&allMembers); err != nil {
			slog.Error("fusion-merge: group membership check failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "group membership check failed", r.URL.Path)
			return false
		}
		if !allMembers {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "all sources must be members of the recording group", r.URL.Path)
			return false
		}
	}

	return true
}

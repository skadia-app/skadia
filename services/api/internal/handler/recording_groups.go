package handler

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// requireGroupOwner loads the recording group identified by the "id" URL param,
// checks that it belongs to userID and reports failures to the caller.
func (h *Handler) requireGroupOwner(w http.ResponseWriter, r *http.Request, userID, groupID string) bool {
	group, err := h.DB.GetRecordingGroup(r.Context(), groupID)
	if err != nil {
		slog.Error("get recording group", "group_id", groupID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get recording group", r.URL.Path)
		return false
	}
	if group == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "recording group not found", r.URL.Path)
		return false
	}
	if group.UserID != userID {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "access denied", r.URL.Path)
		return false
	}
	return true
}

// GetRecordingGroups godoc
// GET /api/v1/recording-groups?limit=50&offset=0
func (h *Handler) GetRecordingGroups(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	limit := recordingQueryInt(r, "limit", 50, 1, 1000)
	offset := recordingQueryInt(r, "offset", 0, 0, math.MaxInt)
	h.MaybeTriggerFusionQueueCompute(r.Context(), userID)

	groups, err := h.DB.GetRecordingGroupsForUser(r.Context(), userID, limit, offset)
	if err != nil {
		slog.Error("get recording groups", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get recording groups", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, groups)
}

// Out-of-range values use the same defaults as missing parameters.
func recordingQueryInt(r *http.Request, key string, fallback, low, high int) int {
	value, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil || value < low || value > high {
		return fallback
	}
	return value
}

// GetRecordingGroupOverview returns groups by trip date, including the total
// when the requested page is empty.
func (h *Handler) GetRecordingGroupOverview(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	limit := recordingQueryInt(r, "limit", 50, 1, 100)
	offset := recordingQueryInt(r, "offset", 0, 0, math.MaxInt)
	h.MaybeTriggerFusionQueueCompute(r.Context(), userID)

	overview := h.DB.GetRecordingGroupOverview
	if r.URL.Query().Get("sport_question") == "true" {
		overview = h.DB.GetRecordingGroupsWithSportQuestions
	}
	page, err := overview(r.Context(), userID, limit, offset)
	if err != nil {
		slog.Error("get recording group overview", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get recording group overview", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, page)
}

// GetRecordingGroup godoc
// GET /api/v1/recording-groups/{id}
func (h *Handler) GetRecordingGroup(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	groupID := chi.URLParam(r, "id")

	if !h.requireGroupOwner(w, r, userID, groupID) {
		return
	}
	group, err := h.DB.GetRecordingGroupDetails(r.Context(), userID, groupID)
	if err != nil {
		writeRecordingGroupError(w, r, "get recording group details", err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, group)
}

// GetRecordingGroupMembers godoc
// GET /api/v1/recording-groups/{id}/members
func (h *Handler) GetRecordingGroupMembers(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	groupID := chi.URLParam(r, "id")

	if !h.requireGroupOwner(w, r, userID, groupID) {
		return
	}

	members, err := h.DB.GetRecordingGroupMembers(r.Context(), groupID)
	if err != nil {
		slog.Error("get recording group members", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get recording group members", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, members)
}

// DissolveRecordingGroup godoc
// POST /api/v1/recording-groups/{id}/dissolve
func (h *Handler) DissolveRecordingGroup(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	groupID := chi.URLParam(r, "id")

	if !h.requireGroupOwner(w, r, userID, groupID) {
		return
	}

	if err := h.DB.DissolveRecordingGroup(r.Context(), userID, groupID); err != nil {
		writeRecordingGroupError(w, r, "dissolve recording group", err)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type releaseRecordingsRequest struct {
	ActivityIDs []string `json:"activity_ids"`
	ReleaseIDs  []string `json:"release_ids"`
}

// ReleaseRecordings removes exactly the remaining recordings shown in the confirmation.
// POST /api/v1/recording-groups/{id}/release
func (h *Handler) ReleaseRecordings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	body, ok := httputil.DecodeJSON[releaseRecordingsRequest](w, r)
	if !ok {
		return
	}
	groupID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil || len(body.ActivityIDs) == 0 || len(body.ReleaseIDs) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "group ID, activity_ids and release_ids are required", r.URL.Path)
		return
	}
	ids, ok := recordingActivityIDs(w, r, body.ActivityIDs)
	if !ok {
		return
	}
	release, ok := recordingActivityIDs(w, r, body.ReleaseIDs)
	if !ok {
		return
	}
	if len(ids) != len(body.ActivityIDs) || len(release) != len(body.ReleaseIDs) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "recording lists must not contain duplicates", r.URL.Path)
		return
	}
	group, err := h.DB.ReleaseRecordings(r.Context(), userID, groupID.String(), ids, release)
	if err != nil {
		writeRecordingGroupError(w, r, "release recordings", err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"group": group, "released_ids": release})
}

type setRecordingGroupPrimaryRequest struct {
	ActivityID string `json:"activity_id"`
	Automatic  bool   `json:"automatic"`
}

// SetRecordingGroupPrimary godoc
// PATCH /api/v1/recording-groups/{id}/primary
// Body: {"activity_id": "uuid"} to keep a member as the primary, or
// {"automatic": true} to let the automatic rule choose now and after every
// change of the members.
func (h *Handler) SetRecordingGroupPrimary(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	groupID := chi.URLParam(r, "id")

	body, ok := httputil.DecodeJSON[setRecordingGroupPrimaryRequest](w, r)
	if !ok {
		return
	}

	if body.Automatic == (body.ActivityID != "") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "either activity_id or automatic is required", r.URL.Path)
		return
	}

	if !h.requireGroupOwner(w, r, userID, groupID) {
		return
	}

	var err error
	if body.Automatic {
		err = h.DB.SetRecordingGroupPrimaryAuto(r.Context(), userID, groupID)
	} else {
		err = h.DB.SetRecordingGroupPrimary(r.Context(), userID, groupID, body.ActivityID)
	}
	if err != nil {
		writeRecordingGroupError(w, r, "set recording group primary", err)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type setRecordingGroupSportTypeRequest struct {
	SportType  string  `json:"sport_type"`
	SubType    *string `json:"sub_type"`
	IsElectric *bool   `json:"is_electric"`
	IsIndoor   *bool   `json:"is_indoor"`
	IsVirtual  *bool   `json:"is_virtual"`
}

// SetRecordingGroupSportType godoc
// PATCH /api/v1/recording-groups/{id}/sport-type
// Body: {"sport_type": "cycling", "sub_type": "mountain", "is_electric": true}
func (h *Handler) SetRecordingGroupSportType(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	groupID := chi.URLParam(r, "id")

	body, ok := httputil.DecodeJSON[setRecordingGroupSportTypeRequest](w, r)
	if !ok {
		return
	}

	if !h.requireGroupOwner(w, r, userID, groupID) {
		return
	}

	tuple := database.RecordingGroupSportTuple{}
	if body.SportType != "" {
		rawSubType := ""
		if body.SubType != nil {
			rawSubType = *body.SubType
		}
		normalized, patch, err := sport.NormalizeSelectableSportTuple(body.SportType, rawSubType)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		if normalized.SportType == "multisport" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "choose a sport for the recording group", r.URL.Path)
			return
		}
		tuple.SportType = normalized.SportType
		if normalized.SubType != "" {
			tuple.SubType = &normalized.SubType
		}
		tuple.IsElectric = body.IsElectric
		tuple.IsIndoor = body.IsIndoor
		tuple.IsVirtual = body.IsVirtual
		if patch.IsElectric != nil {
			tuple.IsElectric = patch.IsElectric
		}
		if patch.IsIndoor != nil {
			tuple.IsIndoor = patch.IsIndoor
		} else if sport.IsIndoor(normalized.SportType, normalized.SubType) && tuple.IsIndoor == nil {
			v := true
			tuple.IsIndoor = &v
		}
	} else {
		tuple.IsElectric = body.IsElectric
		tuple.IsIndoor = body.IsIndoor
		tuple.IsVirtual = body.IsVirtual
	}

	changed, err := h.DB.SetRecordingGroupSportType(r.Context(), userID, groupID, tuple)
	if err != nil {
		writeRecordingGroupError(w, r, "set recording group sport type", err)
		return
	}
	if err := h.refreshChosenSports(r.Context(), userID, changed, deferActivityFileRefresh(r)); err != nil {
		slog.Warn("group sport saved, refresh pending", "group_id", groupID, "error", err)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type keepRecordingSportsRequest struct {
	Choices []database.RecordingSportChoice `json:"choices"`
}

// KeepRecordingSports leaves each recording with its own sport.
// POST /api/v1/recording-groups/{id}/keep-sports
func (h *Handler) KeepRecordingSports(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	body, ok := httputil.DecodeJSON[keepRecordingSportsRequest](w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "group ID must be a UUID", r.URL.Path)
		return
	}
	if err := h.DB.KeepRecordingSports(r.Context(), userID, id.String(), body.Choices); err != nil {
		writeRecordingGroupError(w, r, "keep recording sports", err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type createRecordingGroupRequest struct {
	ActivityIDs []string `json:"activity_ids"`
}

// maxCreatedGroupMembers bounds one request; recordings of the same trip are few.
const maxCreatedGroupMembers = 50

// CreateRecordingGroup godoc
// POST /api/v1/recording-groups
// Body: {"activity_ids": ["uuid", "uuid"]}
// Groups recordings of the same trip without merging them and returns the new
// group with 201. The primary activity is chosen automatically.
// Returns 409 Conflict if one of the activities already belongs to a group,
// with the code multisport_leg if one is a leg of a multisport activity, and
// with fusion_busy while another fusion operation of the user runs.
// Returns 400 with the code fusion_source if one was merged into another
// activity, and 404 if one does not exist or belongs to another user.
func (h *Handler) CreateRecordingGroup(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	body, ok := httputil.DecodeJSON[createRecordingGroupRequest](w, r)
	if !ok {
		return
	}
	ids, ok := recordingActivityIDs(w, r, body.ActivityIDs)
	if !ok {
		return
	}
	if len(ids) < 2 || len(ids) > maxCreatedGroupMembers {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
			fmt.Sprintf("activity_ids must name 2 to %d different activities", maxCreatedGroupMembers), r.URL.Path)
		return
	}

	group, err := h.DB.GroupRecordings(r.Context(), userID, ids)
	if err != nil {
		writeRecordingGroupError(w, r, "create recording group", err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, group)
}

func recordingActivityIDs(w http.ResponseWriter, r *http.Request, rawIDs []string) ([]string, bool) {
	ids := make([]string, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_ids must be UUIDs", r.URL.Path)
			return nil, false
		}
		ids = append(ids, id.String())
	}
	slices.Sort(ids)
	return slices.Compact(ids), true
}

type mergeRecordingGroupsRequest struct {
	GroupID     string   `json:"group_id"`
	ActivityIDs []string `json:"activity_ids"`
}

// MergeRecordingGroups keeps the group in the URL and checks the combined
// membership shown at confirmation. Both groups are checked under lock.
// POST /api/v1/recording-groups/{id}/merge
// Body: {"group_id": "uuid", "activity_ids": ["uuid", "uuid"]}
// Returns the saved group (200), 400 for invalid input or 404 for a missing
// or unowned group. Conflicts (409): fusion_busy for contention or restore,
// groups_changed for stale membership, primary_hidden for a hidden fusion
// source and multisport_leg for a leg of a multisport activity.
func (h *Handler) MergeRecordingGroups(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	body, ok := httputil.DecodeJSON[mergeRecordingGroupsRequest](w, r)
	if !ok {
		return
	}
	target, targetErr := uuid.Parse(chi.URLParam(r, "id"))
	source, sourceErr := uuid.Parse(body.GroupID)
	if targetErr != nil || sourceErr != nil || target == source || len(body.ActivityIDs) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "two distinct group IDs and activity_ids are required", r.URL.Path)
		return
	}
	ids, ok := recordingActivityIDs(w, r, body.ActivityIDs)
	if !ok {
		return
	}
	group, err := h.DB.MergeRecordingGroups(r.Context(), userID, target.String(), source.String(), ids)
	if err != nil {
		writeRecordingGroupError(w, r, "merge recording groups", err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, group)
}

type addGroupMemberRequest struct {
	ActivityID  string   `json:"activity_id"`
	ActivityIDs []string `json:"activity_ids,omitempty"`
}

// AddGroupMember godoc
// POST /api/v1/recording-groups/{id}/members
// Body: {"activity_id": "uuid"}
// Optional activity_ids lists the current members before the addition.
// If supplied, a different membership returns 409 groups_changed.
// Otherwise returns 200 OK even if the activity is already a member.
// Returns 409 Conflict if the activity already belongs to a different group, and
// with the code multisport_leg if it is a leg of a multisport activity. That
// also applies to a leg that has been a member since before legs were rejected.
// Returns 400 with the code fusion_source if the activity was merged into
// another one.
// The code is fusion_busy while another fusion operation of the user runs.
func (h *Handler) AddGroupMember(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	groupID := chi.URLParam(r, "id")

	body, ok := httputil.DecodeJSON[addGroupMemberRequest](w, r)
	if !ok {
		return
	}
	if body.ActivityID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id is required", r.URL.Path)
		return
	}

	// Verify the group exists and belongs to this user.
	if !h.requireGroupOwner(w, r, userID, groupID) {
		return
	}

	// Verify the activity exists and belongs to this user.
	activity, err := h.DB.GetActivity(r.Context(), body.ActivityID)
	if err != nil {
		slog.Error("add group member: get activity", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get activity", r.URL.Path)
		return
	}
	if activity == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if activity.UserID != userID {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "access denied", r.URL.Path)
		return
	}

	var confirmed []string
	if body.ActivityIDs != nil {
		confirmed, ok = recordingActivityIDs(w, r, body.ActivityIDs)
		if !ok {
			return
		}
	}
	if _, err := h.DB.JoinConfirmedRecordingGroup(r.Context(), userID, groupID, body.ActivityID, confirmed); err != nil {
		writeRecordingGroupError(w, r, "add recording group member", err)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// writeRecordingGroupError answers a request that could not change a recording
// group. The code fusion_busy means that another fusion operation of the
// user runs and the request can be repeated after it. action names the request
// in the log.
func writeRecordingGroupError(w http.ResponseWriter, r *http.Request, action string, err error) {
	switch {
	case errors.Is(err, database.ErrFusionOperationInProgress):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", database.ErrFusionOperationInProgress.Error(), fusionCodeBusy, r.URL.Path)
	case errors.Is(err, database.ErrNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "recording group not found", r.URL.Path)
	case errors.Is(err, database.ErrActivityNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
	case errors.Is(err, database.ErrRecordingGroupConnected):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", database.ErrRecordingGroupConnected.Error(), "group_contains_fusion", r.URL.Path)
	case errors.Is(err, database.ErrRecordingGroupsChanged):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", database.ErrRecordingGroupsChanged.Error(), "groups_changed", r.URL.Path)
	case errors.Is(err, database.ErrRecordingPrimaryHidden):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", database.ErrRecordingPrimaryHidden.Error(), "primary_hidden", r.URL.Path)
	case errors.Is(err, database.ErrNotGroupMember):
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity is not a member of this recording group", r.URL.Path)
	case errors.Is(err, database.ErrFusionSource):
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "cannot add a fusion-source activity to a recording group", "fusion_source", r.URL.Path)
	case errors.Is(err, database.ErrMultisportLeg):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", database.ErrMultisportLeg.Error(), "multisport_leg", r.URL.Path)
	case errors.Is(err, database.ErrInOtherRecordingGroup):
		httputil.WriteError(w, http.StatusConflict, "Conflict", database.ErrInOtherRecordingGroup.Error(), r.URL.Path)
	default:
		slog.Error(action, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to "+action, r.URL.Path)
	}
}

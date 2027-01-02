package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

const maxGPXBody = 12 << 20

type gpxRequest struct {
	OperationID string          `json:"operation_id"`
	AllowCopy   json.RawMessage `json:"allow_copy"`
	TagIDs      json.RawMessage `json:"tag_ids"`
	Route       json.RawMessage `json:"route"`
}

func gpxTagIDs(raw json.RawMessage) ([]string, error) {
	ids := []string{}
	if raw != nil && (json.Unmarshal(raw, &ids) != nil || ids == nil) {
		return nil, errGPXFields
	}
	for i, rawID := range ids {
		id, err := uuid.Parse(rawID)
		if err != nil || id == uuid.Nil {
			return nil, errGPXFields
		}
		ids[i] = id.String()
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func decodeGPXImport(body []byte) (database.GPXImport, error) {
	var req gpxRequest
	var in database.GPXImport
	if !utf8.Valid(body) || routing.DecodeRouteJSON(body, &req) != nil {
		return in, errGPXFields
	}
	op, err := uuid.Parse(req.OperationID)
	if err != nil || op == uuid.Nil {
		return in, errGPXFields
	}
	in.OperationID = op.String()
	if req.AllowCopy != nil && (bytes.Equal(req.AllowCopy, []byte("null")) || json.Unmarshal(req.AllowCopy, &in.AllowCopy) != nil) {
		return in, errGPXFields
	}
	in.TagIDs, err = gpxTagIDs(req.TagIDs)
	if err != nil {
		return in, err
	}
	if err := decodeGPXRoute(req.Route, &in.Route); err != nil {
		return in, err
	}
	path, err := routing.NormalizeGPXRoute(&in.Route)
	if err != nil {
		return in, err
	}
	in.Line = path.Line
	in.InputHash, err = gpxImportHash(&in)
	return in, err
}

func decodeGPXRoute(raw json.RawMessage, route *model.PlannedRoute) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return errGPXFields
	}
	for key, value := range fields {
		if _, ok := patchableRouteFields[key]; !ok {
			return errGPXFields
		}
		switch key {
		case "auto_tag", "time_override", "is_electric", "is_indoor", "is_virtual", "is_commute":
			if bytes.Equal(value, []byte("null")) {
				return errGPXFields
			}
		}
	}
	if err := validateGPXFields(fields); err != nil {
		return err
	}
	if routing.DecodeRouteJSON(raw, route) != nil {
		return errGPXFields
	}
	if err := validateRouteSettings(route, nil); err != nil {
		return err
	}
	if err := database.NormalizeNewRouteSport(route); err != nil {
		return errGPXFields
	}
	return nil
}

func gpxImportHash(in *database.GPXImport) (string, error) {
	// Sort object keys inside opaque planner payloads as well. Preserve
	// integer precision and exclude account, operation and generated fields.
	raw, err := json.Marshal(in.Route)
	if err != nil {
		return "", errGPXFields
	}
	var normalized map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&normalized); err != nil {
		return "", errGPXFields
	}
	for key := range normalized {
		if _, ok := patchableRouteFields[key]; !ok {
			delete(normalized, key)
		}
	}
	return routeHandlerOperationHash(struct {
		Route map[string]any
		Copy  bool
		Tags  []string
	}{normalized, in.AllowCopy, in.TagIDs}), nil
}

// CreateGPXRoute accepts one confirmed route. The serialized response is
// bounded before committing, but never sent until commit succeeds.
func (h *Handler) CreateGPXRoute(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	httputil.AcceptUpload(w, r)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxGPXBody))
	if httputil.WriteUploadStalled(w, r, err) {
		return
	}
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Content Too Large", "GPX route body too large", r.URL.Path)
		return
	}
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid route body", r.URL.Path)
		return
	}
	in, err := decodeGPXImport(body)
	if errors.Is(err, routing.ErrGPXSize) {
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Content Too Large", err.Error(), r.URL.Path)
		return
	}
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid GPX route", r.URL.Path)
		return
	}
	in.Route.UserID = userID
	var response []byte
	var version int64
	status := http.StatusOK
	err = h.DB.WithUserTx(r.Context(), userID, func(tx pgx.Tx) error {
		route, created, err := h.DB.SaveGPXRouteTx(r.Context(), tx, in)
		if err != nil {
			return err
		}
		setRoutePhotoListURLs(route.ID, route.Photos)
		version = route.Version
		response, err = json.Marshal(struct {
			*model.PlannedRoute
			Tags []model.Tag `json:"tags"`
		}{route, route.Tags})
		if err != nil {
			return err
		}
		if created {
			if len(response) > maxGPXBody {
				return routing.ErrGPXSize
			}
			status = http.StatusCreated
		}
		return nil
	})
	duplicate, isDuplicate := errors.AsType[*database.GPXDuplicateError](err)
	switch {
	case isDuplicate:
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", duplicate.Error(), "duplicate", r.URL.Path)
	case errors.Is(err, database.ErrGPXOperationConflict):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", err.Error(), "operation_conflict", r.URL.Path)
	case errors.Is(err, database.ErrGPXTags):
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
	case errors.Is(err, routing.ErrGPXSize):
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Content Too Large", err.Error(), r.URL.Path)
	case err != nil:
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not save GPX route", r.URL.Path)
	default:
		w.Header().Set("ETag", routeETag(version))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(response)
	}
}

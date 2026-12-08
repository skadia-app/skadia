package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// Machine error codes of decodeJSONObjectBody.
const (
	jsonBodyErrInvalidRequest = "invalid_request"
	jsonBodyErrTooLarge       = "body_too_large"
)

// decodeJSONObjectBody decodes a single JSON object into v, rejecting
// unknown fields, trailing data and bodies over maxBody (413
// body_too_large; anything else invalid is 400 invalid_request). With
// allowEmpty an empty body leaves v unchanged.
func decodeJSONObjectBody(w http.ResponseWriter, r *http.Request, v any, maxBody int64, allowEmpty bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if err = dec.Decode(&struct{}{}); errors.Is(err, io.EOF) {
			return true
		}
		if err == nil {
			err = errors.New("request body must contain a single JSON object")
		}
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		httputil.WriteMachineError(w, http.StatusRequestEntityTooLarge, jsonBodyErrTooLarge, "request body too large", nil)
		return false
	}
	if errors.Is(err, io.EOF) {
		if allowEmpty {
			return true
		}
		httputil.WriteMachineError(w, http.StatusBadRequest, jsonBodyErrInvalidRequest, "request body is empty", nil)
		return false
	}
	httputil.WriteMachineError(w, http.StatusBadRequest, jsonBodyErrInvalidRequest, fmt.Sprintf("invalid JSON body: %v", err), nil)
	return false
}

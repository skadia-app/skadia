package handler

import (
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// requestColor checks a user-chosen color from a request body and returns it
// in the stored "#RRGGBB" form. An empty value (or only whitespace) returns
// def: the default on create, "" (leave unchanged) on update. Any other value
// that is not a hex color is answered with 400 and ok=false.
func requestColor(w http.ResponseWriter, r *http.Request, field, value, def string) (string, bool) {
	if strings.TrimSpace(value) == "" {
		return def, true
	}
	normalized, ok := model.NormalizeHexColor(value)
	if !ok {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", field+" must be "+model.HexColorRule, r.URL.Path)
		return "", false
	}
	return normalized, true
}

// requestColorPtr is requestColor for an optional update field: nil and an
// empty value leave the stored color unchanged (nil is returned), any other value must be
// a hex color.
func requestColorPtr(w http.ResponseWriter, r *http.Request, field string, value *string) (*string, bool) {
	if value == nil {
		return nil, true
	}
	normalized, ok := requestColor(w, r, field, *value, "")
	if !ok {
		return nil, false
	}
	if normalized == "" {
		return nil, true
	}
	return &normalized, true
}

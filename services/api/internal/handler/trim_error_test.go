package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
)

// A trim whose stored altitude or original file kept changing through every
// attempt is a retryable conflict (409 trim_state_changed), not a server
// error.
func TestWriteTrimErrorStateChangedIsConflict(t *testing.T) {
	for _, cause := range []error{activityedit.ErrAltitudeStateChanged, activityedit.ErrOriginalReplaced} {
		w := httptest.NewRecorder()
		writeTrimError(w, httptest.NewRequest(http.MethodPost, "/", nil), "synthetic-id", fmt.Errorf("trim attempt: %w", cause))
		var problem struct {
			Code string `json:"code"`
		}
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &problem) != nil || problem.Code != trimStateChangedCode {
			t.Errorf("%v: response = %d %s, want 409 with code %s", cause, w.Code, w.Body.String(), trimStateChangedCode)
		}
	}
}

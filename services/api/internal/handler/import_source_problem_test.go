package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestImportSourceProblemCodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"busy", importutil.ErrUploadDirBusy, http.StatusConflict, "import_upload_busy"},
		{"unavailable", importutil.ErrUploadDirUnavailable, http.StatusConflict, "import_upload_unavailable"},
		{"locking unavailable", importutil.ErrImportLockUnavailable, http.StatusServiceUnavailable, "import_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			writeImportSourceProblem(rr, "/imports", fmt.Errorf("open: %w", tc.err))
			var body struct {
				Code   string `json:"code"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rr.Code != tc.status || body.Code != tc.code || body.Detail != "file access failed" {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

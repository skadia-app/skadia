package handler

import (
	"errors"
	"maps"
	"net/http"
	"strconv"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// workshopProblem extends the problem body with the reason a change needs
// the workshop and, for reason "review", the blocking issues it raised.
type workshopProblem struct {
	model.ProblemDetail
	Reason string                   `json:"reason,omitempty"`
	Issues []database.WorkshopIssue `json:"issues,omitempty"`
	// Details repeats the reason where the workshop routes and the other
	// machine-readable errors of the gear routes have it.
	Details map[string]any `json:"details,omitempty"`
}

var workshopConflictDetails = map[string]string{
	database.WorkshopConflictHistory: "This change alters recorded equipment history. Preview and confirm it in the workshop.",
	database.WorkshopConflictMount:   "This change needs a position or assembly chosen in the workshop. Preview and confirm it there.",
	database.WorkshopConflictCost:    "A purchase price needs a currency and payer. Record it as a booking in the workshop.",
	database.WorkshopConflictLimit:   "This task or rotation has several limits. Choose the one to change in the workshop.",
	database.WorkshopConflictReview:  "The change conflicts with the recorded equipment history. Review the listed issues in the workshop.",
}

// workshopAnswer is the answer to a refused workshop request. The workshop
// routes and the older gear routes send it in their own envelopes.
type workshopAnswer struct {
	status        int
	code          string
	title, detail string
	// reason is the violated condition of an invalid change, or why a change
	// needs a preview; issues are the ones to settle.
	reason string
	issues []database.WorkshopIssue
	// details name the recorded entry the change contradicts.
	details map[string]any
}

// workshopAnswerFor maps the outcomes a client can act on. Everything else
// is a server error and reports false.
func workshopAnswerFor(err error) (workshopAnswer, bool) {
	switch {
	case database.IsWorkshopBusy(err):
		return workshopAnswer{status: http.StatusConflict, code: "workshop_busy", title: "Equipment is being updated",
			detail: "Another change to this equipment is in progress. Try again shortly."}, true
	case database.IsWorkshopPreviewRequired(err):
		reason, issues := database.WorkshopConflictReason(err)
		return workshopAnswer{status: http.StatusConflict, code: database.ErrWorkshopPreviewRequired.Error(), title: "Workshop preview required",
			detail: workshopConflictDetails[reason], reason: reason, issues: issues}, true
	case errors.Is(err, database.ErrWorkshopStale):
		return workshopAnswer{status: http.StatusConflict, code: "workshop_changed", title: "Equipment changed",
			detail: "The equipment changed in the meantime. Refresh it and try again."}, true
	case errors.Is(err, database.ErrWorkshopTarget):
		return workshopAnswer{status: http.StatusNotFound, code: "workshop_not_found", title: "Not Found", detail: "equipment not found"}, true
	case errors.Is(err, database.ErrWorkshopServerOnly):
		// Checked before ErrWorkshopInvalid, which it wraps.
		return workshopAnswer{status: http.StatusUnprocessableEntity, code: "workshop_server_operation", title: "Invalid equipment change",
			detail: "this change is made by the server only"}, true
	case errors.Is(err, database.ErrWorkshopInvalid):
		reason, issues := database.WorkshopViolation(err)
		return workshopAnswer{status: http.StatusUnprocessableEntity, code: "workshop_invalid", title: "Invalid equipment change",
			detail: publicerr.Text(err), reason: reason, issues: issues, details: database.WorkshopViolationDetails(err)}, true
	}
	return workshopAnswer{}, false
}

// retryAfter names in the header the seconds after which a request the account
// was too busy for may succeed, and returns them; 0 for any other answer.
func retryAfter(w http.ResponseWriter, answer workshopAnswer) int {
	if answer.code != "workshop_busy" {
		return 0
	}
	const seconds = 1
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	return seconds
}

// writeWorkshopConflict answers the outcomes of a write on an account whose
// equipment the workshop keeps. A change with one meaning was already
// recorded; the remaining ones explain what the workshop has to decide. It
// reports false for an error the caller has to log and answer.
func writeWorkshopConflict(w http.ResponseWriter, r *http.Request, err error) bool {
	if middleware.ClientGone(r, err) {
		return true
	}
	answer, known := workshopAnswerFor(err)
	if !known {
		return false
	}
	var details map[string]any
	if answer.reason != "" {
		details = map[string]any{"reason": answer.reason}
		maps.Copy(details, answer.details)
	}
	httputil.WriteProblemBody(w, answer.status, workshopProblem{Type: "https://skadia.io/errors/" + answer.code,
		Title: answer.title, Status: answer.status, Detail: answer.detail, Code: answer.code, Instance: r.URL.Path, RetryAfter: retryAfter(w, answer),
		Reason: answer.reason, Issues: answer.issues, Details: details})
	return true
}

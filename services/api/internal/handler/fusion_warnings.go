package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// fusionWarning is a part of a completed merge that did not turn out as
// chosen. Clients word it by Code and Params; Message is the plain English
// fallback.
type fusionWarning struct {
	Code    string         `json:"code"`
	Params  map[string]any `json:"params,omitempty"`
	Message string         `json:"message"`
}

func fusionWarningMessages(warnings []fusionWarning) []string {
	var messages []string
	for _, w := range warnings {
		messages = append(messages, w.Message)
	}
	return messages
}

// Codes of refused merges. Reverting a merge and changing a recording group
// also answer fusion_busy. A merge that waits for an equipment change answers
// workshop_busy and one that waits for a split split_in_progress, as every
// other write does.
const (
	fusionCodeBusy            = "fusion_busy"
	fusionCodeGroupRequired   = "fusion_group_required"
	fusionCodeSourceMissing   = "fusion_source_missing"
	fusionCodeSourceNotMember = "fusion_source_not_member"
	fusionCodeAlreadyMerged   = "fusion_already_merged"
	fusionCodeSourceIsLeg     = "fusion_source_is_leg"
)

func writeFusionConflict(w http.ResponseWriter, r *http.Request, code, detail string) {
	httputil.WriteProblem(w, http.StatusConflict, "Conflict", detail, code, r.URL.Path)
}

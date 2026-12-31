package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// A change to many recordings names no filters and no list of IDs. It refers
// to a finished preview, whose audit entry holds the request and a fingerprint
// of all matches. The selection is read once more from both, with the days of
// the preview, and only an identical set may be changed.

const (
	previewSelectionTool     = "preview_activity_selection"
	storedSelectionKey       = "selection"
	storedSelectionVersion   = 1
	selectionRefPrefix       = "s1:"
	selectionReferencePeriod = 5 * time.Minute

	// One answer for every reference that cannot be used, so that it says
	// nothing about entries of other sessions or accounts.
	errNewPreviewNeeded = agent.ToolInputError("selection_ref cannot be used; run preview_activity_selection again")
	errSelectionChanged = agent.ToolInputError("the selection has changed; run preview_activity_selection again")
)

// storedSelection is what a preview keeps for the change. The IDs stay with
// the arguments when the request named them; otherwise only their digest is
// stored.
type storedSelection struct {
	Version    int                       `json:"version"`
	Executable bool                      `json:"executable"`
	ByID       bool                      `json:"by_id"`
	Filters    activitySelectionCriteria `json:"filters"`
	Days       calendar.Range            `json:"days"`
	Count      int                       `json:"count"`
	Digest     string                    `json:"digest,omitempty"`
}

func (s activitySelection) stored(found selectedRecordings) storedSelection {
	out := storedSelection{
		Version: storedSelectionVersion, ByID: len(s.filters.ActivityIDs) > 0, Filters: s.filters, Days: s.dates, Count: found.Count,
		Executable: s.explicit && found.Count > 0 && found.Count <= maxBulkTagActivityIDs,
	}
	out.Filters.ActivityIDs = nil
	if out.Executable {
		out.Digest = activitySetDigest(found.IDs)
	}
	return out
}

// activitySetDigest tells sets of canonical IDs apart, whatever their order.
func activitySetDigest(ids []string) string {
	raw, _ := json.Marshal(slices.Sorted(slices.Values(ids)))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SelectionNote goes with every reference, because only the model can tell which
// preview belongs to the wish.
const SelectionNote = "To change these, pass selection_ref of the preview made for this wish. Samples are examples, never an ID list. If unsure which selection is meant, ask."

// Why a selection has no reference, for a model that would only try again.
const (
	noteTooMany    = "Too many to change. Narrow the filters and preview again."
	noteNoCriteria = "This only shows recent recordings. To change them, preview again with a filter, a period or all_history."
)

// publicSelectionPreview takes the internal part out of a stored preview and
// adds the reference if there is something to refer to.
func publicSelectionPreview(detail json.RawMessage, id int64) (any, error) {
	decoded, err := decodePreview(detail)
	out, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return nil, errors.Join(errors.New("unreadable activity selection"), err)
	}
	delete(out, storedSelectionKey)
	if out["executable"] == true {
		out["selection_ref"] = selectionRefPrefix + strconv.FormatInt(id, 10)
		out["note"] = SelectionNote
	} else if count, _ := out["count"].(float64); count > maxBulkTagActivityIDs {
		out["note"] = noteTooMany
	} else if count > 0 {
		out["note"] = noteNoCriteria
	}
	return out, nil
}

func parseSelectionRef(ref string) (int64, bool) {
	digits, ok := strings.CutPrefix(ref, selectionRefPrefix)
	id, err := strconv.ParseInt(digits, 10, 64)
	return id, ok && err == nil && id > 0 && strconv.FormatInt(id, 10) == digits
}

// selectionReference is a finished preview of the same session.
type selectionReference struct {
	selection activitySelection
	stored    storedSelection
	expires   time.Time
	gearName  string
}

// nameGear looks up the gear of the filter, because its ID tells a user nothing.
func (r *selectionReference) nameGear(ctx context.Context, deps *Deps, userID string) error {
	id := r.selection.filters.GearID
	if id == "" {
		return nil
	}
	owned, err := deps.DB.GearOwnedBy(ctx, id, userID)
	if err != nil || !owned {
		return err
	}
	gear, err := deps.DB.GetGear(ctx, id)
	if gear != nil {
		r.gearName = gear.Name
	}
	return err
}

// selectionOf finds the preview a request refers to. This is the only reader
// for which entries of previews exist; actions never see them.
func (e *ExecutionEnvelope) selectionOf(ctx context.Context, req ConfirmableActionRequest) (*selectionReference, error) {
	var in struct {
		Ref string `json:"selection_ref"`
	}
	_ = json.Unmarshal(req.Args, &in)
	id, ok := parseSelectionRef(in.Ref)
	if !ok {
		return nil, errNewPreviewNeeded
	}
	var now time.Time
	row, err := e.readAudit(ctx, req.UserID, func(q database.Querier) (*database.AgentAuditRow, error) {
		row, err := database.FinishedToolCall(ctx, q, id, req.UserID, req.SessionID, previewSelectionTool)
		if row != nil {
			now, err = database.Clock(ctx, q)
		}
		return row, err
	})
	if err != nil {
		return nil, err
	}
	reference := referenceFrom(row)
	if reference == nil || !now.Before(reference.expires) {
		return nil, errNewPreviewNeeded
	}
	return reference, nil
}

// referenceFrom rebuilds the selection from the request of the preview. It is
// nil unless the request still means what the preview resolved.
func referenceFrom(row *database.AgentAuditRow) *selectionReference {
	if row == nil || row.CompletedAt == nil {
		return nil
	}
	var detail struct {
		Selection json.RawMessage `json:"selection"`
	}
	var stored storedSelection
	if json.Unmarshal(row.ResultDetail, &detail) != nil || json.Unmarshal(detail.Selection, &stored) != nil {
		return nil
	}
	if stored.Version != storedSelectionVersion || !stored.Executable || stored.Count < 1 || stored.Count > maxBulkTagActivityIDs || stored.Digest == "" {
		return nil
	}
	args, err := decodePreviewSelection(row.Args)
	if err != nil {
		return nil
	}
	// The days are frozen, so no current day is needed and none may be used.
	selection, err := prepareActivitySelection(args.activitySelectionCriteria, func() (time.Time, error) { return calendar.Day(*row.CompletedAt), nil })
	if err != nil || !selection.explicit {
		return nil
	}
	selection.dates = stored.Days
	again, err := json.Marshal(selection.stored(selectedRecordings{Count: stored.Count}).Filters)
	if err != nil {
		return nil
	}
	before, err := json.Marshal(stored.Filters)
	if err != nil || !jsonEqualRaw(before, again) || stored.ByID != (len(selection.filters.ActivityIDs) > 0) {
		return nil
	}
	return &selectionReference{selection: selection, stored: stored, expires: row.CompletedAt.Add(selectionReferencePeriod)}
}

// read selects again in the snapshot of tx and accepts only the same set.
func (r *selectionReference) read(ctx context.Context, tx pgx.Tx, userID string, cal database.OutingCalendar) ([]string, error) {
	found, err := r.selection.read(ctx, tx, userID, cal)
	if _, invalid := errors.AsType[agent.ToolInputError](err); invalid {
		return nil, errSelectionChanged
	}
	if err != nil {
		return nil, err
	}
	if found.Count != r.stored.Count || activitySetDigest(found.IDs) != r.stored.Digest {
		return nil, errSelectionChanged
	}
	return found.IDs, nil
}

// readBound is read in a snapshot of its own.
func (r *selectionReference) readBound(ctx context.Context, deps *Deps, userID string) (ids []string, err error) {
	err = withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		ids, err = r.read(ctx, tx, userID, cal)
		return err
	})
	return ids, err
}

// describe adds the agreed selection to the preview of a confirmation: the
// criteria with the days that apply, and examples of the bound set.
func (r *selectionReference) describe(preview map[string]any, ids []string) map[string]any {
	criteria := maps.Clone(r.selection.criteria)
	for _, key := range []string{"activity_ids", "activity_id_count", "activity_id_examples", "days", "default_days_applied", "date_from", "date_to"} {
		delete(criteria, key)
	}
	if criteria["sport_type"] != nil {
		delete(criteria, "sport_query")
	}
	if r.gearName != "" {
		delete(criteria, "gear_id")
		criteria["gear_name"] = r.gearName
	}
	if n := len(r.selection.filters.ActivityIDs); n > 0 {
		criteria["activity_id_count"] = n
	}
	if from := r.selection.dates.From; from != "" {
		criteria["date_from"] = from
	}
	if to := r.selection.dates.To; to != "" {
		criteria["date_to"] = to
	}
	preview["criteria"], preview["sample_ids"] = criteria, sampleStrings(ids, maxShownActivityIDs)
	return preview
}

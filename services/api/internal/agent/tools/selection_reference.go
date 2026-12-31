package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
)

const (
	previewSelectionTool   = "preview_activity_selection"
	storedSelectionKey     = "selection"
	storedSelectionVersion = 1
	selectionRefPrefix     = "s1:"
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
	} else if count, _ := out["count"].(float64); count > maxBulkTagActivityIDs {
		out["note"] = noteTooMany
	} else if count > 0 {
		out["note"] = noteNoCriteria
	}
	return out, nil
}

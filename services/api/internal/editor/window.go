package editor

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Edit types of the activity_edits audit log that change the time range an
// activity covers.
const (
	AuditEditTrim  = "trim"
	AuditEditSplit = "split"
)

// AuditEdit is one trim or split recorded for an activity, in the form the
// trim and split operations store it (activity_edits.edit_type, edit_data).
type AuditEdit struct {
	Type string
	Data json.RawMessage
}

// SplitRecord is the audit data of a split. Part 1 is the activity that was
// split and names the new one. Part 2 is the new one: it names the activity it
// was split off and the recording it comes from, whose file it never owns.
type SplitRecord struct {
	SplitAt string `json:"split_at"`
	Part    int    `json:"part"`

	NewActivityID string `json:"new_activity_id,omitempty"`

	OriginalActivityID string     `json:"original_activity_id,omitempty"`
	PartEnd            *time.Time `json:"part_end,omitempty"`
	// SourceFileID is empty for a recording without a stored file and nil in old
	// records, which did not name the recording.
	SourceFileID     *string `json:"source_file_id,omitempty"`
	SourceHash       string  `json:"source_hash,omitempty"`
	SourceActivityID string  `json:"source_activity_id,omitempty"`
}

// Window is the part of the original recording an activity covers after the
// user's trims and splits. A nil bound is open. Both bounds are inclusive, as
// in the trim (FilterStreamsByWindow) and split operations.
type Window struct {
	From *time.Time
	To   *time.Time
}

// ErrInvalidEditWindow reports a stored trim or split that cannot be replayed.
var ErrInvalidEditWindow = errors.New("invalid stored edit window")

// Contains reports whether t lies inside the window.
func (w Window) Contains(t time.Time) bool {
	return model.TimeBetween(t, w.From, w.To)
}

// Filter returns the points inside the window, in their order.
func (w Window) Filter(points []model.StreamPoint) []model.StreamPoint {
	return model.StreamPointsBetween(points, w.From, w.To)
}

// FillPower fills the power of points, a whole recording, by the rule of the
// part inside the window (activityutil.FillPower): what an activity shows is
// decided by the points it shows. If those have no power above 0 W, all points
// decide, so that the average of a descent is 0 W.
func (w Window) FillPower(points []model.StreamPoint, kind model.RecordingKind) {
	activityutil.FillStreamPowerAs(points, w.Filter(points), kind)
}

// ResolveWindow replays the stored trims and splits of an activity, oldest
// first, and returns the window the activity covers. ok is false when the
// edits do not narrow the recording.
//
// A trim selects [trim_start, trim_end] of the recording: the trim operation
// always stores both bounds and filters the full stored streams with them, so
// a trim replaces the window. A split keeps the window of the activity it was
// applied to and cuts it at split_at: part 1 ends there, part 2 starts there.
//
// The window is anchored to absolute timestamps of the recording. A parser
// change that shifts the timestamps of the same file moves the replayed
// window with them unnoticed; only a window that ends up with fewer than two
// points is detected (editor.ErrWindowTooFewPoints in the callers).
func ResolveWindow(edits []AuditEdit) (w Window, ok bool, err error) {
	for _, e := range edits {
		switch e.Type {
		case AuditEditTrim:
			var d struct {
				TrimStart string `json:"trim_start"`
				TrimEnd   string `json:"trim_end"`
			}
			if err := json.Unmarshal(e.Data, &d); err != nil {
				return Window{}, false, fmt.Errorf("%w: decode trim: %v", ErrInvalidEditWindow, err)
			}
			from, err := parseEditTime("trim_start", d.TrimStart)
			if err != nil {
				return Window{}, false, err
			}
			to, err := parseEditTime("trim_end", d.TrimEnd)
			if err != nil {
				return Window{}, false, err
			}
			w = Window{From: &from, To: &to}
			ok = true
		case AuditEditSplit:
			var d SplitRecord
			if err := json.Unmarshal(e.Data, &d); err != nil {
				return Window{}, false, fmt.Errorf("%w: decode split: %v", ErrInvalidEditWindow, err)
			}
			at, err := parseEditTime("split_at", d.SplitAt)
			if err != nil {
				return Window{}, false, err
			}
			switch d.Part {
			case 1:
				if w.To == nil || at.Before(*w.To) {
					w.To = &at
				}
			case 2:
				// Part two inherits the original upper cut, even though its
				// own audit log starts with the split.
				if d.PartEnd != nil && (w.To == nil || d.PartEnd.Before(*w.To)) {
					w.To = d.PartEnd
				}
				if w.From == nil || at.After(*w.From) {
					w.From = &at
				}
			default:
				return Window{}, false, fmt.Errorf("%w: split part %d", ErrInvalidEditWindow, d.Part)
			}
			ok = true
		}
	}
	if ok && w.From != nil && w.To != nil && w.To.Before(*w.From) {
		return Window{}, false, fmt.Errorf("%w: end %s before start %s",
			ErrInvalidEditWindow, w.To.Format(time.RFC3339), w.From.Format(time.RFC3339))
	}
	return w, ok, nil
}

func parseEditTime(field, value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %s %q: %v", ErrInvalidEditWindow, field, value, err)
	}
	return t, nil
}
